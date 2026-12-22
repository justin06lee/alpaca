// Package tui is the terminal chat interface.
package tui

import (
	"context"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/glamour"
	"github.com/justin06lee/alpaca/internal/agent"
	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/computer"
	"github.com/justin06lee/alpaca/internal/config"
	"github.com/justin06lee/alpaca/internal/session"
)

// Layout constants, in terminal rows.
const (
	headerHeight = 4 // meta line, two rows of the pixel face, a blank
	inputHeight  = composerMinRows
	chromeHeight = headerHeight + inputHeight + 2
)

// uiPadX is the air between the terminal's edge and the interface: the header,
// the transcript, the composer, and the status bar all keep this many columns
// clear on both sides. The transcript's padding is baked into the viewport
// content itself, so mouse hit-testing against paneLines and the on-screen
// columns remain the same coordinate space.
const uiPadX = 2

// statusLifetime is how long a transient message stays on the status bar.
const statusLifetime = 4 * time.Second

// Connector opens the connection to a server. The interface takes one rather
// than a ready client so the opening animation can cover the connection, which
// on a cold start is the slowest part: racing routes and waiting on an mDNS
// scan takes long enough that a blank terminal looks like a hang.
type Connector func(context.Context) (*client.Client, error)

// Connected wraps an already-open client, for demo mode and tests.
func Connected(c *client.Client) Connector {
	return func(context.Context) (*client.Client, error) { return c, nil }
}

