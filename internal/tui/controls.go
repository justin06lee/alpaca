package tui

import (
	"context"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/justin06lee/alpaca/internal/agent"
	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/config"
)

// The composer's foot carries the controls: the model, how hard it thinks,
// how much it may do in the folder before asking, whether it has a computer
// of its own, and whether it may search the web. They are plain text, the way a status line is. ↓ from the last line of the text moves onto them; ←/→ or h/l move
// along them; enter opens one, spelling out its choices in place (the model
// opens the model picker); esc or ↑ goes back. A click does the same, and
// the first three have a key of their own — ctrl+p, ctrl+t, shift+tab.

type controlKind int

const (
	ctlNone controlKind = iota
	ctlModel
	ctlEffort
	ctlPerm
	ctlComputer
	ctlSearch
	ctlSettings
)

// effortLevels are the choices, in cycling order. "" lets the model decide.
var effortLevels = []string{"", "none", "low", "medium", "high"}

func effortLabel(e string) string {
	switch e {
	case "":
		return "auto"
	case "none":
		return "off"
	}
	return e
}

// prof is the profile this chat remembers its choices on, or nil.
func (m *Model) prof() *config.Profile {
	if m.profiles == nil {
		return nil
	}
	return m.profiles.Entries[m.profileName]
}

func (m *Model) effort() string {
	if p := m.prof(); p != nil {
		return p.Effort
	}
	return m.effortChoice
}

func (m *Model) searchAllowed() bool {
	if p := m.prof(); p != nil {
		return !p.NoSearch
	}
	return !m.noSearchChoice
}

// setEffort records the choice for this server, like the model.
func (m *Model) setEffort(e string) tea.Cmd {
	m.effortChoice = e
	if p := m.prof(); p != nil && p.Effort != e {
		p.Effort = e
		_, _ = config.UpdateProfiles(func(all *config.Profiles) error {
			if entry, ok := all.Entries[m.profileName]; ok {
				entry.Effort = e
			}
			return nil
		})
	}
	return m.setStatus("effort: "+effortLabel(e), false)
}

func (m *Model) setSearchAllowed(allowed bool) tea.Cmd {
	m.noSearchChoice = !allowed
	if p := m.prof(); p != nil && p.NoSearch == allowed {
		p.NoSearch = !allowed
		_, _ = config.UpdateProfiles(func(all *config.Profiles) error {
			if entry, ok := all.Entries[m.profileName]; ok {
				entry.NoSearch = !allowed
			}
			return nil
		})
	}
	if allowed {
		return m.setStatus("web search: on", false)
	}
	return m.setStatus("web search: off", false)
}

// cycleEffort moves to the next effort level (ctrl+t).
func (m *Model) cycleEffort() tea.Cmd {
	cur := m.effort()
	for i, e := range effortLevels {
		if e == cur {
			return m.setEffort(effortLevels[(i+1)%len(effortLevels)])
		}
	}
	return m.setEffort("")
}

// setPermMode changes how much the model may do without asking. A call
// waiting on a yes that the new mode would not ask about goes ahead.
func (m *Model) setPermMode(mode agent.Mode) tea.Cmd {
	m.permMode = mode
	note := "permissions: " + mode.Label()
	switch mode {
	case agent.AskAll:
		note += " — every step waits for your yes"
	case agent.Ask:
		note += " — writes, edits and commands wait for your yes"
	case agent.AutoEdit:
		note += " — file changes and desk actions go ahead; commands still ask"
	case agent.Yolo:
		note += " — nothing asks: edits and commands just run"
	}
	status := m.setStatus(note, false)
	if m.asking() && !m.needsYes(m.pending[0]) {
		return tea.Batch(status, m.runTool(m.pending[0]))
	}
	return status
}

// cyclePermMode moves to the next permission mode (shift+tab).
func (m *Model) cyclePermMode() tea.Cmd {
	if m.work == nil {
		return m.setStatus("the model has no tools in this chat (started with --no-tools)", true)
	}
	for i, mode := range agent.Modes {
		if mode == m.permMode {
			return m.setPermMode(agent.Modes[(i+1)%len(agent.Modes)])
		}
	}
	return m.setPermMode(agent.Ask)
}

// control is one control as drawn: its kind, the muted label before it and
// the value. off marks web search on a server that has none; loud marks a
// value worth noticing, like yolo.
type control struct {
	kind  controlKind
	label string
	value string
	off   bool
	loud  bool
}

