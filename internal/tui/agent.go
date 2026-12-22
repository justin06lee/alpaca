package tui

import (
	"context"
	"fmt"
	"hash/fnv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/justin06lee/alpaca/internal/agent"
	"github.com/justin06lee/alpaca/internal/client"
)

// The agent loop. When the model's reply ends in tool calls, each is planned,
// asked about if it changes anything, run here in the project folder, and its
// result goes back to the model as a tool turn; then the model carries on.
// The loop ends when a reply has no calls, the user declines one, esc stops
// it, or it has run maxAgentRounds times for one message.

// maxAgentRounds bounds the tool rounds one message may set off, so a model
// stuck calling tools stops and hands back to the user.
const maxAgentRounds = 40

// WithWorkspace lets the model work in dir: read, search, edit, run.
func (m *Model) WithWorkspace(dir string) error {
	w, err := agent.New(dir)
	if err != nil {
		return err
	}
	m.work = w
	m.workPrompt = w.SystemPrompt()
	return nil
}

// toolsOn reports whether this request carries the tools.
func (m *Model) toolsOn() bool {
	return m.work != nil && !m.noTools[m.sess.Model]
}

// wire is the conversation as sent: the session's, with the agent's own
// system prompt ahead of the user's when the tools go with it.
func (m *Model) wire() []client.Message {
	msgs := m.sess.Wire()
	prompt := ""
	if m.toolsOn() {
		prompt = m.workPrompt
	}
	if m.computerOn() {
		if prompt == "" {
			prompt = "You are alpaca, an assistant on the user's machine."
		}
		prompt += "\n" + agent.DeskPrompt(m.desk.Chosen())
	}
	if prompt == "" {
		return msgs
	}
	if len(msgs) > 0 && msgs[0].Role == client.RoleSystem {
		msgs[0].Content = prompt + "\n\n" + msgs[0].Content
		return msgs
	}
	return append([]client.Message{{Role: client.RoleSystem, Content: prompt}}, msgs...)
}

// toolDoneMsg is a call that finished; gen is the agent turn it belongs to.
type toolDoneMsg struct {
	gen    int
	result agent.Result
}

// shownTool is what the transcript shows for a tool turn run in this
// session: a saved chat reopened later has only what went to the model.
type shownTool struct {
	title   string
	summary string
	detail  string
	failed  bool
}

// busy reports whether the conversation is mid-turn: a reply streaming, or
// tool calls waiting on a yes or running.
func (m *Model) busy() bool {
	return m.streaming || m.agentActive()
}

func (m *Model) agentActive() bool {
	return len(m.pending) > 0
}

// asking reports a call waiting on the user's yes.
func (m *Model) asking() bool {
	return len(m.pending) > 0 && !m.toolRunning
}

// beginTools takes up the calls a reply ended with.
func (m *Model) beginTools(calls []client.ToolCall) tea.Cmd {
	m.agentGen++
	m.pending = m.pending[:0]
	for _, call := range calls {
		m.pending = append(m.pending, m.planCall(call))
	}
	return m.nextTool()
}

// nextTool runs the next call, asks about it, or — every call answered —
// hands the results back to the model.
func (m *Model) nextTool() tea.Cmd {
	if len(m.pending) == 0 {
		m.agentRounds++
		if m.agentRounds >= maxAgentRounds {
			m.refreshViewport(true)
			return m.setStatus(fmt.Sprintf("stopped after %d tool rounds — say \"continue\" to keep going", maxAgentRounds), false)
		}
		return m.startStream()
	}
	p := m.pending[0]
	if m.needsYes(p) {
		// Waits for y, a or n (handleApprovalKey).
		m.refreshViewport(true)
		return nil
	}
	return m.runTool(p)
}

// needsYes reports whether a call waits for the user under the current
// permission mode and what they have already said always to.
func (m *Model) needsYes(p agent.Plan) bool {
	return m.permMode.Asks(p) && !m.allowed[p.AllowKey()]
}

