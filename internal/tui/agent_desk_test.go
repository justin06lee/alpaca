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
	"github.com/justin06lee/alpaca/internal/computer"
)

// testDesk stands in for the computer: the hosts it has, the one chosen,
// and the machines a look at the network finds.
type testDesk struct {
	mu      sync.Mutex
	calls   []string
	hosts   []string
	chosen  string
	devices []computer.Device
}

// oneHost is a computer that already has tenet.
func oneHost() *testDesk { return &testDesk{hosts: []string{"tenet"}} }

func (d *testDesk) Call(_ context.Context, tool string, _ map[string]any) (agent.DeskAnswer, error) {
	d.mu.Lock()
	d.calls = append(d.calls, tool)
	d.mu.Unlock()
	return agent.DeskAnswer{Text: "Example Domain\nhttps://example.com/\n\nThis domain is for use in documentation examples."}, nil
}

func (d *testDesk) OnOwnDesktop() bool { return false }
func (d *testDesk) Ready() bool        { return len(d.hosts) > 0 }
func (d *testDesk) Hosts() []string    { return d.hosts }
func (d *testDesk) Chosen() string     { return d.chosen }

func (d *testDesk) AddHost(code string) (string, error) {
	if !strings.HasPrefix(code, "hollow1-") {
		return "", errors.New("not a connect code")
	}
	d.hosts = append(d.hosts, "tenet")
	return "tenet", nil
}

func (d *testDesk) Choose(name string) error {
	for _, h := range d.hosts {
		if h == name {
			d.chosen = name
			return nil
		}
	}
	return errors.New("no host called " + name)
}

func (d *testDesk) Devices(context.Context) []computer.Device {
	out := append([]computer.Device(nil), d.devices...)
	for i := range out {
		for _, h := range d.hosts {
			if out[i].Name == h {
				out[i].Host = h
			}
		}
	}
	return out
}

func (d *testDesk) SetUp(_ context.Context, dev computer.Device, progress func(computer.Step)) (string, error) {
	progress(computer.Step{Text: "building the desk image on " + dev.Name, Frac: 0.5})
	d.hosts = append(d.hosts, dev.Name)
	return dev.Name, nil
}

func (d *testDesk) Connect(_ context.Context, dev computer.Device) (string, error) {
	if dev.Name == "locked" {
		return "", errors.New("could not fetch locked's connect code over ssh (Permission denied)")
	}
	d.hosts = append(d.hosts, dev.Name)
	return dev.Name, nil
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
	desk := oneHost()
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
	// /computer with nothing opens the list.
	m.runSlash("/computer")
	if m.mode != pickerComputer {
		t.Error("/computer did not open the list")
	}
	m.mode = pickerNone
}

