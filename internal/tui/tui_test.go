package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/config"
	"github.com/justin06lee/alpaca/internal/session"
	"github.com/muesli/termenv"
)

// newTestModel builds a Model backed by a temp store. The client is nil, so
// tests here must avoid the paths that reach the network — everything they do
// exercise is local state management.
func newTestModel(t *testing.T) *Model {
	t.Helper()
	t.Setenv("ALPACA_HOME", t.TempDir())

	store, err := session.NewStore()
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	profiles, err := config.LoadProfiles()
	if err != nil {
		t.Fatalf("LoadProfiles: %v", err)
	}
	profiles.Add(&config.Profile{ID: "id", Name: "test", APIKey: "k"})

	sess := session.New("llama3.2:latest", "test")
	return New(Connected(nil), store, profiles, "test", sess)
}

// ---------------------------------------------------------------------------
// Picker
// ---------------------------------------------------------------------------

func testItems() []pickerItem {
	return []pickerItem{
		{id: "llama3.2:latest", title: "llama3.2:latest", desc: "3.2B · Q4_K_M"},
		{id: "qwen2.5:7b", title: "qwen2.5:7b", desc: "7B · Q4_K_M"},
		{id: "mistral:latest", title: "mistral:latest", desc: "7B · Q5_K_M"},
	}
}

func TestPickerFiltersOnTitleAndDescription(t *testing.T) {
	p := newPicker(pickerModel, "Models", testItems())
	if len(p.visible) != 3 {
		t.Fatalf("unfiltered visible = %d, want 3", len(p.visible))
	}

	p.appendFilter("llama")
	if len(p.visible) != 1 {
		t.Fatalf("filter %q matched %d items, want 1", p.filter, len(p.visible))
	}
	got, _ := p.selected()
	if got.id != "llama3.2:latest" {
		t.Errorf("selected = %q, want llama3.2:latest", got.id)
	}

	// Descriptions are searchable too, which is how a user finds "the 7B ones".
	p2 := newPicker(pickerModel, "Models", testItems())
	p2.appendFilter("7B")
	if len(p2.visible) != 2 {
		t.Errorf("filter %q matched %d items, want the 2 with 7B in the description", p2.filter, len(p2.visible))
	}
}

func TestPickerFilterIsCaseInsensitive(t *testing.T) {
	p := newPicker(pickerModel, "Models", testItems())
	p.appendFilter("MISTRAL")
	if len(p.visible) != 1 {
		t.Errorf("case-insensitive filter matched %d, want 1", len(p.visible))
	}
}

func TestPickerBackspaceRestoresMatches(t *testing.T) {
	p := newPicker(pickerModel, "Models", testItems())
	p.appendFilter("llama")
	p.backspaceFilter()
	p.backspaceFilter()
	if p.filter != "lla" {
		t.Errorf("filter = %q, want %q", p.filter, "lla")
	}
	if len(p.visible) != 1 {
		t.Errorf("visible = %d for filter %q", len(p.visible), p.filter)
	}

	for range "lla" {
		p.backspaceFilter()
	}
	if len(p.visible) != 3 {
		t.Errorf("clearing the filter left %d visible, want all 3", len(p.visible))
	}
	// Backspacing an empty filter must not panic or underflow.
	p.backspaceFilter()
}

func TestPickerMoveWraps(t *testing.T) {
	p := newPicker(pickerModel, "Models", testItems())

	p.move(-1) // up from the first entry
	if p.cursor != 2 {
		t.Errorf("cursor = %d after moving up from the top, want it wrapped to 2", p.cursor)
	}
	p.move(1)
	if p.cursor != 0 {
		t.Errorf("cursor = %d after moving down from the bottom, want it wrapped to 0", p.cursor)
	}
}

func TestPickerHandlesNoMatches(t *testing.T) {
	p := newPicker(pickerModel, "Models", testItems())
	p.appendFilter("nothing-matches-this")

	if len(p.visible) != 0 {
		t.Fatalf("visible = %d, want 0", len(p.visible))
	}
	if _, ok := p.selected(); ok {
		t.Error("selected() returned an item when nothing matched")
	}
	p.move(1) // must not panic
	// The view must still render rather than crash on an empty list.
	if out := p.view(60, 10); !strings.Contains(out, "nothing matches") {
		t.Errorf("view did not explain the empty result:\n%s", out)
	}
}

