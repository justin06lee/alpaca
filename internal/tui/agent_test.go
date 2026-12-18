package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/justin06lee/alpaca/internal/agent"
	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/config"
	"github.com/justin06lee/alpaca/internal/session"
)

// agentModel is the interface against the demo server, working in a
// fresh folder.
func agentModel(t *testing.T) (*Model, string) {
	t.Helper()
	t.Setenv("ALPACA_HOME", t.TempDir())
	c, stop, err := client.NewDemo()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	store, err := session.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	m := New(Connected(c), store, &config.Profiles{Entries: map[string]*config.Profile{}}, "demo",
		session.New("llama3.2:latest", "demo"))
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644)
	if err := m.WithWorkspace(dir); err != nil {
		t.Fatal(err)
	}
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	finishSplash(t, m, c)
	return m, dir
}

// drain reads the reply streaming in to its end and returns what ending it
// set off.
func drain(t *testing.T, m *Model) tea.Cmd {
	t.Helper()
	for i := 0; i < 2000 && m.streaming; i++ {
		ev, ok := <-m.events
		if !ok {
			return m.finishStream()
		}
		m.handleStreamEvent(ev)
	}
	if m.streaming {
		return m.finishStream()
	}
	return nil
}

// await runs a command, batches included, and returns the first message of
// type T any of it produces within a few seconds. Timers that would fire
// later are left running and ignored.
func await[T tea.Msg](t *testing.T, cmd tea.Cmd) T {
	t.Helper()
	found := make(chan T, 1)
	var run func(tea.Cmd)
	run = func(c tea.Cmd) {
		if c == nil {
			return
		}
		go func() {
			switch msg := c().(type) {
			case tea.BatchMsg:
				for _, sub := range msg {
					run(sub)
				}
			case T:
				select {
				case found <- msg:
				default:
				}
			}
		}()
	}
	run(cmd)
	select {
	case msg := <-found:
		return msg
	case <-time.After(5 * time.Second):
		var zero T
		t.Fatalf("no %T arrived", zero)
		return zero
	}
}

func roles(m *Model) string {
	var out []string
	for _, msg := range m.sess.Messages {
		out = append(out, msg.Role)
	}
	return strings.Join(out, " ")
}

func TestTheModelWorksInTheFolderWithTheUsersYes(t *testing.T) {
	m, dir := agentModel(t)

	// The request carries the tools and a system prompt naming the folder.
	if wire := m.wire(); len(wire) == 0 || !strings.Contains(wire[0].Content, dir) {
		t.Fatalf("no agent system prompt naming %s: %+v", dir, wire)
	}

	m.input.SetValue("create a file please")
	m.send()
	drain(t, m)
	if !m.asking() || m.pending[0].Name() != "write_file" {
		t.Fatalf("the write did not wait for a yes: pending %d, running %v", len(m.pending), m.toolRunning)
	}
	view := stripANSI(m.View())
	if !strings.Contains(view, "create hello-from-alpaca.txt") || !strings.Contains(view, "allow?") ||
		!strings.Contains(view, "Hello from alpaca.") {
		t.Fatalf("the question is not on screen:\n%s", view)
	}
	// Typing goes to the question, not the composer.
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if m.input.Value() != "" || !m.asking() {
		t.Fatal("a stray key went to the composer or answered the question")
	}

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
	done := await[toolDoneMsg](t, cmd)
	m.Update(done)
	if !m.streaming {
		t.Fatal("the model was not handed the result")
	}
	drain(t, m)
	if data, err := os.ReadFile(filepath.Join(dir, "hello-from-alpaca.txt")); err != nil || string(data) != "Hello from alpaca.\n" {
		t.Fatalf("file not written: %q %v", data, err)
	}
	if got := roles(m); got != "user assistant tool assistant" {
		t.Fatalf("conversation = %s", got)
	}
	if m.sess.Messages[2].ToolCallID != m.sess.Messages[1].ToolCalls[0].ID {
		t.Error("the tool turn does not answer its call")
	}
	m.viewport.GotoBottom()
	view = stripANSI(m.View())
	for _, want := range []string{"● create hello-from-alpaca.txt", "created, 1 line", "Done: I created"} {
		if !strings.Contains(view, want) {
			t.Errorf("transcript lacks %q:\n%s", want, view)
		}
	}
	if strings.Count(view, "▌ llama3.2") != 1 {
		t.Errorf("one turn should carry one model label:\n%s", view)
	}
}