// SetPermissions starts the chat in a permission mode.
func (m *Model) SetPermissions(mode agent.Mode) { m.permMode = mode }

// runTool carries out a call off the update loop.
func (m *Model) runTool(p agent.Plan) tea.Cmd {
	ctx, cancel := context.WithCancel(context.Background())
	m.toolCancel = cancel
	m.toolRunning = true
	m.toolStart = time.Now()
	gen, work := m.agentGen, m.work
	m.refreshViewport(true)
	if agent.IsSettingsTool(p.Name()) {
		access := m.settingsAccess()
		return tea.Batch(func() tea.Msg {
			return toolDoneMsg{gen: gen, result: agent.RunSettings(ctx, p, access)}
		}, m.spinner.Tick)
	}
	if p.IsDesk() {
		desk := m.desk
		return tea.Batch(func() tea.Msg {
			return toolDoneMsg{gen: gen, result: agent.RunDesk(ctx, p, desk)}
		}, m.spinner.Tick)
	}
	return tea.Batch(func() tea.Msg {
		return toolDoneMsg{gen: gen, result: work.Run(ctx, p)}
	}, m.spinner.Tick)
}

// toolDone records a finished call and moves on.
func (m *Model) toolDone(msg toolDoneMsg) tea.Cmd {
	if msg.gen != m.agentGen || len(m.pending) == 0 {
		return nil // a turn that was halted while this ran
	}
	m.toolRunning = false
	if m.toolCancel != nil {
		m.toolCancel()
		m.toolCancel = nil
	}
	p := m.pending[0]
	m.pending = m.pending[1:]
	m.recordTool(p, msg.result)
	if m.toolStopped {
		m.toolStopped = false
		m.answerRest("Error: stopped by the user.", "stopped")
		return tea.Batch(m.setStatus("stopped", false), m.persist())
	}
	return tea.Batch(m.nextTool(), m.persist())
}

// recordTool adds a call's result to the conversation.
func (m *Model) recordTool(p agent.Plan, r agent.Result) {
	msg := client.Message{Role: client.RoleTool, Content: r.Output, ToolCallID: p.CallID()}
	if m.shown == nil {
		m.shown = map[uint64]shownTool{}
	}
	m.shown[toolKey(msg)] = shownTool{title: p.Title, summary: r.Summary, detail: r.Detail, failed: r.Failed}
	m.sess.Append(msg)
	m.cacheLast()
	m.refreshViewport(true)
}

// answerRest gives every call still waiting the same answer, so the
// conversation never holds a call without its reply — a model template
// rejects one that does.
func (m *Model) answerRest(output, summary string) {
	for _, p := range m.pending {
		m.recordTool(p, agent.Result{Output: output, Summary: summary, Failed: true})
	}
	m.pending = m.pending[:0]
}

// handleApprovalKey answers the call waiting on a yes: y or enter runs it,
// a runs it and every later call of its kind in this chat, n or esc
// declines it and ends the turn.
func (m *Model) handleApprovalKey(msg tea.KeyMsg) tea.Cmd {
	p := m.pending[0]
	switch msg.String() {
	case "y", "Y", "enter":
		return m.runTool(p)
	case "a", "A":
		if m.allowed == nil {
			m.allowed = map[string]bool{}
		}
		m.allowed[p.AllowKey()] = true
		return m.runTool(p)
	case "shift+tab":
		return m.cyclePermMode()
	case "n", "N", "esc":
		m.pending = m.pending[1:]
		m.recordTool(p, agent.Declined())
		m.answerRest("The user declined an earlier action, so this one did not run.", "skipped")
		return tea.Batch(m.setStatus("declined — say what to do instead", false), m.persist())
	}
	return nil
}

// stopTool stops the call that is running; toolDone ends the turn.
func (m *Model) stopTool() {
	if m.toolRunning && m.toolCancel != nil {
		m.toolStopped = true
		m.toolCancel()
	}
}

