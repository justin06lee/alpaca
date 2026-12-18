package tui

import (
	"context"
	"strings"
	"sync"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/justin06lee/alpaca/internal/agent"
	"github.com/justin06lee/alpaca/internal/client"
)

// testDesk stands in for bangboo.
type testDesk struct {
	mu    sync.Mutex
	calls []string
}

func (d *testDesk) Call(_ context.Context, tool string, _ map[string]any) (agent.DeskAnswer, error) {
	d.mu.Lock()
	d.calls = append(d.calls, tool)
	d.mu.Unlock()
	return agent.DeskAnswer{Text: "Example Domain\nhttps://example.com/\n\nThis domain is for use in documentation examples."}, nil
}

func (d *testDesk) OnOwnDesktop() bool { return false }
func (d *testDesk) Where() string      { return "/fake/bangboo" }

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
	m.WithComputer(desk, "")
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
	m.WithComputer(desk, "")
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

func TestNoComputerSaysHowToGetOne(t *testing.T) {
	m, _ := agentModel(t)
	m.WithComputer(nil, "")
	m.Update(tea.WindowSizeMsg{Width: 180, Height: 40})
	if view := stripANSI(m.View()); !strings.Contains(view, "no computer") {
		t.Fatalf("control:\n%s", view)
	}
	m.openControlMenu(ctlComputer)
	if m.menu != nil || !strings.Contains(m.status, "phaethon install") {
		t.Fatalf("menu %v, status %q", m.menu, m.status)
	}
	if hasTool(m.requestTools(), agent.ToolDeskNew) {
		t.Error("desk tools with no computer")
	}
}

func deskCallMsg(name, args string) client.ToolCall {
	c := client.ToolCall{ID: "c", Type: "function"}
	c.Function.Name = name
	c.Function.Arguments = args
	return c
}
