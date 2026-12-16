package tui

import (
	"context"
	"errors"
	"math/rand"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/justin06lee/alpaca/internal/agent"
	"github.com/justin06lee/alpaca/internal/client"
)

// repaintInterval decouples the repaint rate from the token rate. A fast model
// emits tokens far quicker than a terminal can usefully redraw, and repainting
// per token would burn CPU re-running the markdown parser for frames nobody
// sees.
const repaintInterval = 80 * time.Millisecond

// streamBuffer is how many events may queue between the reader goroutine and
// the update loop before the reader has to wait.
const streamBuffer = 128

// Messages.
type (
	tickMsg          time.Time
	splashTickMsg    time.Time
	slideTickMsg     time.Time
	statusExpiredMsg int
	// copiedExpiredMsg reverts a code block's "copied!" control; the int is
	// the copiedSeq it belongs to, so a stale timer cannot undo a newer copy.
	copiedExpiredMsg int
	// streamClosedMsg says a reply's event channel has closed; gen is the
	// stream it speaks for (see Model.streamGen).
	streamClosedMsg struct{ gen int }

	modelsMsg struct {
		models []client.Model
		err    error
	}

	connectedMsg struct {
		client *client.Client
		err    error
	}

	searchDoneMsg struct {
		// epoch is the conversation the search was run from (see
		// Model.convEpoch). The results belong in that conversation and no
		// other, and a search can outlast it.
		epoch   int
		query   string
		results []client.SearchResult
		err     error
	}

	// streamEvent is one item from the in-flight reply.
	streamEvent struct {
		content string
		usage   *client.Usage
		finish  string
		err     error
		// note describes work the gateway did mid-turn, such as a web search.
		note string
		// calls are the tools the reply asked for, complete.
		calls []client.ToolCall
		// noTools reports a model that cannot call tools.
		noTools bool
		// gen is the stream this event came from (see Model.streamGen).
		gen int
	}
)

// splashInterval is one scanline. The sweep wants to be quick: the image should
// be complete and sitting there well before anything else is ready, rather than
// still drawing itself when the connection lands.
const splashInterval = 16 * time.Millisecond

// splashMinTicks keeps the finished image on screen for about a second and a
// half even when everything behind it is instant. Without a floor, a warm start
// finishes the reveal and hands over in the same breath, which reads as a flash
// rather than a splash.
const splashMinTicks = 95

// splashGrace is how many frames must pass before a keypress can dismiss the
// opening. It exists to outlast the replies a terminal sends to a TUI's startup
// queries, which would otherwise skip it before it is visible.
const splashGrace = 8

func splashTick() tea.Cmd {
	return tea.Tick(splashInterval, func(t time.Time) tea.Msg { return splashTickMsg(t) })
}

// slideInterval is finer than the opening's frame rate. The composer's vertical
// travel is quantised to whole rows and cannot be smoothed, so the width change
// is what carries the motion, and that has a column of resolution to spend on
// every frame it is given.
const slideInterval = 12 * time.Millisecond

func slideTick() tea.Cmd {
	return tea.Tick(slideInterval, func(t time.Time) tea.Msg { return slideTickMsg(t) })
}

func tick() tea.Cmd {
	return tea.Tick(repaintInterval, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// connectCmd opens the connection off the update loop, so the opening keeps
// animating while routes are raced.
func connectCmd(connect Connector) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		c, err := connect(ctx)
		return connectedMsg{client: c, err: err}
	}
}

func loadModels(c *client.Client) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		models, err := c.Models(ctx)
		return modelsMsg{models: models, err: err}
	}
}

// startStream kicks off a completion for the current conversation.
func (m *Model) startStream() tea.Cmd {
	if m.streaming {
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	m.streamCancel = cancel
	m.streaming = true
	m.streamGen++
	m.streamStopped = false
	m.streamBuf = ""
	m.streamErr = nil
	m.streamNotes = nil
	m.dirty = false
	m.streamStart = time.Now()
	m.lastUsage = nil
	m.thinkingIdx = rand.Intn(len(thinkingWords))
	m.thinkingStep = 0

	// Buffered so a burst of tokens does not block the reader goroutine
	// between Bubble Tea update cycles.
	events := make(chan streamEvent, streamBuffer)
	m.events = events

	m.streamCalls = nil
	req := client.ChatRequest{
		Model:    m.sess.Model,
		Messages: m.wire(),
		Effort:   m.effort(),
		NoSearch: !m.searchAllowed(),
	}
	if m.toolsOn() {
		req.Tools = agent.Tools()
	}
	c := m.client

	go func() {
		defer close(events)

		err := c.Chat(ctx, req, func(ch client.Chunk) error {
			if ch.Content == "" && ch.Usage == nil && ch.FinishReason == "" && ch.Event == "" && len(ch.ToolCalls) == 0 {
				return nil
			}
			select {
			case events <- streamEvent{
				content: ch.Content, usage: ch.Usage, finish: ch.FinishReason,
				note: describeEvent(ch), calls: ch.ToolCalls, noTools: ch.Event == "tools_unsupported",
			}:
			case <-ctx.Done():
				return ctx.Err()
			}
			return nil
		})
		if err != nil {
			// Blocking is safe: a stream still in service always has a reader
			// draining the channel, and one that was stopped has a cancelled
			// context. Giving up when the buffer happened to be full is how a
			// real failure used to vanish without a word on the status bar.
			select {
			case events <- streamEvent{err: err}:
			case <-ctx.Done():
			}
		}
	}()

	m.refreshViewport(true)
	return tea.Batch(waitForEvent(events, m.streamGen), m.spinner.Tick, tick())
}

// waitForEvent reads one event. Bubble Tea commands run once, so each event
// schedules the next read. Whatever it delivers is stamped with the stream's
// generation, so Update can tell a reply still in service from the tail of
// one it has already put away.
func waitForEvent(ch chan streamEvent, gen int) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return streamClosedMsg{gen: gen}
		}
		ev.gen = gen
		return ev
	}
}