// haltAgent ends a turn here and now, for when the conversation is about to
// be put away: the running call is stopped and every unanswered one is
// answered as stopped, so the saved chat stays well formed.
func (m *Model) haltAgent() {
	if !m.agentActive() {
		return
	}
	if m.toolCancel != nil {
		m.toolCancel()
		m.toolCancel = nil
	}
	m.toolRunning, m.toolStopped = false, false
	m.agentGen++
	m.answerRest("Error: stopped by the user.", "stopped")
}

// toolKey identifies a tool turn for the transcript's memory of it. Call ids
// repeat across replies on some engines, so the output goes into it too.
func toolKey(msg client.Message) uint64 {
	h := fnv.New64a()
	h.Write([]byte(msg.ToolCallID))
	h.Write([]byte{0})
	h.Write([]byte(msg.Content))
	return h.Sum64()
}

// uniqueCalls gives a reply's calls ids no other reply in the chat has.
func uniqueCalls(calls []client.ToolCall) []client.ToolCall {
	stamp := time.Now().UnixNano()
	out := make([]client.ToolCall, len(calls))
	for i, c := range calls {
		c.ID = fmt.Sprintf("call_%x_%d", stamp, i)
		if c.Type == "" {
			c.Type = "function"
		}
		out[i] = c
	}
	return out
}

// --- drawing ----------------------------------------------------------------

// callFor finds the call a tool turn answers, in the reply before it.
func (m *Model) callFor(i int, id string) (client.ToolCall, bool) {
	for j := i - 1; j >= 0; j-- {
		msg := m.sess.Messages[j]
		if msg.Role != client.RoleAssistant {
			continue
		}
		for _, c := range msg.ToolCalls {
			if c.ID == id {
				return c, true
			}
		}
		break
	}
	return client.ToolCall{}, false
}

// toolDetailMax is how many lines of a diff the transcript keeps.
const toolDetailMax = 24

// renderToolTurn draws one call and how it went: a mark, what it did, a
// muted summary, and for edits and commands a few lines of what changed.
func (m *Model) renderToolTurn(i int, msg client.Message) string {
	call, _ := m.callFor(i, msg.ToolCallID)
	title := agent.Describe(call)
	shown, ok := m.shown[toolKey(msg)]
	if !ok {
		shown = recalled(msg.Content)
	}
	if shown.title != "" {
		title = shown.title
	}
	mark := styleToolMark.Render("●")
	summary := styleMuted.Render(shown.summary)
	if shown.failed {
		mark = styleError.Render("✗")
		summary = styleError.Render(shown.summary)
	}
	// Indented to line up with the reply text around it.
	width := m.contentWidth() - 2
	head := "  " + mark + " " + styleToolTitle.Render(truncate(title, maxInt(10, width-lipgloss.Width(shown.summary)-4)))
	if shown.summary != "" {
		head += "  " + truncate(summary, maxInt(10, width-lipgloss.Width(head)-2))
	}
	var shot string
	if agent.IsDeskTool(call.Function.Name) {
		shot = m.shotPreview(screenshotPath(shown.detail, msg.Content), width)
	}
	if shown.detail == "" && shot == "" {
		return head
	}
	if shown.detail != "" {
		output := call.Function.Name == agent.ToolRun || agent.IsDeskTool(call.Function.Name)
		head += "\n" + padLines(renderDetail(shown.detail, output, width-2, toolDetailMax), 2)
	} else if shot != "" {
		// A reopened chat has the screenshot's file but not the line that
		// names it, which a click on the picture needs.
		head += "\n" + padLines(styleFaint.Render("  │ ")+styleMuted.Render("screenshot: "+screenshotPath("", msg.Content)), 2)
	}
	if shot != "" {
		head += "\n" + padLines(shot, 6)
	}
	return head
}