// controls are the controls, in order. Permissions only show when the
// model has the folder to work in.
func (m *Model) controls() []control {
	model := m.sess.Model
	if model == "" {
		model = "choose a model"
	}
	search := control{kind: ctlSearch, label: "search", value: "on"}
	switch {
	case m.installing == searchRef:
		search = control{kind: ctlSearch, label: "search", value: "installing…", loud: true}
	case m.searchKnown && !m.searchOnServer && m.searchInstallable:
		// Opening it installs it.
		search = control{kind: ctlSearch, label: "search", value: "not installed", off: true}
	case m.searchKnown && !m.searchOnServer:
		search = control{kind: ctlSearch, value: "no web search", off: true}
	case !m.searchAllowed():
		search.value = "off"
	}
	out := []control{
		{kind: ctlModel, value: model},
		{kind: ctlEffort, label: "effort", value: effortLabel(m.effort())},
	}
	if m.work != nil {
		out = append(out, control{kind: ctlPerm, label: "permissions", value: m.permMode.Label(), loud: m.permMode == agent.Yolo})
	}
	if !m.ctlNoComputer {
		out = append(out, m.computerControl())
	}
	out = append(out, search)
	if m.ctlNoSettings {
		return out
	}
	// The last stop on the row: llama.cpp's settings, also ctrl+o. It says
	// so when the next message lets the model change them (ctrl+x).
	if m.settingsArmed {
		return append(out, control{kind: ctlSettings, label: "settings", value: "model may change", loud: true})
	}
	return append(out, control{kind: ctlSettings, value: "settings"})
}

// ctlSpan is where a control, or one of the open control's choices, sits:
// columns within the row while it is built, on screen once located.
type ctlSpan struct {
	kind controlKind
	// choice is the index into the open menu's items, or -1 for the control.
	choice int
	x0, x1 int
}

// seg is a run of the row in one style.
type seg struct {
	text  string
	style lipgloss.Style
	span  *ctlSpan
}

const ctlSep = "  ·  "

// controlSegs lays the controls out as plain runs of text: muted labels,
// values in the text colour, the focused control lit the way a focused
// attachment chip is, and the open one spelled out as its choices in place.
// modelRoom, when positive, caps the model name's width; onlyOpen leaves
// out every control but the open one.
func (m *Model) controlSegs(modelRoom int, onlyOpen bool) []seg {
	var out []seg
	for i, c := range m.controls() {
		if onlyOpen && (m.menu == nil || m.menu.kind != c.kind) {
			continue
		}
		if i > 0 && !onlyOpen {
			out = append(out, seg{text: ctlSep, style: styleFaint})
		}
		if m.menu != nil && m.menu.kind == c.kind {
			out = append(out, seg{text: c.label, style: styleStatusKey})
			for j, label := range m.menu.labels {
				style := styleMuted
				switch {
				case j == m.menu.cursor:
					style = styleChipFocused
				case m.menu.items[j] == m.menu.current:
					style = styleControl
				}
				out = append(out, seg{text: "  "})
				out = append(out, seg{text: label, style: style, span: &ctlSpan{kind: c.kind, choice: j}})
			}
			continue
		}
		value := c.value
		if c.kind == ctlModel && modelRoom > 0 && lipgloss.Width(value) > modelRoom {
			value = truncate(value, maxInt(2, modelRoom))
		}
		span := &ctlSpan{kind: c.kind, choice: -1}
		if i == m.ctlFocus && m.menu == nil {
			text := value
			if c.label != "" {
				text = c.label + " " + value
			}
			out = append(out, seg{text: text, style: styleChipFocused, span: span})
			continue
		}
		valueStyle := styleControl
		switch {
		case c.off:
			valueStyle = styleFaint
		case c.loud:
			valueStyle = styleWarn
		}
		if c.label != "" {
			out = append(out, seg{text: c.label + " ", style: styleMuted, span: span})
			span = &ctlSpan{kind: c.kind, choice: -1}
		}
		out = append(out, seg{text: value, style: valueStyle, span: span})
	}
	return out
}

func segsWidth(segs []seg) int {
	n := 0
	for _, s := range segs {
		n += lipgloss.Width(s.text)
	}
	return n
}

// controlsKeys are the keys for the controls row while it has the keyboard,
// shown on the status bar the way an editor shows its mode there.
func (m *Model) controlsKeys() string {
	pairs := [][2]string{{"←/→ h/l", "move"}, {"enter", "open"}, {"esc", "back"}}
	if m.menu != nil {
		pairs = [][2]string{{"←/→ h/l", "choose"}, {"enter", "set"}, {"esc", "back"}}
	}
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = styleStatusKey.Render(p[0]) + styleMuted.Render(" "+p[1])
	}
	return strings.Join(parts, styleMuted.Render(" · "))
}