// Model is the Bubble Tea model for the chat interface.
type Model struct {
	connect    Connector
	connectErr error
	// exitSaveErr is the failure of the last save, the one made while
	// quitting. Every other failed save lands on the status bar; this one
	// happens as the status bar is going away, so it is kept for Err.
	exitSaveErr error
	client      *client.Client
	// The composer's controls (see controls.go): which one has the keyboard
	// (-1 while typing), the open one's choices, the row as last drawn and
	// where it sits on screen, and what the server said it can do.
	ctlFocus int
	// ctlNoSettings is set while the row is too narrow for its settings
	// control; ctrl+o is offered at its right end instead.
	ctlNoSettings bool
	// ctlNoComputer is the same for the computer control while it is off.
	ctlNoComputer  bool
	menu           *controlMenu
	drawnRow       string
	drawnSpans     []ctlSpan
	ctlRow         int
	ctlSpans       []ctlSpan
	searchKnown    bool
	searchOnServer bool
	// searchInstallable reports a server that can install web search.
	searchInstallable bool
	// Choices for a chat with no profile to remember them on (the demo).
	effortChoice   string
	noSearchChoice bool
	computerChoice bool

	// desk is the model's own computer (agent_desk.go); devices are the
	// machines last found for its list, nil before the first look.
	desk       Desk
	shotCache  map[string]string // desk screenshots drawn in the transcript
	hover      hoverLink         // the link under the pointer
	devices    []computer.Device
	devicesGen int
	// setupArmed is the machine whose row was picked once: picking it
	// again sets it up.
	setupArmed string

	// The agent (see agent.go): the folder the model works in and the system
	// prompt that says so; models that said they cannot call tools; the calls
	// of the turn in progress, the first running or waiting on a yes; the
	// kinds of call the user said always yes to; and what the transcript
	// shows for each tool turn run here.
	work        *agent.Workspace
	workPrompt  string
	noTools     map[string]bool
	pending     []agent.Plan
	toolRunning bool
	toolStopped bool
	toolCancel  context.CancelFunc
	toolStart   time.Time
	// streamCalls are the tool calls of the reply streaming in.
	streamCalls []client.ToolCall
	agentGen    int
	agentRounds int
	allowed     map[string]bool
	// settingsArmed lets the next message's turn change llama.cpp
	// settings (ctrl+x); send moves it into settingsGrant, which lasts
	// for that message's turn only.
	settingsArmed bool
	settingsGrant bool
	// permMode is how much the model may do before asking.
	permMode agent.Mode
	shown    map[uint64]shownTool

	// installing is the model an install is fetching, while one runs;
	// installCancel stops it.
	installing    string
	installCancel func()
	// installFrac is how far the install's current download has got, or -1
	// while a step of unknown size runs; installStart times the sweep.
	installFrac  float64
	installStart time.Time
	store        *session.Store
	profiles     *config.Profiles
	profileName  string

	sess *session.Session
	// convEpoch counts the conversations this run has had on screen: it moves
	// on whenever the session is replaced or emptied. Work that finishes later
	// — a web search, for one — carries the epoch it started in, and is
	// dropped if the conversation it was for is no longer the one open. The
	// session ID cannot do this job: /clear empties a chat and keeps its ID.
	convEpoch int
	models    []client.Model
	// rendered caches formatted messages so a repaint during streaming does
	// not re-run the markdown parser over the whole history.
	rendered []string

	viewport viewport.Model
	input    textarea.Model
	spinner  spinner.Model
	renderer *glamour.TermRenderer

	width, height int
	ready         bool

	mode     pickerKind
	pick     picker
	pickHit  pickHit
	showHelp bool
	// settings is the open /settings panel, or nil.
	settings *settingsPanel

	// attachments hold oversized pastes and dropped-in images out of the
	// composer text until send; each shows as a chip above the input.
	attachments []attachment
	// attachFocus is which chip the arrow keys are on; -1 while typing.
	attachFocus int
	// viewAttach is the attachment open in the full-content popup; -1 closed.
	viewAttach int
	// attachScroll is the popup's scroll offset, in lines.
	attachScroll int

	// paneLines mirrors the viewport's content so a mouse click can be mapped
	// back to the transcript line under it, and msgRanges records which of
	// those lines belong to which message.
	paneLines []string
	msgRanges []msgRange

	// viewMsg is the sent message open in the full-content popup; -1 closed.
	viewMsg int

	// editFrom is the message index an edit-in-progress will branch from;
	// -1 when the composer holds an ordinary new message.
	editFrom int

	// The /graph view's state (see graph.go): the flattened tree, cursor,
	// scroll, and the progress of the summarization chain.
	graphOpen  bool
	graphRows  []graphRow
	graphCur   int
	graphOff   int
	graphBusy  bool
	graphDone  int
	graphTotal int
	// graphModel is the graphing model chosen during this run. The profile
	// is where the choice is remembered; this is what honours it when the
	// profile has no entry to remember it on.
	graphModel string
	// graphGen numbers the summarization chains. It moves on whenever one
	// starts or the graph closes, so an answer still in flight from an
	// earlier chain cannot continue it alongside the current one.
	graphGen int

	// blockSeq numbers code blocks as the transcript renders; copiedBlock is
	// the one whose control reads "copied!" until the flash expires, and
	// copiedSeq guards stale expiry timers the same way statusSeq does.
	blockSeq    int
	copiedBlock int
	copiedSeq   int

	// sel is the mouse-drag text selection, and lastFrame is the frame it was
	// drawn over — the copy on release reads from exactly what was on screen.
	sel       selection
	lastFrame string

	// splashScan is how many rows of the opening image have been painted.
	splashScan int
	splashDone bool

	// greeting is picked once per session so an empty screen does not reshuffle
	// its own wording on every repaint.
	greeting string
	// sliding tracks the composer's journey from the middle of an empty screen
	// down to its dock, which happens once, on the first message.
	sliding    bool
	slideStart time.Time
	// thinkingIdx rotates the status shown while waiting on the first token.
	thinkingIdx  int
	thinkingStep int

	streaming bool
	// streamGen numbers the replies. Every event carries the generation of
	// the stream it came from, and ending a stream retires its number — so
	// the tail of a reply that was settled or discarded cannot be mistaken
	// for part of the next one, or committed to whichever chat is open when
	// it finally arrives.
	streamGen int
	// streamStopped records that the user asked for the reply to stop.
	streamStopped bool
	streamBuf     string
	// streamNotes records what the gateway did mid-turn, e.g. a web search.
	streamNotes  []string
	streamErr    error
	streamCancel context.CancelFunc
	events       chan streamEvent
	// dirty marks that streamBuf changed since the last repaint.
	dirty       bool
	streamStart time.Time

	lastUsage   *client.Usage
	lastElapsed time.Duration

	status    string
	statusErr bool
	statusSeq int

	quitting bool
}