// recalled is what a saved tool turn can still say about itself.
func recalled(output string) shownTool {
	first, _, _ := strings.Cut(strings.TrimSpace(output), "\n")
	switch {
	case strings.HasPrefix(output, "Error: "):
		return shownTool{summary: strings.TrimPrefix(first, "Error: "), failed: true}
	case strings.HasPrefix(output, "The user declined"):
		return shownTool{summary: "declined", failed: true}
	}
	return shownTool{}
}

// renderDetail draws a diff in colour, or a command's output faint, each
// line indented under its call.
func renderDetail(detail string, output bool, width, max int) string {
	lines := strings.Split(detail, "\n")
	extra := 0
	if len(lines) > max {
		extra = len(lines) - max
		lines = lines[:max]
	}
	out := make([]string, 0, len(lines)+1)
	for _, l := range lines {
		l = ansi.Truncate(strings.ReplaceAll(l, "\t", "    "), maxInt(10, width-4), "…")
		switch {
		case output:
			out = append(out, styleFaint.Render("  │ ")+styleMuted.Render(l))
		case strings.HasPrefix(l, "+ "):
			out = append(out, "  "+styleDiffAdd.Render(l))
		case strings.HasPrefix(l, "- "):
			out = append(out, "  "+styleDiffDel.Render(l))
		default:
			out = append(out, "  "+styleFaint.Render(l))
		}
	}
	if extra > 0 {
		out = append(out, styleFaint.Render(fmt.Sprintf("  … %d more lines", extra)))
	}
	return strings.Join(out, "\n")
}

// approvalBody is what the composer shows while a call waits on a yes: what
// it will do, what it will change, and the keys.
func (m *Model) approvalBody(inner int) string {
	p := m.pending[0]
	var b strings.Builder
	b.WriteString(styleToolMark.Render("●") + " " + styleToolTitle.Render(truncate(p.Title, inner-2)))
	switch {
	case p.Name() == agent.ToolRun || p.Name() == agent.ToolDeskShell || p.Name() == agent.ToolDeskType ||
		(p.Name() == agent.ToolDeskScreen && p.Preview != ""):
		// The command itself, bright: it is the thing being agreed to. A
		// short one-line command is already whole in the title.
		if !strings.Contains(p.Preview, "\n") && lipgloss.Width(p.Title) <= inner-2 {
			break
		}
		for _, line := range strings.Split(p.Preview, "\n") {
			b.WriteString("\n  " + styleControl.Render(ansi.Truncate(line, maxInt(10, inner-4), "…")))
		}
	case p.Preview != "" && p.Name() != agent.ToolRead && p.Name() != agent.ToolList && p.Name() != agent.ToolSearch:
		rows := clampInt(m.height/2-6, 3, 30)
		b.WriteString("\n" + renderDetail(p.Preview, false, inner, rows))
	}
	kind := map[string]string{
		agent.ToolWrite: "writes", agent.ToolEdit: "edits", agent.ToolRun: "commands",
		agent.ToolRead: "reads", agent.ToolList: "listings", agent.ToolSearch: "searches",
		agent.ToolSetSettings: "settings changes",
	}[p.Name()]
	switch p.AllowKey() {
	case "desk":
		kind = "desk actions"
	case "desktop":
		kind = "actions on your desktop"
	}
	keys := []string{
		styleStatusKey.Render("y") + styleMuted.Render(" yes"),
		styleStatusKey.Render("a") + styleMuted.Render(" always allow "+kind+" in this chat"),
		styleStatusKey.Render("n") + styleMuted.Render(" no"),
	}
	b.WriteString("\n\n" + truncate(styleWarn.Render("allow?  ")+strings.Join(keys, styleMuted.Render(" · ")), inner))
	return b.String()
}

// toolLabel is the composer's line while a call runs.
func (m *Model) toolLabel() string {
	if len(m.pending) == 0 {
		return ""
	}
	label := m.pending[0].Title
	if took := time.Since(m.toolStart); took >= 2*time.Second {
		label += fmt.Sprintf(" · %ds", int(took.Seconds()))
	}
	return label
}
