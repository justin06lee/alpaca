package tui

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/justin06lee/alpaca/internal/agent"
	"github.com/justin06lee/alpaca/internal/client"
)

// testDesk stands in for the computer. It has a host unless noHost is set,
// until one is added.
type testDesk struct {
	mu     sync.Mutex
	calls  []string
	noHost bool
}

func (d *testDesk) Call(_ context.Context, tool string, _ map[string]any) (agent.DeskAnswer, error) {
	d.mu.Lock()
	d.calls = append(d.calls, tool)
	d.mu.Unlock()
	return agent.DeskAnswer{Text: "Example Domain\nhttps://example.com/\n\nThis domain is for use in documentation examples."}, nil
}

func (d *testDesk) OnOwnDesktop() bool { return false }
func (d *testDesk) Ready() bool        { return !d.noHost }

func (d *testDesk) AddHost(code string) (string, error) {
	if !strings.HasPrefix(code, "hollow1-") {
		return "", errors.New("not a connect code")
	}
	d.noHost = false
	return "tenet", nil
}

func (d *testDesk) called() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.calls...)
}

func hasTool(tools []client.Tool, name string) bool {
	for _, t := range tools {
		if t.Function.Name == name {
			return true
		}
	}
	return false
}

func TestTheComputerIsOffUntilSwitchedOn(t *testing.T) {
	m, _ := agentModel(t)
	desk := &testDesk{}
	m.WithComputer(desk)
	m.Update(tea.WindowSizeMsg{Width: 180, Height: 40})

	if hasTool(m.requestTools(), agent.ToolDeskOpen) || strings.Contains(m.wire()[0].Content, "desk_new") {
		t.Fatal("desk tools went out with the computer off")
	}
	if p := m.planCall(deskCallMsg(agent.ToolDeskOpen, `{"url":"example.com"}`)); p.Err == nil || !strings.Contains(p.Err.Error(), "switched off") {
		t.Fatalf("a desk call with the computer off: %v", p.Err)
	}
	if view := stripANSI(m.View()); !strings.Contains(view, "computer off") {
		t.Fatalf("no computer control:\n%s", view)
	}

	m.setComputer(true)
	if !hasTool(m.requestTools(), agent.ToolDeskOpen) || !hasTool(m.requestTools(), agent.ToolRun) {
		t.Fatal("the computer on should add the desk tools to the folder's")
	}
	if !strings.Contains(m.wire()[0].Content, "desk_new first") {
		t.Fatal("the system prompt does not explain the desk")
	}
	if view := stripANSI(m.View()); !strings.Contains(view, "computer on") {
		t.Fatalf("control not on:\n%s", view)
	}
}

func TestDeskActionsAskThenAlwaysCoversThemAll(t *testing.T) {
	m, _ := agentModel(t)
	desk := &testDesk{}
	m.WithComputer(desk)
	m.setComputer(true)

	m.input.SetValue("browse the website please")
	m.send()
	drain(t, m)
	if !m.asking() || m.pending[0].Name() != agent.ToolDeskOpen {
		t.Fatalf("the desk action did not wait for a yes: pending %d", len(m.pending))
	}
	view := stripANSI(m.View())
	if !strings.Contains(view, "desk: open example.com") || !strings.Contains(view, "always allow desk actions") {
		t.Fatalf("question not on screen:\n%s", view)
	}
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	m.Update(await[toolDoneMsg](t, cmd))
	drain(t, m)
	if got := desk.called(); len(got) != 1 || got[0] != "browser_open" {
		t.Fatalf("desk calls %v", got)
	}
	m.viewport.GotoBottom()
	view = stripANSI(m.View())
	if !strings.Contains(view, "● desk: open example.com") || !strings.Contains(view, "Example Domain") {
		t.Fatalf("transcript:\n%s", view)
	}
	// Every desk action is covered now, not just opening pages.
	if m.needsYes(agent.PlanDesk(deskCallMsg(agent.ToolDeskShell, `{"command":"ls"}`), desk)) {
		t.Error("always for desk actions did not cover desk_shell")
	}
	if !m.needsYes(m.work.Plan(deskCallMsg(agent.ToolRun, `{"command":"ls"}`))) {
		t.Error("always for desk actions let commands on this machine through")
	}
}

func TestNoHostSaysHowToAddOneAndAddingSwitchesItOn(t *testing.T) {
	m, _ := agentModel(t)
	desk := &testDesk{noHost: true}
	m.WithComputer(desk)
	m.Update(tea.WindowSizeMsg{Width: 180, Height: 40})
	if view := stripANSI(m.View()); !strings.Contains(view, "no computer") {
		t.Fatalf("control:\n%s", view)
	}
	m.openControlMenu(ctlComputer)
	if m.menu != nil || !strings.Contains(m.status, "/computer add") {
		t.Fatalf("menu %v, status %q", m.menu, m.status)
	}
	// Chosen on an earlier day, with the host since removed: no tools go.
	m.computerChoice = true
	if hasTool(m.requestTools(), agent.ToolDeskNew) {
		t.Error("desk tools with no host")
	}
	m.computerChoice = false
	if p := m.planCall(deskCallMsg(agent.ToolDeskNew, `{}`)); p.Err == nil || !strings.Contains(p.Err.Error(), "/computer add") {
		t.Errorf("a desk call with no host: %v", p.Err)
	}

	m.runSlash("/computer add nonsense")
	if !m.statusErr || desk.Ready() {
		t.Fatalf("a bad code: status %q", m.status)
	}
	m.runSlash("/computer add hollow1-abc")
	if !strings.Contains(m.status, "added tenet") || !m.computerOn() || !hasTool(m.requestTools(), agent.ToolDeskNew) {
		t.Fatalf("after adding: status %q, on %v", m.status, m.computerOn())
	}
	m.runSlash("/computer off")
	if m.computerOn() {
		t.Error("/computer off left it on")
	}
	m.runSlash("/computer")
	if !m.computerOn() {
		t.Error("/computer did not toggle it on")
	}
}

func deskCallMsg(name, args string) client.ToolCall {
	c := client.ToolCall{ID: "c", Type: "function"}
	c.Function.Name = name
	c.Function.Arguments = args
	return c
}