// New builds the chat interface. The connector runs while the opening plays.
func New(connect Connector, store *session.Store, profiles *config.Profiles, profileName string, sess *session.Session) *Model {
	input := textarea.New()
	input.Placeholder = "Ask anything…"
	input.ShowLineNumbers = false
	// The composer already has a border; the textarea's own prompt bar would be
	// a second frame inside the first.
	input.Prompt = ""
	input.CharLimit = 0 // long pasted prompts are legitimate
	input.SetHeight(inputHeight)
	input.Focus()
	// Enter is intercepted as "send", so the textarea must not also insert a
	// newline for it.
	input.KeyMap.InsertNewline.SetEnabled(false)
	// The textarea's own ctrl+v reads the clipboard behind the interface's
	// back; disabling it keeps bracketed paste the single path in, which is
	// where oversized pastes get staged as attachments.
	input.KeyMap.Paste.SetEnabled(false)
	// ctrl+t cycles the reasoning effort instead of transposing characters.
	input.KeyMap.TransposeCharacterBackward.SetEnabled(false)

	spin := spinner.New()
	spin.Spinner = spinner.Dot

	return &Model{
		connect:  connect,
		greeting: randomGreeting(),
		// A size is assumed until the terminal reports one, so the opening can
		// draw immediately instead of showing a "starting…" placeholder.
		width:       80,
		height:      24,
		store:       store,
		profiles:    profiles,
		profileName: profileName,
		sess:        sess,
		input:       input,
		spinner:     spin,
		attachFocus: -1,
		viewAttach:  -1,
		viewMsg:     -1,
		editFrom:    -1,
		copiedBlock: -1,
		ctlFocus:    -1,
		permMode:    agent.Ask,
		ctlRow:      -1,
	}
}

func (m *Model) Init() tea.Cmd {
	return tea.Batch(textarea.Blink, splashTick(), connectCmd(m.connect))
}

// Err reports what the interface could not say for itself, so the command
// line can print it once the screen is gone: a connection failure that ended
// the session before it began, or a chat that could not be saved on the way
// out. The connection failure is reported when there are both — it is the
// reason the session ended, and nothing was said in a chat that never opened.
func (m *Model) Err() error {
	if m.connectErr != nil {
		return m.connectErr
	}
	return m.exitSaveErr
}

// splashTotal is how many ticks the opening runs for: long enough to draw every
// row, and never shorter than the minimum the image stays up for.
func (m *Model) splashTotal() int {
	return maxInt(layoutFor(m.width, m.height).steps(), splashMinTicks)
}

// splashTagline names what the interface is about to connect to.
func (m *Model) splashTagline() string {
	if m.client == nil {
		return "connecting…"
	}
	switch m.client.Route().Source {
	case client.SourceDemo:
		return "offline demo · canned replies, no network"
	case client.SourceLocal:
		return "this machine"
	default:
		return m.profileName + " · " + m.client.Route().Endpoint
	}
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {

	case tea.WindowSizeMsg:
		return m, m.resize(msg.Width, msg.Height)

	case tea.KeyMsg:
		return m.handleKey(msg)

	case tea.MouseMsg:
		return m, m.handleMouse(msg)

	case modelsMsg:
		return m, m.handleModels(msg)

	case searchDoneMsg:
		return m, m.applySearch(msg)

	case installProgressMsg:
		return m, m.handleInstallProgress(msg)

	case installTickMsg:
		if m.installing == "" {
			return m, nil
		}
		return m, installTick()

	case installDoneMsg:
		return m, m.handleInstallDone(msg)

	case removeDoneMsg:
		return m, m.handleRemoveDone(msg)

	case settingsLoadedMsg:
		return m, m.handleSettingsLoaded(msg)

	case settingsSavedMsg:
		return m, m.handleSettingsSaved(msg)

	case settingsFlushMsg:
		return m, m.flushNudge(msg)

	case graphSumMsg:
		return m, m.handleGraphSum(msg)

	case streamEvent:
		// Not re-armed when it is stale: the stream it came from has been
		// put away, and nothing should keep reading it.
		if !m.ownsStream(msg.gen) {
			return m, nil
		}
		return m, m.handleStreamEvent(msg)

	case streamClosedMsg:
		if !m.ownsStream(msg.gen) {
			return m, nil
		}
		return m, m.finishStream()

	case connectedMsg:
		if msg.err != nil {
			// Nothing to chat with; let the command line report why.
			m.connectErr = msg.err
			m.quitting = true
			return m, tea.Quit
		}
		m.client = msg.client
		return m, tea.Batch(loadModels(m.client), loadInfo(m.client))

	case infoMsg:
		if msg.ok {
			m.searchKnown, m.searchOnServer, m.searchInstallable = true, msg.search, msg.installable
		}
		return m, nil

	case slideTickMsg:
		if !m.sliding {
			return m, nil
		}
		if time.Since(m.slideStart) >= slideDuration {
			m.sliding = false
			return m, nil
		}
		return m, slideTick()

	case splashTickMsg:
		if m.splashDone {
			return m, nil
		}
		m.splashScan++
		// The opening also serves as the loading screen, so it holds until the
		// connection resolves rather than handing over to an interface that has
		// nothing behind it yet.
		if m.splashScan > m.splashTotal() && m.client != nil {
			m.splashDone = true
			// Deferred while the opening had the screen; do it now.
			m.rebuildCache()
			m.refreshViewport(true)
			return m, nil
		}
		return m, splashTick()

	case toolDoneMsg:
		return m, m.toolDone(msg)

	case devicesMsg:
		return m, m.gotDevices(msg)

	case hostConnectedMsg:
		return m, m.hostConnected(msg)

	case tickMsg:
		if !m.streaming {
			return m, nil
		}
		// Roughly every two seconds, so it reads as progress rather than noise.
		m.thinkingStep++
		if m.thinkingStep%26 == 0 {
			m.thinkingIdx++
		}
		if m.dirty {
			m.dirty = false
			m.refreshViewport(true)
		}
		return m, tick()

	case statusExpiredMsg:
		// Only clear if no newer status has replaced this one.
		if int(msg) == m.statusSeq {
			m.status = ""
			m.statusErr = false
		}
		return m, nil

	case copiedExpiredMsg:
		// Only revert if this timer belongs to the latest copy.
		if int(msg) == m.copiedSeq && m.copiedBlock >= 0 {
			m.copiedBlock = -1
			m.rebuildCache()
			m.refreshViewport(true)
		}
		return m, nil

	case spinner.TickMsg:
		if !m.streaming && !m.toolRunning {
			return m, nil
		}
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(msg)
		// While no tokens have arrived the spinner is the only moving thing,
		// so the pane has to repaint with it.
		if m.streamBuf == "" {
			m.refreshViewport(true)
		}
		return m, cmd
	}

	return m, nil
}