// controlsRow draws the controls, with "? for keys" at the far right when
// there is room for it, and records where each control landed in the row.
func (m *Model) controlsRow(width int) string {
	// A long model name gives way first, down to floor columns.
	fit := func(floor int) []seg {
		segs := m.controlSegs(0, false)
		if over := segsWidth(segs) - width; over > 0 {
			name := lipgloss.Width(m.controls()[0].value)
			segs = m.controlSegs(maxInt(minInt(floor, name), name-over), false)
		}
		return segs
	}
	m.ctlNoSettings, m.ctlNoComputer = false, false
	segs := fit(16)
	if segsWidth(segs) > width {
		// Then the settings control, which ctrl+o reaches anyway, and the
		// computer while it is off, which /computer reaches.
		m.ctlNoSettings = true
		segs = fit(16)
		if segsWidth(segs) > width && !m.computerOn() {
			m.ctlNoComputer = true
			segs = fit(16)
		}
		if segsWidth(segs) > width {
			segs = fit(6)
		}
		if last := len(m.controls()) - 1; m.ctlFocus > last {
			m.ctlFocus = last
		}
	}
	if segsWidth(segs) > width && m.menu != nil {
		// Still too narrow for every control beside the open one's
		// choices: the choices get the row until one is picked.
		segs = m.controlSegs(0, true)
	}
	var b strings.Builder
	m.drawnSpans = m.drawnSpans[:0]
	x := 0
	for _, s := range segs {
		w := lipgloss.Width(s.text)
		if s.span != nil {
			sp := *s.span
			sp.x0, sp.x1 = x, x+w
			// A label and its value are one control to the mouse.
			if n := len(m.drawnSpans); n > 0 && sp.choice < 0 && m.drawnSpans[n-1].kind == sp.kind && m.drawnSpans[n-1].choice < 0 {
				m.drawnSpans[n-1].x1 = sp.x1
			} else {
				m.drawnSpans = append(m.drawnSpans, sp)
			}
		}
		b.WriteString(s.style.Render(s.text))
		x += w
	}
	row := b.String()
	hints := []string{"? for keys"}
	if m.ctlNoSettings {
		hints = []string{"^o settings  ? keys", "^o settings"}
	}
	for _, hint := range hints {
		if m.ctlFocus < 0 && width-x-lipgloss.Width(hint) >= 3 {
			row += strings.Repeat(" ", width-x-lipgloss.Width(hint)) + styleFaint.Render(hint)
			break
		}
	}
	row = truncate(row, width)
	m.drawnRow = ansi.Strip(row)
	return row
}

// locateControls finds the controls row in a rendered frame. The frame is
// the only place its position is known: the composer moves between the
// welcome screen, the slide and the chat.
func (m *Model) locateControls(frame string) {
	m.ctlRow, m.ctlSpans = -1, m.ctlSpans[:0]
	if m.drawnRow == "" {
		return
	}
	lines := strings.Split(ansi.Strip(frame), "\n")
	for y := len(lines) - 1; y >= 0; y-- {
		at := strings.Index(lines[y], m.drawnRow)
		if at < 0 {
			continue
		}
		left := lipgloss.Width(lines[y][:at])
		m.ctlRow = y
		for _, s := range m.drawnSpans {
			if s.x1 > lipgloss.Width(m.drawnRow) {
				break // cut off on a narrow screen
			}
			s.x0 += left
			s.x1 += left
			m.ctlSpans = append(m.ctlSpans, s)
		}
		return
	}
}

// controlMenu is the open control's choices, spelled out in the row.
type controlMenu struct {
	kind    controlKind
	items   []string // values
	labels  []string
	current string // the value in force
	cursor  int
}

// focusControls moves the keyboard from the text onto the controls row.
func (m *Model) focusControls(i int) {
	m.ctlFocus = i
	m.input.Blur()
}

// atLastInputRow reports whether the text's cursor is on its bottom row,
// soft-wrapped rows included, where ↓ has nowhere left to go in the text.
func (m *Model) atLastInputRow() bool {
	info := m.input.LineInfo()
	return m.input.Line() == m.input.LineCount()-1 && info.RowOffset >= info.Height-1
}

// leaveControls hands the keyboard back to the text.
func (m *Model) leaveControls() {
	m.ctlFocus = -1
	m.menu = nil
	m.input.Focus()
}

// focusInput refocuses the text unless the controls row holds the keyboard.
func (m *Model) focusInput() {
	if m.ctlFocus < 0 {
		m.input.Focus()
	}
}