func TestDeskActionsAskThenAlwaysCoversThemAll(t *testing.T) {
	m, _ := agentModel(t)
	desk := oneHost()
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

func TestAddingAHostByCodePutsTheComputerThere(t *testing.T) {
	m, _ := agentModel(t)
	desk := &testDesk{}
	m.WithComputer(desk)
	m.Update(tea.WindowSizeMsg{Width: 180, Height: 40})
	if view := stripANSI(m.View()); !strings.Contains(view, "computer off") {
		t.Fatalf("control:\n%s", view)
	}
	// Chosen on an earlier day, with the host since removed: no tools go.
	m.computerChoice = true
	if hasTool(m.requestTools(), agent.ToolDeskNew) {
		t.Error("desk tools with no host")
	}
	m.computerChoice = false
	if p := m.planCall(deskCallMsg(agent.ToolDeskNew, `{}`)); p.Err == nil || !strings.Contains(p.Err.Error(), "/computer") {
		t.Errorf("a desk call with no host: %v", p.Err)
	}

	m.runSlash("/computer add nonsense")
	if !m.statusErr || desk.Ready() {
		t.Fatalf("a bad code: status %q", m.status)
	}
	m.runSlash("/computer add hollow1-abc")
	if !strings.Contains(m.status, "on tenet") || !m.computerOn() || desk.chosen != "tenet" || !hasTool(m.requestTools(), agent.ToolDeskNew) {
		t.Fatalf("after adding: status %q, on %v, chosen %q", m.status, m.computerOn(), desk.chosen)
	}
	if view := stripANSI(m.View()); !strings.Contains(view, "computer tenet") {
		t.Fatalf("the control does not name the host:\n%s", view)
	}
	m.runSlash("/computer off")
	if m.computerOn() {
		t.Error("/computer off left it on")
	}
	m.runSlash("/computer on")
	if !m.computerOn() {
		t.Error("/computer on did not switch it on")
	}
}

// pickerRow finds a row of the open list by its title.
func pickerRow(t *testing.T, m *Model, title string) (int, pickerItem) {
	t.Helper()
	for i, idx := range m.pick.visible {
		if strings.HasPrefix(m.pick.items[idx].title, title) {
			return i, m.pick.items[idx]
		}
	}
	t.Fatalf("no row %q in %+v", title, m.pick.items)
	return 0, pickerItem{}
}

func TestTheComputerListShowsTheTailnetAndPickingAddsAHost(t *testing.T) {
	m, _ := agentModel(t)
	desk := &testDesk{devices: []computer.Device{
		{Name: "tenet", OS: "linux", Online: true, Hollow: "v0.3.0", URL: "http://100.1.1.1:7070"},
		{Name: "mini", OS: "macOS", Online: true, Self: true},
		{Name: "midna", OS: "linux", Online: true},
		{Name: "locked", OS: "linux", Online: true, Hollow: "v0.3.0", URL: "http://100.1.1.2:7070"},
		{Name: "laptop", OS: "macOS"},
	}}
	m.WithComputer(desk)
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})

	// Opening it shows off at once and asks the network behind it.
	cmd := m.openControlMenu(ctlComputer)
	if m.mode != pickerComputer || cmd == nil {
		t.Fatalf("mode %v", m.mode)
	}
	if _, off := pickerRow(t, m, "off"); off.desc != "current" {
		t.Errorf("off row %+v", off)
	}
	pickerRow(t, m, "looking for machines")
	m.Update(await[devicesMsg](t, cmd))
	view := stripANSI(m.View())
	for _, want := range []string{"The model's computer", "tenet  runs hollow", "mini (this machine)  no hollow yet", "midna  no hollow yet", "laptop  offline"} {
		if !strings.Contains(view, want) {
			t.Errorf("list lacks %q:\n%s", want, view)
		}
	}

	// A machine with no hollow is set up on the second pick: the first
	// says what that means and leaves the list open.
	i, _ := pickerRow(t, m, "midna")
	m.pick.cursor = i
	if cmd := m.choosePicked(); m.mode != pickerComputer || m.installing != "" || !strings.Contains(m.status, "installs hollow there as a service") {
		t.Fatalf("first pick: mode %v, installing %q, status %q, cmd %v", m.mode, m.installing, m.status, cmd != nil)
	}
	if _, row := pickerRow(t, m, "midna"); row.desc != "enter again to set it up" {
		t.Errorf("row %+v", row)
	}
	cmd = m.choosePicked()
	if m.mode != pickerNone || m.installing != "the computer on midna" {
		t.Fatalf("second pick: mode %v, installing %q", m.mode, m.installing)
	}
	// Progress comes first, on the install bar, then the host.
	step := await[installProgressMsg](t, cmd)
	_, cmd = m.Update(step)
	if !strings.Contains(m.status, "building the desk image on midna") || m.installFrac != 0.5 {
		t.Errorf("progress: status %q, frac %v", m.status, m.installFrac)
	}
	m.Update(await[hostConnectedMsg](t, cmd))
	if m.installing != "" || !m.computerOn() || desk.chosen != "midna" {
		t.Fatalf("after setup: installing %q, on %v, chosen %q", m.installing, m.computerOn(), desk.chosen)
	}
	m.setComputer(false)
	// A machine that is offline cannot be set up.
	m.Update(await[devicesMsg](t, m.openControlMenu(ctlComputer)))
	i, _ = pickerRow(t, m, "laptop")
	m.pick.cursor = i
	m.choosePicked()
	if !m.statusErr || !strings.Contains(m.status, "offline") {
		t.Fatalf("laptop: status %q", m.status)
	}

	// One whose code cannot be fetched says why.
	m.Update(await[devicesMsg](t, m.openControlMenu(ctlComputer)))
	i, _ = pickerRow(t, m, "locked")
	m.pick.cursor = i
	m.Update(await[hostConnectedMsg](t, m.choosePicked()))
	if m.computerOn() || !strings.Contains(m.status, "Permission denied") {
		t.Fatalf("locked: on %v, status %q", m.computerOn(), m.status)
	}

	// A click on tenet's row fetches its code, adds it and switches on.
	m.Update(await[devicesMsg](t, m.openControlMenu(ctlComputer)))
	m.View()
	i, _ = pickerRow(t, m, "tenet")
	cmd = m.clickPicker(m.pickHit.left+2, m.pickHit.top+i)
	if cmd == nil || m.mode != pickerNone {
		t.Fatalf("the click did not choose the row: mode %v, hit %+v", m.mode, m.pickHit)
	}
	m.Update(await[hostConnectedMsg](t, cmd))
	if !m.computerOn() || desk.chosen != "tenet" || !hasTool(m.requestTools(), agent.ToolDeskNew) {
		t.Fatalf("after picking tenet: on %v, chosen %q, status %q", m.computerOn(), desk.chosen, m.status)
	}
	if view := stripANSI(m.View()); !strings.Contains(view, "computer tenet") {
		t.Fatalf("control:\n%s", view)
	}

	// Open again: tenet is current, and off switches it off.
	cmd = m.openControlMenu(ctlComputer)
	if cur, ok := m.pick.selected(); !ok || cur.id != "host:tenet" {
		t.Errorf("the list did not open on the host in use: %+v", cur)
	}
	m.Update(await[devicesMsg](t, cmd))
	if _, row := pickerRow(t, m, "tenet"); row.desc != "current" {
		t.Errorf("tenet row %+v", row)
	}
	// A click outside the rows chooses nothing.
	if m.clickPicker(0, 0) != nil || m.mode != pickerComputer {
		t.Error("a click outside the list did something")
	}
	i, _ = pickerRow(t, m, "off")
	m.clickPicker(m.pickHit.left+2, m.pickHit.top+i)
	if m.computerOn() {
		t.Error("off left it on")
	}
}

func deskCallMsg(name, args string) client.ToolCall {
	c := client.ToolCall{ID: "c", Type: "function"}
	c.Function.Name = name
	c.Function.Arguments = args
	return c
}