func TestPickerViewMarksSelection(t *testing.T) {
	p := newPicker(pickerModel, "Models", testItems())
	out := p.view(80, 12)
	if !strings.Contains(out, "Models") {
		t.Errorf("view is missing the title:\n%s", out)
	}
	if !strings.Contains(out, "llama3.2:latest") {
		t.Errorf("view is missing the items:\n%s", out)
	}
}

// ---------------------------------------------------------------------------
// Slash commands
// ---------------------------------------------------------------------------

func TestSetModelByNameMatchesPartials(t *testing.T) {
	m := newTestModel(t)
	m.models = []client.Model{
		{ID: "llama3.2:latest"},
		{ID: "qwen2.5:7b"},
		{ID: "mistral:latest"},
	}

	cases := map[string]string{
		"llama3.2:latest": "llama3.2:latest", // exact
		"qwen":            "qwen2.5:7b",      // prefix
		"2.5":             "qwen2.5:7b",      // substring
		"MISTRAL":         "mistral:latest",  // case-insensitive
	}
	for input, want := range cases {
		t.Run(input, func(t *testing.T) {
			m.setModelByName(input)
			if m.sess.Model != want {
				t.Errorf("/model %s selected %q, want %q", input, m.sess.Model, want)
			}
		})
	}
}

func TestSetModelByNameRejectsUnknown(t *testing.T) {
	m := newTestModel(t)
	m.models = []client.Model{{ID: "llama3.2:latest"}}
	before := m.sess.Model

	m.setModelByName("does-not-exist")

	if m.sess.Model != before {
		t.Errorf("model changed to %q on a failed match", m.sess.Model)
	}
	if !m.statusErr || !strings.Contains(m.status, "no model matching") {
		t.Errorf("status = %q (err=%v), want an explanation", m.status, m.statusErr)
	}
}

func TestUnknownSlashCommandReportsError(t *testing.T) {
	m := newTestModel(t)
	m.runSlash("/nonsense")
	if !m.statusErr || !strings.Contains(m.status, "unknown command") {
		t.Errorf("status = %q (err=%v), want an unknown-command error", m.status, m.statusErr)
	}
}

func TestSlashHelpOpensHelp(t *testing.T) {
	m := newTestModel(t)
	m.runSlash("/help")
	if !m.showHelp {
		t.Error("/help did not open the help screen")
	}
}

func TestSlashSystemSetsAndClears(t *testing.T) {
	m := newTestModel(t)

	m.runSlash("/system You are a pirate.")
	if m.sess.System != "You are a pirate." {
		t.Errorf("System = %q, want the prompt text", m.sess.System)
	}

	m.runSlash("/system")
	if m.sess.System != "" {
		t.Errorf("System = %q after a bare /system, want it cleared", m.sess.System)
	}
	if !strings.Contains(m.status, "cleared") {
		t.Errorf("status = %q, want it to confirm clearing", m.status)
	}
}

// Counts shown to the user as characters are characters, not UTF-8 bytes.
func TestStatusCountsCharactersNotBytes(t *testing.T) {
	m := newTestModel(t)

	m.runSlash("/system Réponds en français.") // 20 characters, 22 bytes
	if !strings.Contains(m.status, "(20 chars)") {
		t.Errorf("status = %q, want the prompt's 20 characters", m.status)
	}

	m.sess.Append(client.Message{Role: client.RoleAssistant, Content: "日本語です"}) // 5 characters, 15 bytes
	m.copyLastReply()
	if m.status != "copied 5 characters" {
		t.Errorf("status = %q, want %q", m.status, "copied 5 characters")
	}
	if got := testClip.last(); got != "日本語です" {
		t.Errorf("clipboard holds %q, want the reply", got)
	}
}