func TestReadingNeedsNoYesAndDecliningEndsTheTurn(t *testing.T) {
	m, dir := agentModel(t)

	m.input.SetValue("look at the project")
	m.send()
	cmd := drain(t, m)
	if !m.toolRunning {
		t.Fatal("a listing inside the folder waited for a yes")
	}
	m.Update(await[toolDoneMsg](t, cmd))
	drain(t, m)
	if !strings.Contains(m.sess.Messages[2].Content, "main.go") {
		t.Errorf("listing = %q", m.sess.Messages[2].Content)
	}

	m.input.SetValue("now create something")
	m.send()
	drain(t, m)
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
	if m.busy() || !strings.HasPrefix(m.sess.Messages[len(m.sess.Messages)-1].Content, "The user declined") {
		t.Fatalf("decline: busy %v, last %+v", m.busy(), m.sess.Messages[len(m.sess.Messages)-1])
	}
	if _, err := os.Stat(filepath.Join(dir, "hello-from-alpaca.txt")); err == nil {
		t.Error("a declined write happened anyway")
	}

	// "always" stops asking for that kind of call in this chat.
	m.input.SetValue("create it after all")
	m.send()
	drain(t, m)
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	m.Update(await[toolDoneMsg](t, cmd))
	drain(t, m)
	m.input.SetValue("and create it again")
	m.send()
	if cmd = drain(t, m); !m.toolRunning {
		t.Fatal("asked again after always")
	}
	m.Update(await[toolDoneMsg](t, cmd))
	drain(t, m)
}

func TestPuttingAChatAwayAnswersItsWaitingCalls(t *testing.T) {
	m, _ := agentModel(t)
	m.input.SetValue("create a file")
	m.send()
	drain(t, m)
	if !m.asking() {
		t.Fatal("not asking")
	}
	old := m.sess
	m.newSession()
	if m.busy() {
		t.Fatal("still busy after a new chat")
	}
	last := old.Messages[len(old.Messages)-1]
	if last.Role != client.RoleTool || !strings.Contains(last.Content, "stopped") {
		t.Errorf("the archived chat ends with %+v", last)
	}
}

func TestPermissionModes(t *testing.T) {
	m, dir := agentModel(t)

	// The row shows the mode, and opening it lays out all four.
	if view := stripANSI(m.View()); !strings.Contains(view, "permissions ask") {
		t.Fatalf("no permissions control:\n%s", view)
	}
	m.openControlMenu(ctlPerm)
	if view := stripANSI(m.View()); !strings.Contains(view, "ask all  ask  auto edits  yolo") {
		t.Fatalf("choices not laid out:\n%s", view)
	}
	m.chooseMenu(3)
	if m.permMode != agent.Yolo {
		t.Fatalf("mode %s after choosing yolo", m.permMode)
	}

	// Yolo: the write runs without a question.
	m.input.SetValue("create a file")
	m.send()
	cmd := drain(t, m)
	if !m.toolRunning {
		t.Fatal("yolo still asked")
	}
	m.Update(await[toolDoneMsg](t, cmd))
	drain(t, m)
	if _, err := os.Stat(filepath.Join(dir, "hello-from-alpaca.txt")); err != nil {
		t.Fatal("the write did not happen")
	}

	// Ask all: even a listing waits. shift+tab moves to ask, which runs a
	// listing inside the folder without a question, so it goes ahead.
	m.setPermMode(agent.AskAll)
	m.input.SetValue("look at the project")
	m.send()
	drain(t, m)
	if !m.asking() {
		t.Fatal("ask all did not ask for a listing")
	}
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	if m.permMode != agent.Ask || !m.toolRunning {
		t.Fatal("switching to a mode that would not ask left the call waiting")
	}
	m.Update(await[toolDoneMsg](t, cmd))
	drain(t, m)
}

// ctrl+x lets one message — and only that one — carry the settings tools.
func TestSettingsToolsGoOnlyWithAnAllowedMessage(t *testing.T) {
	m, _ := agentModel(t)
	hasSettings := func() bool {
		for _, tool := range m.requestTools() {
			if agent.IsSettingsTool(tool.Function.Name) {
				return true
			}
		}
		return false
	}

	m.Update(tea.KeyMsg{Type: tea.KeyCtrlX})
	if !m.settingsArmed {
		t.Fatal("ctrl+x did not allow the next message")
	}
	if !strings.Contains(ansi.Strip(m.View()), "model may change") {
		t.Error("nothing on screen says the next message may change settings")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlX})
	if m.settingsArmed {
		t.Fatal("a second ctrl+x did not take it back")
	}

	m.Update(tea.KeyMsg{Type: tea.KeyCtrlX})
	m.input.SetValue("set temperature to 0.7")
	m.send()
	if m.settingsArmed || !m.settingsGrant || !hasSettings() {
		t.Fatalf("the allowed message: armed %v, grant %v, tools %v", m.settingsArmed, m.settingsGrant, hasSettings())
	}
	call := client.ToolCall{ID: "c1"}
	call.Function.Name = agent.ToolSetSettings
	call.Function.Arguments = `{"set":{"temperature":"0.7"}}`
	if p := m.planCall(call); p.Err != nil || !p.Ask {
		t.Errorf("an allowed change planned as %+v", p)
	}
	drain(t, m)

	m.input.SetValue("thanks")
	m.send()
	if m.settingsGrant || hasSettings() {
		t.Error("the next message kept the allowance")
	}
	if p := m.planCall(call); p.Err == nil {
		t.Error("a settings change was planned on a message that did not allow it")
	}
	drain(t, m)
}