// ownsStream reports whether a message stamped with gen belongs to the reply
// currently in service. Anything else is an echo from a stream that was
// settled or discarded, and acting on it would write one conversation's reply
// into another.
func (m *Model) ownsStream(gen int) bool {
	return m.streaming && gen == m.streamGen
}

// describeEvent renders a gateway event for the transcript.
func describeEvent(ch client.Chunk) string {
	switch ch.Event {
	case "":
		return ""
	case "search":
		return "searched the web — " + ch.Detail
	case "search_failed":
		return "web search failed — " + ch.Detail
	case "tools_unsupported":
		return ch.Detail + " cannot use tools, so it can only talk here — pick a model that can with ctrl+p"
	default:
		return ch.Event + " " + ch.Detail
	}
}

func (m *Model) handleStreamEvent(ev streamEvent) tea.Cmd {
	if ev.err != nil {
		m.streamErr = ev.err
	}
	if ev.note != "" {
		m.streamNotes = append(m.streamNotes, ev.note)
		m.dirty = true
	}
	if ev.content != "" {
		m.streamBuf += ev.content
		m.dirty = true
	}
	if ev.usage != nil {
		m.lastUsage = ev.usage
	}
	if len(ev.calls) > 0 {
		m.streamCalls = append(m.streamCalls, ev.calls...)
	}
	if ev.noTools {
		if m.noTools == nil {
			m.noTools = map[string]bool{}
		}
		m.noTools[m.sess.Model] = true
	}
	return waitForEvent(m.events, m.streamGen)
}

// endStream takes the in-flight reply out of service and hands back what it
// had written, along with how it ended. Retiring the generation is what makes
// this final: the reader goroutine may still have an event or its close on
// the way to Update, and neither will find a stream to act on.
func (m *Model) endStream() (text string, stopped bool, err error) {
	text, stopped, err = strings.TrimSpace(m.streamBuf), m.streamStopped, m.streamErr

	m.streaming = false
	m.streamGen++
	m.streamStopped = false
	m.streamBuf = ""
	m.streamErr = nil
	m.lastElapsed = time.Since(m.streamStart)
	if m.streamCancel != nil {
		m.streamCancel()
		m.streamCancel = nil
	}
	return text, stopped, err
}

// finishStream commits the reply to the conversation that asked for it. It
// runs when the event channel closes, or earlier through settleStream — either
// way this is the one place a reply leaves the stream and enters the session.
func (m *Model) finishStream() tea.Cmd {
	if !m.streaming {
		return nil
	}
	calls := m.streamCalls
	m.streamCalls = nil
	text, stopped, err := m.endStream()
	// Calls are only taken up from a reply that finished: one stopped or cut
	// off may hold calls the model had not finished asking for.
	if stopped || err != nil || m.work == nil {
		calls = nil
	}
	calls = uniqueCalls(calls)

	// Partial output is kept even when the stream failed or was interrupted:
	// half an answer is usually still worth having, and silently discarding
	// what the user watched appear is worse than showing it with a note.
	if text != "" || len(calls) > 0 {
		m.sess.Append(client.Message{Role: client.RoleAssistant, Content: text, ToolCalls: calls})
		m.cacheLast()
	}
	if len(calls) > 0 {
		m.refreshViewport(true)
		return tea.Batch(m.beginTools(calls), m.persist())
	}

	var cmd tea.Cmd
	switch {
	// The user's own stop is recorded when they ask for it rather than read
	// back off the stream: whether the cancellation error wins the race onto
	// the channel is luck, and "stopped" should not be.
	case stopped || errors.Is(err, context.Canceled):
		cmd = m.setStatus("stopped", false)
	case err != nil:
		cmd = m.setStatus(err.Error(), true)
	}

	m.refreshViewport(true)
	m.focusInput()

	if saveCmd := m.persist(); saveCmd != nil && cmd == nil {
		cmd = saveCmd
	}
	return tea.Batch(cmd, textarea.Blink)
}

// stopStream cancels an in-flight reply. The channel close that follows drives
// finishStream, so cleanup happens in exactly one place.
func (m *Model) stopStream() {
	if !m.streaming {
		return
	}
	m.streamStopped = true
	if m.streamCancel != nil {
		m.streamCancel()
	}
}

// settleStream stops an in-flight reply and commits it here and now, for the
// moments that cannot wait for the channel to close: the session is about to
// be swapped for another, or the program is about to exit. Waiting used to
// mean the commit ran against whichever conversation was open by then — the
// partial reply landed in the new chat, and the one that asked for it was
// saved without it.
//
// What is committed is exactly what has been folded into the buffer so far.
// Events still queued in the channel are deliberately left there: the pending
// waitForEvent has usually already taken the one in front of them and is
// carrying it to Update, so draining the queue from here would stitch the
// reply together with a hole in it. A reply cut a few tokens short is the
// honest version of one that was interrupted.
func (m *Model) settleStream() tea.Cmd {
	if !m.streaming {
		return nil
	}
	m.stopStream()
	return m.finishStream()
}

// discardStream stops an in-flight reply and throws away what it had written,
// for when the conversation it belongs to is being emptied.
func (m *Model) discardStream() {
	if !m.streaming {
		return
	}
	m.stopStream()
	m.endStream()
	m.focusInput()
}