// The profile documents its System field as the user's last choice for the
// server, and every new session is seeded from it — but /system never wrote
// it, so the prompt was gone at the next launch.
func TestSlashSystemIsRememberedOnTheProfile(t *testing.T) {
	t.Setenv("ALPACA_HOME", t.TempDir())

	// A profile that is really on disk, the way a linked server's is.
	profiles, err := config.UpdateProfiles(func(p *config.Profiles) error {
		p.Add(&config.Profile{ID: "id", Name: "test", APIKey: "k"})
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateProfiles: %v", err)
	}
	store, err := session.NewStore()
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	m := New(Connected(nil), store, profiles, "test", session.New("llama3.2:latest", "test"))

	saved := func() string {
		t.Helper()
		onDisk, err := config.LoadProfiles()
		if err != nil {
			t.Fatalf("LoadProfiles: %v", err)
		}
		entry, ok := onDisk.Entries["test"]
		if !ok {
			t.Fatal("the profile vanished from disk")
		}
		return entry.System
	}

	m.runSlash("/system You are a pirate.")
	if got := saved(); got != "You are a pirate." {
		t.Errorf("profile on disk has system prompt %q, want the one just set", got)
	}
	if got := m.profiles.Entries["test"].System; got != "You are a pirate." {
		t.Errorf("profile in memory has system prompt %q, want the one just set", got)
	}

	m.runSlash("/system")
	if got := saved(); got != "" {
		t.Errorf("profile on disk still has system prompt %q after clearing", got)
	}

	// With no profile entry — the offline demo — there is nowhere to keep it,
	// and that must not create one.
	m.profileName = "demo"
	m.runSlash("/system Be brief.")
	if m.sess.System != "Be brief." {
		t.Errorf("System = %q, want it set for the session regardless", m.sess.System)
	}
	onDisk, err := config.LoadProfiles()
	if err != nil {
		t.Fatalf("LoadProfiles: %v", err)
	}
	if _, ok := onDisk.Entries["demo"]; ok || len(onDisk.Entries) != 1 {
		t.Errorf("a profile was invented for a server that has none: %v", onDisk.Entries)
	}
}

func TestSlashClearKeepsModelAndSystem(t *testing.T) {
	m := newTestModel(t)
	m.sess.System = "be brief"
	m.sess.Append(client.Message{Role: client.RoleUser, Content: "hi"})
	m.sess.Append(client.Message{Role: client.RoleAssistant, Content: "hello"})
	m.cacheLast()

	m.runSlash("/clear")

	if len(m.sess.Messages) != 0 {
		t.Errorf("messages = %d, want 0", len(m.sess.Messages))
	}
	if len(m.rendered) != 0 {
		t.Errorf("render cache = %d entries, want it emptied alongside the messages", len(m.rendered))
	}
	if m.sess.System != "be brief" {
		t.Errorf("System = %q, want it preserved across /clear", m.sess.System)
	}
	if m.sess.Model != "llama3.2:latest" {
		t.Errorf("Model = %q, want it preserved across /clear", m.sess.Model)
	}
}

// /clear deletes the chat's messages — on disk as well. The store skips empty
// sessions, so saving the emptied chat left the old file untouched, and the
// cleared conversation came back in the saved-chat list and on --resume.
func TestSlashClearRemovesTheSavedChat(t *testing.T) {
	m := newTestModel(t)
	id := m.sess.ID
	m.sess.Append(client.Message{Role: client.RoleUser, Content: "something regrettable"})
	m.sess.Append(client.Message{Role: client.RoleAssistant, Content: "noted"})
	if cmd := m.persist(); cmd != nil {
		t.Fatalf("could not save the chat to begin with: %s", m.status)
	}
	if saved, _ := m.store.List(); len(saved) != 1 {
		t.Fatalf("store holds %d chats before the clear, want 1", len(saved))
	}

	m.runSlash("/clear")

	if m.statusErr || m.status != "chat cleared" {
		t.Errorf("status = %q (err=%v), want %q", m.status, m.statusErr, "chat cleared")
	}
	if _, err := m.store.Load(id); err == nil {
		t.Error("the cleared chat is still on disk")
	}
	if saved, err := m.store.List(); err != nil || len(saved) != 0 {
		t.Errorf("saved chats after the clear = %d (err %v), want none", len(saved), err)
	}

	// Clearing a chat that was never saved is not an error either.
	m.runSlash("/clear")
	if m.statusErr {
		t.Errorf("clearing an unsaved chat reported %q", m.status)
	}

	// The chat itself lives on: the next message saves it under the same ID,
	// with nothing of the old conversation in it.
	if m.sess.ID != id {
		t.Fatalf("clear replaced the session: %q, want %q", m.sess.ID, id)
	}
	m.sess.Append(client.Message{Role: client.RoleUser, Content: "a fresh start"})
	if cmd := m.persist(); cmd != nil {
		t.Fatalf("could not save after the clear: %s", m.status)
	}
	saved, err := m.store.Load(id)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(saved.Messages) != 1 || saved.Messages[0].Content != "a fresh start" {
		t.Errorf("saved chat holds %+v, want only the new message", saved.Messages)
	}
	if len(saved.Tree) != 1 {
		t.Errorf("saved chat has %d tree nodes, want only the new message's", len(saved.Tree))
	}
}

// A message beginning with "/" is a command, not chat input.
func TestSendRoutesSlashToCommand(t *testing.T) {
	m := newTestModel(t)
	m.input.SetValue("/help")

	m.send()

	if !m.showHelp {
		t.Error("a leading slash was not treated as a command")
	}
	if len(m.sess.Messages) != 0 {
		t.Errorf("the command was also appended as a chat message: %+v", m.sess.Messages)
	}
	if m.input.Value() != "" {
		t.Errorf("composer = %q, want it cleared", m.input.Value())
	}
}

func TestSendRefusesWithNoModelSelected(t *testing.T) {
	m := newTestModel(t)
	m.sess.Model = ""
	m.input.SetValue("hello")

	m.send()

	if len(m.sess.Messages) != 0 {
		t.Error("message was queued with no model selected")
	}
	if !m.statusErr || !strings.Contains(m.status, "no model") {
		t.Errorf("status = %q, want an explanation", m.status)
	}
}

func TestSendIgnoresBlankInput(t *testing.T) {
	m := newTestModel(t)
	m.input.SetValue("   \n  ")
	m.send()
	if len(m.sess.Messages) != 0 {
		t.Error("whitespace-only input was sent")
	}
}

// ---------------------------------------------------------------------------
// Streaming
// ---------------------------------------------------------------------------

// primeStream puts the model into the state startStream would leave it in,
// without needing a live client.
func primeStream(m *Model) chan streamEvent {
	events := make(chan streamEvent, 8)
	m.events = events
	m.streaming = true
	m.streamBuf = ""
	m.streamErr = nil
	return events
}

func TestStreamAccumulatesAndCommits(t *testing.T) {
	m := newTestModel(t)
	m.sess.Append(client.Message{Role: client.RoleUser, Content: "hi"})
	primeStream(m)

	m.handleStreamEvent(streamEvent{content: "Hel"})
	m.handleStreamEvent(streamEvent{content: "lo"})
	m.handleStreamEvent(streamEvent{usage: &client.Usage{PromptTokens: 3, CompletionTokens: 2, TotalTokens: 5}})

	if m.streamBuf != "Hello" {
		t.Errorf("streamBuf = %q, want %q", m.streamBuf, "Hello")
	}
	if !m.dirty {
		t.Error("content arrived but the pane was not marked for repaint")
	}

	m.finishStream()

	if m.streaming {
		t.Error("still streaming after finishStream")
	}
	if len(m.sess.Messages) != 2 {
		t.Fatalf("messages = %d, want the reply committed", len(m.sess.Messages))
	}
	last := m.sess.Messages[1]
	if last.Role != client.RoleAssistant || last.Content != "Hello" {
		t.Errorf("committed = %+v, want the assistant reply", last)
	}
	if m.lastUsage == nil || m.lastUsage.TotalTokens != 5 {
		t.Errorf("lastUsage = %+v, want the token counts retained", m.lastUsage)
	}
}

// Half an answer is still worth keeping when the user stops generation.
func TestCancelledStreamKeepsPartialOutput(t *testing.T) {
	m := newTestModel(t)
	m.sess.Append(client.Message{Role: client.RoleUser, Content: "hi"})
	primeStream(m)

	m.handleStreamEvent(streamEvent{content: "half an ans"})
	m.handleStreamEvent(streamEvent{err: context.Canceled})
	m.finishStream()

	if len(m.sess.Messages) != 2 {
		t.Fatalf("messages = %d, want the partial reply kept", len(m.sess.Messages))
	}
	if m.sess.Messages[1].Content != "half an ans" {
		t.Errorf("kept %q, want the partial text", m.sess.Messages[1].Content)
	}
	// A deliberate stop is not an error.
	if m.statusErr {
		t.Error("cancelling was reported as an error")
	}
	if m.status != "stopped" {
		t.Errorf("status = %q, want %q", m.status, "stopped")
	}
}

func TestFailedStreamReportsError(t *testing.T) {
	m := newTestModel(t)
	m.sess.Append(client.Message{Role: client.RoleUser, Content: "hi"})
	primeStream(m)

	m.handleStreamEvent(streamEvent{err: errFake{"gpu ran out of memory"}})
	m.finishStream()

	if !m.statusErr || !strings.Contains(m.status, "gpu ran out of memory") {
		t.Errorf("status = %q (err=%v), want the failure surfaced", m.status, m.statusErr)
	}
}

func TestFinishStreamIsIdempotent(t *testing.T) {
	m := newTestModel(t)
	primeStream(m)
	m.handleStreamEvent(streamEvent{content: "x"})

	m.finishStream()
	before := len(m.sess.Messages)
	m.finishStream() // a second close must not double-commit

	if len(m.sess.Messages) != before {
		t.Errorf("messages = %d after a second finishStream, want %d", len(m.sess.Messages), before)
	}
}

func TestEmptyReplyIsNotCommitted(t *testing.T) {
	m := newTestModel(t)
	m.sess.Append(client.Message{Role: client.RoleUser, Content: "hi"})
	primeStream(m)

	m.finishStream()

	if len(m.sess.Messages) != 1 {
		t.Errorf("messages = %d, want no empty assistant message appended", len(m.sess.Messages))
	}
}

// ---------------------------------------------------------------------------
// Sessions
// ---------------------------------------------------------------------------

func TestNewSessionCarriesModelAndSystem(t *testing.T) {
	m := newTestModel(t)
	m.sess.System = "be brief"
	m.sess.Append(client.Message{Role: client.RoleUser, Content: "old chat"})
	oldID := m.sess.ID

	m.newSession()

	if m.sess.ID == oldID {
		t.Error("newSession reused the old session")
	}
	if len(m.sess.Messages) != 0 {
		t.Errorf("new session already has %d messages", len(m.sess.Messages))
	}
	if m.sess.Model != "llama3.2:latest" || m.sess.System != "be brief" {
		t.Errorf("new session lost the model or system prompt: %+v", m.sess)
	}

	// The previous conversation must have been saved, not dropped.
	saved, err := m.store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(saved) != 1 || saved[0].ID != oldID {
		t.Errorf("previous session was not persisted: %+v", saved)
	}
}

// A session can open with a model the server has since lost. Nothing said so
// until the first message came back as a 404.
func TestModelListFlagsAModelTheServerLacks(t *testing.T) {
	listed := modelsMsg{models: []client.Model{
		{ID: "llama3.2:latest"},
		{ID: "qwen2.5:7b"},
		{ID: "registry.example:5000/team/coder"},
	}}

	cases := []struct {
		model   string
		missing bool
	}{
		{"llama3.2:latest", false}, // exactly as listed
		{"qwen2.5:7b", false},
		{"llama3.2", false},        // Ollama reads no tag as :latest
		{"LLAMA3.2:latest", false}, // and names without regard to case
		{"registry.example:5000/team/coder:latest", false},
		{"mistral:latest", true}, // deleted since it was remembered
		{"qwen2.5", true},        // :latest is not the tag installed
		{"llama3.2:1b", true},
	}
	for _, c := range cases {
		t.Run(c.model, func(t *testing.T) {
			m := newTestModel(t)
			m.sess.Model = c.model

			m.Update(listed)

			if m.sess.Model != c.model {
				t.Errorf("model switched to %q on its own", m.sess.Model)
			}
			flagged := m.statusErr && strings.Contains(m.status, "not on this server")
			if flagged != c.missing {
				t.Errorf("status = %q (err=%v), want missing=%v", m.status, m.statusErr, c.missing)
			}
			if c.missing && (!strings.Contains(m.status, c.model) || !strings.Contains(m.status, "ctrl+p")) {
				t.Errorf("status = %q, want it to name the model and the way out", m.status)
			}
		})
	}
}

// A new session adopts the server's first model, which is no cause for a
// warning; an empty list keeps its own, more useful message.
func TestModelListStaysQuietWhenThereIsNothingToFlag(t *testing.T) {
	m := newTestModel(t)
	m.sess.Model = ""
	m.Update(modelsMsg{models: []client.Model{{ID: "qwen2.5:7b"}}})
	if m.sess.Model != "qwen2.5:7b" || m.status != "" {
		t.Errorf("model = %q, status = %q; want the first model adopted quietly", m.sess.Model, m.status)
	}

	m = newTestModel(t)
	m.Update(modelsMsg{})
	if !strings.Contains(m.status, "no models installed") {
		t.Errorf("status = %q, want the empty-server message", m.status)
	}
}

// breakStore makes every save fail from here on, by putting a plain file where
// the session directory should be. Unlike a read-only directory, that fails
// the same way for root and on every platform.
func breakStore(t *testing.T) {
	t.Helper()
	dir := filepath.Join(os.Getenv("ALPACA_HOME"), "sessions")
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A save that fails says so on the status bar — and stays there. The actions
// that save used to set their own routine status straight after, replacing
// the error before it was ever drawn: the chat was not being saved, and the
// screen said "new chat".
func TestFailedSaveIsNotOverwrittenByARoutineStatus(t *testing.T) {
	results := []client.SearchResult{{Title: "Alpacas", URL: "https://example.com/alpacas"}}

	actions := map[string]func(m *Model) tea.Cmd{
		"/system":         func(m *Model) tea.Cmd { return m.runSlash("/system be brief") },
		"/system (clear)": func(m *Model) tea.Cmd { return m.runSlash("/system") },
		"/model":          func(m *Model) tea.Cmd { return m.runSlash("/model qwen") },
		"model picker": func(m *Model) tea.Cmd {
			m.pick = newPicker(pickerModel, "Choose a model", []pickerItem{{id: "qwen2.5:7b", title: "qwen2.5:7b"}})
			m.mode = pickerModel
			return m.choosePicked()
		},
		"new chat": func(m *Model) tea.Cmd { return m.newSession() },
		"search results": func(m *Model) tea.Cmd {
			_, cmd := m.Update(searchDoneMsg{epoch: m.convEpoch, query: "alpacas", results: results})
			return cmd
		},
		"branch switch": func(m *Model) tea.Cmd { return m.switchVariant(0, 1) },
		"graph jump": func(m *Model) tea.Cmd {
			m.openGraph()
			m.graphCur = 0
			return m.graphJump()
		},
	}
	for name, act := range actions {
		t.Run(name, func(t *testing.T) {
			m := readyModel(t)
			m.models = []client.Model{{ID: "llama3.2:latest"}, {ID: "qwen2.5:7b"}}
			m.sess.Append(client.Message{Role: client.RoleUser, Content: "first"})
			m.sess.Append(client.Message{Role: client.RoleAssistant, Content: "reply"})
			m.sess.Rebase(0)
			m.sess.Append(client.Message{Role: client.RoleUser, Content: "first, edited"})
			m.rebuildCache()
			breakStore(t)

			cmd := act(m)

			if !m.statusErr || !strings.Contains(m.status, "could not save session") {
				t.Errorf("status = %q (err=%v), want the failed save left showing", m.status, m.statusErr)
			}
			if cmd == nil {
				t.Error("no command returned: the error would never expire from the status bar")
			}
		})
	}
}

// With the store healthy the same helper is invisible: the routine status
// shows, exactly as worded before.
func TestRoutineStatusShowsWhenTheSaveSucceeds(t *testing.T) {
	m := readyModel(t)
	m.sess.Append(client.Message{Role: client.RoleUser, Content: "hi"})

	m.runSlash("/system be brief")
	if m.statusErr || m.status != "system prompt set (8 chars)" {
		t.Errorf("status = %q (err=%v), want the routine confirmation", m.status, m.statusErr)
	}
	m.newSession()
	if m.statusErr || m.status != "new chat" {
		t.Errorf("status = %q (err=%v), want %q", m.status, m.statusErr, "new chat")
	}
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// The model picker describes each model by what the server reported about it,
// size included, and marks the one in use.
func TestModelPickerDescribesEachModel(t *testing.T) {
	m := newTestModel(t)
	m.models = []client.Model{
		{ID: "llama3.2:latest", ParameterSize: "3.2B", Quantization: "Q4_K_M", Size: 2019393189},
		{ID: "mystery:latest"}, // a server that reported nothing about it
	}

	m.openModelPicker()

	if m.mode != pickerModel || len(m.pick.items) != 3 {
		t.Fatalf("picker did not open on the two models and the install row: mode %v, %d items", m.mode, len(m.pick.items))
	}
	if m.pick.items[2].id != installRowID {
		t.Errorf("last row = %+v, want the install row", m.pick.items[2])
	}
	if got, want := m.pick.items[0].desc, "3.2B · Q4_K_M · 2.0 GB · current"; got != want {
		t.Errorf("desc = %q, want %q", got, want)
	}
	if got := m.pick.items[1].desc; got != "" {
		t.Errorf("desc = %q for a model with nothing reported, want it empty", got)
	}
}

func TestTruncate(t *testing.T) {
	if got := truncate("hello", 20); got != "hello" {
		t.Errorf("truncate did not leave a short string alone: %q", got)
	}
	got := truncate("hello world this is long", 10)
	if lipgloss.Width(got) > 10 {
		t.Errorf("truncate(%q) = %q, longer than the limit", "hello world this is long", got)
	}
	if !strings.HasSuffix(got, "…") {
		t.Errorf("truncate = %q, want an ellipsis marker", got)
	}
}

// Status text arrives at truncate already styled. Cutting by rune count used to
// slice escape sequences in half, spilling raw fragments into the frame.
func TestTruncateIsANSIAware(t *testing.T) {
	styled := "\x1b[38;5;208mzero zero zero zero zero\x1b[0m plain tail"
	got := truncate(styled, 8)

	if w := lipgloss.Width(got); w > 8 {
		t.Errorf("visible width = %d, want <= 8 (%q)", w, got)
	}
	if !strings.Contains(got, "…") {
		t.Errorf("truncate = %q, want the ellipsis marker", got)
	}
	if strings.Contains(got, "\x1b") && !strings.Contains(got, "\x1b[38;5;208m") {
		t.Errorf("truncate cut an escape sequence in half: %q", got)
	}
}

// errFake is a stand-in for a server-side failure.
type errFake struct{ msg string }

func (e errFake) Error() string { return e.msg }

// Typing must not change the composer's shape. The frame's Width covers
// content plus padding; when it was set two columns too tight, lipgloss
// wrapped the textarea's cursor line — whose styled trailing spaces survive
// the word-wrapper where bare ones are dropped — and the box grew a phantom
// row on the first keypress, shifting the whole welcome screen up. The bug
// only shows with colours on, because colourless trailing spaces are trimmed.
func TestComposerKeepsItsShapeWhileTyping(t *testing.T) {
	old := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(old)

	m := newTestModel(t)
	m.splashDone = true
	m.Update(tea.WindowSizeMsg{Width: 117, Height: 40})

	shape := func() (top, rows, width int) {
		lines := strings.Split(m.View(), "\n")
		top = -1
		for i, l := range lines {
			s := ansi.Strip(l)
			if strings.Contains(s, "╭") {
				top = i
				width = lipgloss.Width(strings.TrimSpace(s))
			}
			if strings.Contains(s, "│") || strings.Contains(s, "╭") || strings.Contains(s, "╰") {
				rows++
			}
		}
		return top, rows, width
	}

	beforeTop, beforeRows, beforeWidth := shape()
	for _, r := range "hello?" {
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	afterTop, afterRows, afterWidth := shape()

	if beforeTop != afterTop {
		t.Errorf("composer top moved from row %d to %d after typing", beforeTop, afterTop)
	}
	if beforeRows != afterRows {
		t.Errorf("composer grew from %d to %d rows after typing", beforeRows, afterRows)
	}
	if beforeWidth != afterWidth {
		t.Errorf("composer width changed from %d to %d after typing", beforeWidth, afterWidth)
	}
}

// The requested composer width is the box's outer width, border included.
func TestComposerRendersAtTheRequestedWidth(t *testing.T) {
	m := newTestModel(t)
	m.Update(tea.WindowSizeMsg{Width: 117, Height: 40})

	box := strings.Split(m.renderComposer(74), "\n")
	if got := lipgloss.Width(box[0]); got != 74 {
		t.Errorf("outer width = %d, want the requested 74", got)
	}
	if len(box) != composerRows {
		t.Errorf("box has %d rows, want %d", len(box), composerRows)
	}
}

// dockedChat is a chat with history at the given size: the docked layout,
// composer at full width, nothing sliding.
func dockedChat(t *testing.T, width, height int) *Model {
	t.Helper()
	m := newTestModel(t)
	m.splashDone = true
	m.Update(tea.WindowSizeMsg{Width: width, Height: height})
	m.sess.Append(client.Message{Role: client.RoleUser, Content: "hello there"})
	m.sess.Append(client.Message{Role: client.RoleAssistant, Content: "general kenobi"})
	m.rebuildCache()
	m.refreshViewport(true)
	return m
}

// Drawing a composer resizes the textarea to fit it. The docked view used to
// render the welcome screen's narrow composer after its own, on every frame,
// purely to learn a row it only needs mid-slide — so each frame ended with
// the textarea wrapped for a box that was not on screen, and the keys pressed
// between frames moved through wraps the user could not see.
func TestChatViewLeavesTheTextareaAtItsOnScreenWidth(t *testing.T) {
	m := dockedChat(t, 200, 50)

	m.renderComposer(m.composerWidth(0))
	narrow := m.input.Width()
	m.renderComposer(m.composerWidth(1))
	docked := m.input.Width()
	if narrow >= docked {
		t.Fatalf("test needs a terminal wide enough to tell the two apart: %d vs %d", narrow, docked)
	}

	m.View()
	if got := m.input.Width(); got != docked {
		t.Errorf("textarea is %d columns after a frame, want the docked composer's %d (welcome width is %d)",
			got, docked, narrow)
	}

	// What that breaks: a line that fits the box on screen but not the narrow
	// one counted as two rows, so ↑ from it moved within a phantom wrap
	// instead of climbing onto the attachment chips.
	m.attachments = []attachment{{kind: attachText, content: "pasted", lines: 5}}
	m.input.SetValue(strings.Repeat("x", narrow+10))
	m.View()
	m.Update(tea.KeyMsg{Type: tea.KeyUp})
	if m.attachFocus != 0 {
		t.Errorf("↑ from a one-row message did not reach the chips (attachFocus = %d)", m.attachFocus)
	}
}

// On a short terminal the dock sits above the row the welcome screen used.
// The docked position used to come out of the slide's interpolation even at
// rest, which rounds an upward journey one row short — pushing the composer
// down a row and the status bar, errors and all, off the screen.
func TestDockedComposerLeavesRoomForTheStatusBar(t *testing.T) {
	for _, size := range [][2]int{{60, 16}, {80, 24}, {200, 50}} {
		m := dockedChat(t, size[0], size[1])
		rows := strings.Split(ansi.Strip(m.View()), "\n")

		if len(rows) != size[1] {
			t.Errorf("%dx%d: frame has %d rows", size[0], size[1], len(rows))
			continue
		}
		if last := rows[len(rows)-1]; !strings.Contains(last, "2 messages") {
			t.Errorf("%dx%d: last row is %q, want the status bar", size[0], size[1], last)
		}
		if above := rows[len(rows)-2]; !strings.Contains(above, "╰") {
			t.Errorf("%dx%d: row above the status bar is %q, want the composer's bottom edge", size[0], size[1], above)
		}
	}
}

// The slide must arrive exactly at its destination whichever way it travels.
// Truncation toward zero stopped an upward journey one row short.
func TestLerpIntArrivesInBothDirections(t *testing.T) {
	cases := []struct {
		from, to int
		t        float64
		want     int
	}{
		{10, 20, 0, 10},
		{10, 20, 1, 20},
		{10, 20, 0.5, 15},
		{10, 13, 0.5, 12}, // 11.5 rounds up, as it always did
		{20, 10, 0, 20},
		{20, 10, 1, 10},
		{14, 11, 1, 11},
		{20, 10, 0.5, 15},
		{14, 11, 0.9, 11}, // 11.3 is nearer the dock than a row above it
	}
	for _, c := range cases {
		if got := lerpInt(c.from, c.to, c.t); got != c.want {
			t.Errorf("lerpInt(%d, %d, %v) = %d, want %d", c.from, c.to, c.t, got, c.want)
		}
	}
}

// Sprite rows are all rendered at the art's full width so that per-line
// centring cannot shear the image.
func TestSpriteRowsAreFullWidth(t *testing.T) {
	want := widestRow(miniAlpaca)
	for i, l := range strings.Split(renderSprite(miniAlpaca), "\n") {
		if got := lipgloss.Width(l); got != want {
			t.Errorf("sprite row %d is %d cells wide, want %d", i, got, want)
		}
	}
}

// The wheel scrolls the transcript; in a picker it moves the cursor instead.
func TestMouseWheelScrollsTheTranscript(t *testing.T) {
	m := newTestModel(t)
	m.splashDone = true
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 12})

	for i := 0; i < 30; i++ {
		m.sess.Append(client.Message{Role: client.RoleUser, Content: fmt.Sprintf("message %d", i)})
	}
	m.rebuildCache()
	m.refreshViewport(true)
	m.viewport.GotoTop()

	m.Update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelDown})
	if got := m.viewport.YOffset; got != wheelStep {
		t.Errorf("one wheel notch moved the view to offset %d, want %d", got, wheelStep)
	}
	m.Update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelUp})
	if got := m.viewport.YOffset; got != 0 {
		t.Errorf("wheel up did not return to the top: offset %d", got)
	}
}

func TestMouseWheelMovesThePickerCursor(t *testing.T) {
	m := newTestModel(t)
	m.splashDone = true
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})

	m.pick = newPicker(pickerModel, "Choose a model", []pickerItem{
		{id: "a", title: "a"}, {id: "b", title: "b"}, {id: "c", title: "c"},
	})
	m.mode = pickerModel

	m.Update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelDown})
	if m.pick.cursor != 1 {
		t.Errorf("wheel down moved the cursor to %d, want 1", m.pick.cursor)
	}
	m.Update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelUp})
	if m.pick.cursor != 0 {
		t.Errorf("wheel up moved the cursor to %d, want 0", m.pick.cursor)
	}
}