func (m *Model) openControlMenu(kind controlKind) tea.Cmd {
	for i, c := range m.controls() {
		if c.kind == kind {
			m.focusControls(i)
		}
	}
	switch kind {
	case ctlModel:
		m.leaveControls()
		return m.openModelPicker()
	case ctlSettings:
		m.leaveControls()
		return m.openSettings("")
	case ctlEffort:
		menu := &controlMenu{kind: kind, items: effortLevels, current: m.effort()}
		for i, e := range effortLevels {
			menu.labels = append(menu.labels, effortLabel(e))
			if e == menu.current {
				menu.cursor = i
			}
		}
		m.menu = menu
	case ctlPerm:
		menu := &controlMenu{kind: kind, current: string(m.permMode)}
		for i, mode := range agent.Modes {
			menu.items = append(menu.items, string(mode))
			menu.labels = append(menu.labels, mode.Label())
			if mode == m.permMode {
				menu.cursor = i
			}
		}
		m.menu = menu
	case ctlComputer:
		menu, cmd := m.computerMenu()
		if menu == nil {
			m.leaveControls()
			return cmd
		}
		m.menu = menu
	case ctlSearch:
		if m.searchKnown && !m.searchOnServer {
			m.leaveControls()
			if m.searchInstallable {
				return m.startSearchInstall()
			}
			return m.setStatus("this server has no web search, and cannot install it itself", true)
		}
		menu := &controlMenu{kind: kind, items: []string{"on", "off"}, labels: []string{"on", "off"}, current: "on"}
		if !m.searchAllowed() {
			menu.cursor, menu.current = 1, "off"
		}
		m.menu = menu
	}
	return nil
}

// chooseMenu applies a choice and hands the keyboard back to the text.
func (m *Model) chooseMenu(i int) tea.Cmd {
	menu := m.menu
	m.leaveControls()
	if menu == nil || i < 0 || i >= len(menu.items) {
		return nil
	}
	switch menu.kind {
	case ctlEffort:
		return m.setEffort(menu.items[i])
	case ctlPerm:
		return m.setPermMode(agent.Mode(menu.items[i]))
	case ctlSearch:
		return m.setSearchAllowed(menu.items[i] == "on")
	case ctlComputer:
		return m.setComputer(menu.items[i] == "on")
	}
	return nil
}

// handleControlKey drives the controls row while it has the keyboard: arrows
// or h/l along it, enter, space or ↓/j to open one, esc or ↑/k back.
func (m *Model) handleControlKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	last := len(m.controls()) - 1
	switch msg.String() {
	case "left", "h":
		m.ctlFocus = maxInt(0, m.ctlFocus-1)
		return m, nil
	case "right", "l":
		m.ctlFocus = minInt(last, m.ctlFocus+1)
		return m, nil
	case "enter", " ", "down", "j":
		return m, m.openControlMenu(m.controls()[m.ctlFocus].kind)
	case "esc", "up", "k":
		m.leaveControls()
		return m, nil
	}
	// Any other key belongs to the composer, as it does from the attachment
	// chips, so typing never feels trapped in the row.
	m.leaveControls()
	return m.handleChatKey(msg)
}

// handleMenuKey drives the open control's choices.
func (m *Model) handleMenuKey(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "left", "h", "shift+tab":
		m.menu.cursor = maxInt(0, m.menu.cursor-1)
	case "right", "l", "tab":
		m.menu.cursor = minInt(len(m.menu.items)-1, m.menu.cursor+1)
	case "enter", " ":
		return m.chooseMenu(m.menu.cursor)
	case "esc", "q", "up", "k":
		m.menu = nil // back to the row, on the same control
	}
	return nil
}

// clickControls handles a click on the controls row, reporting whether the
// click was theirs. Any click elsewhere puts the keyboard back in the text.
func (m *Model) clickControls(x, y int) (tea.Cmd, bool) {
	if y == m.ctlRow {
		for _, s := range m.ctlSpans {
			if x < s.x0 || x >= s.x1 {
				continue
			}
			if s.choice >= 0 && m.menu != nil {
				return m.chooseMenu(s.choice), true
			}
			if m.menu != nil && m.menu.kind == s.kind {
				return nil, true
			}
			m.menu = nil
			return m.openControlMenu(s.kind), true
		}
	}
	if m.ctlFocus >= 0 {
		m.leaveControls()
	}
	return nil, false
}

// infoMsg reports what the server can do.
type infoMsg struct {
	search      bool
	installable bool
	ok          bool
}

func loadInfo(c *client.Client) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		info, err := c.Info(ctx)
		if err != nil {
			return infoMsg{}
		}
		return infoMsg{search: info.Search.Enabled, installable: info.Search.Installable, ok: true}
	}
}