// resize recomputes the layout and re-renders at the new width.
func (m *Model) resize(width, height int) tea.Cmd {
	m.width, m.height = width, height
	// The old screen's cell coordinates mean nothing on the new one.
	m.clearSelection()

	paneHeight := height - chromeHeight
	if paneHeight < 3 {
		paneHeight = 3
	}

	if !m.ready {
		m.viewport = viewport.New(width, paneHeight)
		m.ready = true
	} else {
		m.viewport.Width = width
		m.viewport.Height = paneHeight
	}
	m.input.SetWidth(width)

	// The markdown renderer is width-bound, so it is discarded here and rebuilt
	// on demand. Building it eagerly would put it on the startup path, and
	// glamour's auto style asks the terminal for its background colour, which
	// means waiting on a reply before the opening can paint.
	m.renderer = nil
	if m.splashDone {
		m.rebuildCache()
		m.refreshViewport(true)
	}

	return nil
}

// refreshViewport rewrites the chat pane, optionally sticking to the bottom.
func (m *Model) refreshViewport(follow bool) {
	if !m.ready {
		return
	}
	// Only auto-scroll if the user was already at the bottom; yanking the view
	// down while they are reading scrollback is infuriating.
	atBottom := m.viewport.AtBottom()
	content := padLines(m.conversation(), uiPadX)
	m.paneLines = strings.Split(content, "\n")
	m.viewport.SetContent(content)
	if follow && atBottom {
		m.viewport.GotoBottom()
	}
}

// setStatus shows a transient message on the status bar.
func (m *Model) setStatus(text string, isErr bool) tea.Cmd {
	m.status = text
	m.statusErr = isErr
	m.statusSeq++
	seq := m.statusSeq
	return tea.Tick(statusLifetime, func(time.Time) tea.Msg { return statusExpiredMsg(seq) })
}

func (m *Model) handleModels(msg modelsMsg) tea.Cmd {
	if msg.err != nil {
		return m.setStatus("could not list models: "+msg.err.Error(), true)
	}
	m.models = msg.models

	// A brand new session has no model yet; adopt the server's first one so the
	// user can start typing immediately instead of hunting through a picker.
	if m.sess.Model == "" && len(m.models) > 0 {
		m.sess.Model = m.models[0].ID
		m.rebuildCache()
		m.refreshViewport(true)
	}
	if len(m.models) == 0 {
		return m.setStatus("no models installed — /install llama3.2 (or any hf:owner/repo, URL or .gguf)", true)
	}
	// The session can arrive with a model the server no longer has: the one
	// remembered on the profile, --model, or a resumed chat's, deleted or
	// renamed since. Say so now, rather than leaving it to a 404 on the first
	// message. The choice of replacement stays with the user.
	if !m.serverHasModel(m.sess.Model) {
		return m.setStatus("model "+m.sess.Model+" is not on this server — ctrl+p to choose another", true)
	}
	return nil
}

// serverHasModel reports whether the server lists a model under this name,
// reading names the way Ollama does.
func (m *Model) serverHasModel(name string) bool {
	want := modelRef(name)
	for _, mod := range m.models {
		if strings.EqualFold(modelRef(mod.ID), want) {
			return true
		}
	}
	return false
}

// modelRef spells out the tag Ollama assumes when a model is named without
// one, so "llama3.2" and the "llama3.2:latest" the server lists compare
// equal. Only the last path segment can carry a tag — a colon earlier in the
// name is a registry's port.
func modelRef(name string) string {
	if strings.Contains(name[strings.LastIndex(name, "/")+1:], ":") {
		return name
	}
	return name + ":latest"
}

// View renders the frame, remembers it for the selection machinery, and
// paints any active highlight on top.
func (m *Model) View() string {
	frame := m.viewFrame()
	m.locateControls(frame)
	m.lastFrame = frame
	return m.applyHover(m.applySelection(frame))
}

func (m *Model) viewFrame() string {
	if m.quitting {
		return ""
	}

	if !m.splashDone {
		return renderSplash(m.width, m.height, m.splashScan, m.splashTagline())
	}

	// The pickers and the help float over the conversation rather than
	// replacing it — the chat is the context those decisions are made in.
	// The graph is the exception: a tree wants the whole screen.
	base := m.baseView()
	if m.graphOpen {
		base = m.graphView()
	}
	switch {
	case m.showHelp:
		return m.helpOverlay(base)
	case m.settings != nil:
		return m.settingsOverlay(base)
	case m.mode == pickerModel, m.mode == pickerGraphModel, m.mode == pickerComputer:
		return m.modelPopover(base)
	case m.mode == pickerSession:
		return m.sessionSidebar(base)
	case m.viewAttach >= 0:
		return m.attachmentPopover(base)
	case m.viewMsg >= 0:
		return m.messagePopover(base)
	}
	return base
}

// baseView is the conversation itself: an untouched one gets the composer in
// the middle of the screen; everything else is the docked layout, including
// the frames where the composer is still on its way down.
func (m *Model) baseView() string {
	if m.sess.Empty() && !m.streaming && !m.sliding {
		return m.welcomeView()
	}
	return m.chatView()
}

// persist saves the session, surfacing failures rather than losing history
// silently.
func (m *Model) persist() tea.Cmd {
	if err := m.store.Save(m.sess); err != nil {
		return m.setStatus("could not save session: "+err.Error(), true)
	}
	return nil
}

// statusAfterSave reports the routine outcome of an action that also saved the
// session — unless the save failed. persist has by then put the failure on the
// status bar, and a cheerful "new chat" or "model: …" set straight after
// replaced it before it was ever painted: history was being lost with nothing
// on screen to say so, which is the one thing persist exists to prevent.
func (m *Model) statusAfterSave(saveCmd tea.Cmd, text string) tea.Cmd {
	if saveCmd != nil {
		return saveCmd
	}
	return m.setStatus(text, false)
}

// rememberSystem records the system prompt on the profile, so the next chat
// with this server starts with it — and so clearing it sticks. The profile
// has always had the field and new sessions have always been seeded from it;
// nothing wrote it. A profile with no entry (the offline demo) has nowhere to
// keep one.
func (m *Model) rememberSystem() {
	prof, ok := m.profiles.Entries[m.profileName]
	if !ok || prof.System == m.sess.System {
		return
	}
	system := m.sess.System
	prof.System = system
	_, _ = config.UpdateProfiles(func(p *config.Profiles) error {
		if entry, ok := p.Entries[m.profileName]; ok {
			entry.System = system
		}
		return nil
	})
}

// rememberModel records the model choice on the profile so the next launch
// starts where the user left off.
func (m *Model) rememberModel() {
	prof, ok := m.profiles.Entries[m.profileName]
	if !ok || prof.Model == m.sess.Model {
		return
	}
	prof.Model = m.sess.Model
	_, _ = config.UpdateProfiles(func(p *config.Profiles) error {
		if entry, ok := p.Entries[m.profileName]; ok {
			entry.Model = m.sess.Model
		}
		return nil
	})
}
