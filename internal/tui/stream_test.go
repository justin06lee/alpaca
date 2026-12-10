package tui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/config"
	"github.com/justin06lee/alpaca/internal/session"
)

// midReply is a ready model with one prompt sent and half a reply on screen.
func midReply(t *testing.T) *Model {
	t.Helper()
	m := readyModel(t)
	m.sess.Append(client.Message{Role: client.RoleUser, Content: "hi"})
	m.cacheLast()
	primeStream(m)
	m.Update(streamEvent{content: "half an ans"})
	if m.streamBuf != "half an ans" {
		t.Fatalf("streamBuf = %q, want the event folded in", m.streamBuf)
	}
	return m
}

// wantSaved loads a session back from the store and checks what it holds.
func wantSaved(t *testing.T, m *Model, id string, want ...string) {
	t.Helper()
	saved, err := m.store.Load(id)
	if err != nil {
		t.Fatalf("Load(%s): %v", id, err)
	}
	var got []string
	for _, msg := range saved.Messages {
		got = append(got, msg.Role+": "+msg.Content)
	}
	if strings.Join(got, " | ") != strings.Join(want, " | ") {
		t.Errorf("saved chat holds %q, want %q", got, want)
	}
}

// lateArrivals replays what the reader goroutine of an ended stream can still
// deliver — one more event, then the close — and checks nothing listens.
func lateArrivals(t *testing.T, m *Model, gen int) {
	t.Helper()
	if _, cmd := m.Update(streamEvent{content: " — late", gen: gen}); cmd != nil {
		t.Error("a stale event re-armed the reader for a stream that is over")
	}
	if _, cmd := m.Update(streamClosedMsg{gen: gen}); cmd != nil {
		t.Error("a stale close was acted on")
	}
}

// The reply in progress belongs to the chat that asked for it. ctrl+n used to
// save that chat without it, and then — when the cancelled stream finally
// closed — append the partial reply to the brand-new empty one.
func TestNewChatMidReplyKeepsTheReplyWithItsChat(t *testing.T) {
	m := midReply(t)
	oldID, gen := m.sess.ID, m.streamGen

	m.Update(tea.KeyMsg{Type: tea.KeyCtrlN})

	if m.streaming {
		t.Error("still streaming after starting a new chat")
	}
	if m.sess.ID == oldID || !m.sess.Empty() {
		t.Fatalf("new chat is not a fresh one: %+v", m.sess)
	}
	wantSaved(t, m, oldID, "user: hi", "assistant: half an ans")

	lateArrivals(t, m, gen)
	if !m.sess.Empty() {
		t.Errorf("the old reply leaked into the new chat: %+v", m.sess.Messages)
	}
	if m.streamBuf != "" {
		t.Errorf("streamBuf = %q after stale events, want it untouched", m.streamBuf)
	}
	wantSaved(t, m, oldID, "user: hi", "assistant: half an ans")

	// Nor may the old stream's tail be taken for part of the next reply.
	m.sess.Append(client.Message{Role: client.RoleUser, Content: "next"})
	primeStream(m)
	lateArrivals(t, m, gen)
	if m.streamBuf != "" || !m.streaming {
		t.Errorf("a stale event reached the next stream: buf %q, streaming %v", m.streamBuf, m.streaming)
	}
}

// Opening another saved chat mid-reply did not even stop the stream: the
// model kept generating, and the reply was committed to the chat just opened.
func TestOpeningAnotherChatMidReplyKeepsTheReplyWithItsChat(t *testing.T) {
	m := midReply(t)
	oldID, gen := m.sess.ID, m.streamGen

	other := session.New("llama3.2:latest", "test")
	other.Append(client.Message{Role: client.RoleUser, Content: "an older question"})
	other.Append(client.Message{Role: client.RoleAssistant, Content: "an older answer"})
	if err := m.store.Save(other); err != nil {
		t.Fatalf("Save: %v", err)
	}

	m.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	if m.mode != pickerSession {
		t.Fatalf("ctrl+s did not open the saved chats mid-reply (status %q)", m.status)
	}
	for row, idx := range m.pick.visible {
		if m.pick.items[idx].id == other.ID {
			m.pick.cursor = row
		}
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})

	if m.sess.ID != other.ID {
		t.Fatalf("picker did not open the other chat: %q", m.sess.ID)
	}
	if m.streaming {
		t.Error("the reply kept streaming into a chat that did not ask for it")
	}
	lateArrivals(t, m, gen)

	if len(m.sess.Messages) != 2 || len(m.rendered) != 2 {
		t.Errorf("opened chat has %d messages (%d rendered), want its own 2",
			len(m.sess.Messages), len(m.rendered))
	}
	wantSaved(t, m, other.ID, "user: an older question", "assistant: an older answer")
	wantSaved(t, m, oldID, "user: hi", "assistant: half an ans")
}

// A chat that will not open must cost the current one nothing, a reply in
// progress included.
func TestFailingToOpenAChatLeavesTheReplyRunning(t *testing.T) {
	m := midReply(t)
	oldID := m.sess.ID

	m.pick = newPicker(pickerSession, "Saved chats", []pickerItem{{id: "no-such-chat", title: "gone"}})
	m.mode = pickerSession
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})

	if !m.statusErr || !strings.Contains(m.status, "could not open") {
		t.Errorf("status = %q (err=%v), want the failure reported", m.status, m.statusErr)
	}
	if m.sess.ID != oldID || !m.streaming || m.streamBuf != "half an ans" {
		t.Errorf("a failed open disturbed the reply: streaming %v, buf %q", m.streaming, m.streamBuf)
	}
}

// blockSaving makes saving one session fail while the rest of the store goes
// on working: a directory squats on the session's file name, so the rename
// that installs a save has nowhere to land. Other chats still load, which a
// wholly broken store would not allow, and it fails the same for root.
func blockSaving(t *testing.T, id string) {
	t.Helper()
	squat := filepath.Join(os.Getenv("ALPACA_HOME"), "sessions", id+".json")
	if err := os.MkdirAll(squat, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(squat, "occupied"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// wantKept checks the chat that could not be saved is still the one open.
func wantKept(t *testing.T, m *Model, id string, epoch int, want ...string) {
	t.Helper()
	if m.sess.ID != id {
		t.Fatalf("the unsaved chat was swapped away: now %q, want %q", m.sess.ID, id)
	}
	var got []string
	for _, msg := range m.sess.Messages {
		got = append(got, msg.Role+": "+msg.Content)
	}
	if strings.Join(got, " | ") != strings.Join(want, " | ") {
		t.Errorf("chat holds %q, want %q", got, want)
	}
	if len(m.rendered) != len(m.sess.Messages) {
		t.Errorf("%d messages rendered for %d in the chat", len(m.rendered), len(m.sess.Messages))
	}
	if !m.statusErr || !strings.Contains(m.status, "could not save session") {
		t.Errorf("status = %q (err=%v), want the failed save showing", m.status, m.statusErr)
	}
	if m.convEpoch != epoch {
		t.Errorf("conversation epoch moved from %d to %d though the conversation did not change", epoch, m.convEpoch)
	}
}

// A chat that cannot be saved exists only in memory. Starting a new one used
// to replace it regardless: the error on the status bar described a loss
// that had, by then, already happened.
func TestNewChatIsRefusedWhenTheCurrentOneCannotBeSaved(t *testing.T) {
	m := midReply(t)
	id, epoch := m.sess.ID, m.convEpoch
	blockSaving(t, id)

	m.Update(tea.KeyMsg{Type: tea.KeyCtrlN})

	// The reply in progress was settled into the chat, which is still here.
	if m.streaming {
		t.Error("still streaming after ctrl+n")
	}
	wantKept(t, m, id, epoch, "user: hi", "assistant: half an ans")

	// Nothing is lost by trying again, and it goes through once saving works.
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlN})
	wantKept(t, m, id, epoch, "user: hi", "assistant: half an ans")

	if err := os.RemoveAll(filepath.Join(os.Getenv("ALPACA_HOME"), "sessions", id+".json")); err != nil {
		t.Fatal(err)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlN})
	if m.sess.ID == id || !m.sess.Empty() || m.status != "new chat" {
		t.Fatalf("ctrl+n did not start a new chat once saving worked: status %q", m.status)
	}
	if m.convEpoch == epoch {
		t.Error("conversation epoch did not move with the new chat")
	}
	wantSaved(t, m, id, "user: hi", "assistant: half an ans")
}

// The same for opening a saved chat: the one on screen is not given up until
// it is safely on disk.
func TestOpeningAChatIsRefusedWhenTheCurrentOneCannotBeSaved(t *testing.T) {
	m := readyModel(t)
	m.sess.Append(client.Message{Role: client.RoleUser, Content: "not saved anywhere yet"})
	m.cacheLast()
	id, epoch := m.sess.ID, m.convEpoch

	other := session.New("llama3.2:latest", "test")
	other.Append(client.Message{Role: client.RoleUser, Content: "an older question"})
	if err := m.store.Save(other); err != nil {
		t.Fatalf("Save: %v", err)
	}
	blockSaving(t, id)

	open := func() {
		m.pick = newPicker(pickerSession, "Saved chats", []pickerItem{{id: other.ID, title: "older"}})
		m.mode = pickerSession
		m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	}
	open()
	wantKept(t, m, id, epoch, "user: not saved anywhere yet")

	if err := os.RemoveAll(filepath.Join(os.Getenv("ALPACA_HOME"), "sessions", id+".json")); err != nil {
		t.Fatal(err)
	}
	open()
	if m.sess.ID != other.ID || m.status != "opened: older" {
		t.Fatalf("the saved chat did not open once saving worked: status %q", m.status)
	}
	wantSaved(t, m, id, "user: not saved anywhere yet")
}

// An empty chat has nothing to lose, so nothing about the disk can hold it:
// the store does not even try to write one.
func TestEmptyChatSwapsFreelyWhateverTheDisk(t *testing.T) {
	m := readyModel(t)
	id := m.sess.ID
	breakStore(t)

	m.Update(tea.KeyMsg{Type: tea.KeyCtrlN})

	if m.sess.ID == id || m.statusErr || m.status != "new chat" {
		t.Errorf("an empty chat was held back: status %q (err=%v)", m.status, m.statusErr)
	}
}

// Clearing asks for an empty chat, so the reply in progress is dropped — and
// stays dropped when the cancelled stream finally closes.
func TestClearMidReplyStaysEmpty(t *testing.T) {
	m := midReply(t)
	gen := m.streamGen

	m.clearMessages()

	if m.streaming || m.streamBuf != "" {
		t.Errorf("clear left the stream running: streaming %v, buf %q", m.streaming, m.streamBuf)
	}
	lateArrivals(t, m, gen)
	if !m.sess.Empty() || len(m.rendered) != 0 {
		t.Errorf("the cleared chat got its reply back: %+v", m.sess.Messages)
	}
}

// Quitting mid-reply exits before the stream's close can ever be handled, so
// the partial reply has to be committed on the way out.
func TestQuitMidReplySavesThePartialReply(t *testing.T) {
	m := midReply(t)
	id := m.sess.ID

	if _, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC}); cmd == nil {
		t.Fatal("ctrl+c did not quit")
	}

	if m.streaming {
		t.Error("still streaming after quit")
	}
	wantSaved(t, m, id, "user: hi", "assistant: half an ans")
}

// The save made while quitting is the one failure with no status bar left to
// show it on. It used to be thrown away: leave with an unwritable disk and
// the conversation was gone without a word. It is now kept for the command
// line, which prints whatever Err returns once the interface has exited.
func TestQuitReportsAChatItCouldNotSave(t *testing.T) {
	m := midReply(t)
	blockSaving(t, m.sess.ID)

	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})

	// The quit itself is not held up.
	if cmd == nil || !m.quitting {
		t.Fatal("a failed save stopped the program from quitting")
	}
	if _, isQuit := cmd().(tea.QuitMsg); !isQuit {
		t.Errorf("ctrl+c returned %T, want the quit", cmd())
	}

	err := m.Err()
	if err == nil {
		t.Fatal("Err() = nil after a failed final save: the chat was lost silently")
	}
	if !strings.HasPrefix(err.Error(), "could not save the chat before exiting: ") {
		t.Errorf("Err() = %q, want it worded for the person reading the terminal", err)
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("Err() = %q, want the cause carried along", err)
	}
}

// Leaving normally reports nothing, whether there was a chat to save or not —
// and an empty chat is not a failure even when the disk would refuse it.
func TestQuitIsSilentWhenThereIsNothingToReport(t *testing.T) {
	m := midReply(t)
	id := m.sess.ID
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if err := m.Err(); err != nil {
		t.Errorf("Err() = %v after a clean quit", err)
	}
	wantSaved(t, m, id, "user: hi", "assistant: half an ans")

	empty := readyModel(t)
	breakStore(t)
	empty.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if err := empty.Err(); err != nil {
		t.Errorf("Err() = %v for an empty chat, which is never written", err)
	}
}

// A connection failure is why the session ended; it is the one reported even
// if a save failed as well.
func TestConnectionErrorOutranksAFailedExitSave(t *testing.T) {
	m := readyModel(t)
	m.sess.Append(client.Message{Role: client.RoleUser, Content: "hi"})
	blockSaving(t, m.sess.ID)
	noRoute := errFake{"no route to the server"}
	m.connectErr = noRoute

	m.quit()

	if err := m.Err(); err != noRoute {
		t.Errorf("Err() = %v, want the connection error", err)
	}
	if m.exitSaveErr == nil {
		t.Error("the save did not fail: the test is not exercising the tie")
	}
}

// A deliberate stop reads "stopped" whether or not the cancellation error won
// its race onto the event channel.
func TestStopReportsStoppedWithoutAnErrorEvent(t *testing.T) {
	m := midReply(t)

	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if !m.streaming {
		t.Fatal("esc ended the stream itself; the channel close is what commits")
	}
	m.Update(streamClosedMsg{gen: m.streamGen})

	if m.streaming {
		t.Fatal("still streaming after the channel closed")
	}
	if m.status != "stopped" || m.statusErr {
		t.Errorf("status = %q (err=%v), want a plain %q", m.status, m.statusErr, "stopped")
	}
	if last := m.sess.Messages[len(m.sess.Messages)-1]; last.Content != "half an ans" {
		t.Errorf("partial reply not kept: %+v", last)
	}

	// The flag belongs to that reply alone: the next one, ending on its own,
	// is not "stopped".
	m.status = ""
	primeStream(m)
	m.Update(streamEvent{content: "a whole answer", gen: m.streamGen})
	m.Update(streamClosedMsg{gen: m.streamGen})
	if m.status != "" {
		t.Errorf("status = %q after a reply that finished on its own", m.status)
	}
}

// Search results are context for the conversation that asked for them. A
// search outlives a chat switch easily, and its results used to be appended
// to whichever chat was open when they landed — or, after /clear, straight
// back into the chat that had just been emptied.
func TestSearchResultsForAnotherChatAreDropped(t *testing.T) {
	results := []client.SearchResult{{Title: "Alpacas", URL: "https://example.com/alpacas", Snippet: "They hum."}}

	leave := map[string]func(t *testing.T, m *Model){
		"new chat": func(t *testing.T, m *Model) { m.newSession() },
		"clear":    func(t *testing.T, m *Model) { m.clearMessages() },
		"opening a saved chat": func(t *testing.T, m *Model) {
			other := session.New("llama3.2:latest", "test")
			other.Append(client.Message{Role: client.RoleUser, Content: "an older question"})
			if err := m.store.Save(other); err != nil {
				t.Fatalf("Save: %v", err)
			}
			m.pick = newPicker(pickerSession, "Saved chats", []pickerItem{{id: other.ID, title: "older"}})
			m.mode = pickerSession
			m.choosePicked()
			if m.sess.ID != other.ID {
				t.Fatalf("picker did not open the other chat")
			}
		},
	}
	for name, away := range leave {
		t.Run(name, func(t *testing.T) {
			m := readyModel(t)
			m.sess.Append(client.Message{Role: client.RoleUser, Content: "hi"})
			m.cacheLast()
			asked := m.convEpoch // what runSearch records as it sets off

			away(t, m)
			before := len(m.sess.Messages)
			m.Update(searchDoneMsg{epoch: asked, query: "alpacas", results: results})

			if len(m.sess.Messages) != before {
				t.Errorf("results for a conversation that is gone were added to this one: %+v", m.sess.Messages)
			}
			if m.statusErr || !strings.Contains(m.status, "after switching chats") {
				t.Errorf("status = %q (err=%v), want a plain note that the results came late", m.status, m.statusErr)
			}
		})
	}

	// Results for the conversation that is still open land as before.
	m := readyModel(t)
	m.Update(searchDoneMsg{epoch: m.convEpoch, query: "alpacas", results: results})
	if len(m.sess.Messages) != 1 || m.sess.Messages[0].Role != client.RoleSystem {
		t.Fatalf("results for the open chat were not added: %+v", m.sess.Messages)
	}
	if !strings.Contains(m.sess.Messages[0].Content, "https://example.com/alpacas") {
		t.Errorf("search context lost its results: %q", m.sess.Messages[0].Content)
	}
}

// A stream that fails exactly as the event buffer fills must still report why.
// The reader used to give up on the error rather than wait for room, so the
// reply just stopped, with nothing on the status bar to say it was cut short.
func TestStreamFailureIsDeliveredThroughAFullBuffer(t *testing.T) {
	t.Setenv("ALPACA_HOME", t.TempDir())

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"id":"stream-id","name":"workshop","service":"alpaca"}`)
	})
	// Exactly a bufferful of tokens, then the connection drops with no
	// terminator — which the client reports as an error.
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := 0; i < streamBuffer; i++ {
			fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"x"}}]}`+"\n\n")
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	profiles, err := config.LoadProfiles()
	if err != nil {
		t.Fatalf("LoadProfiles: %v", err)
	}
	prof := &config.Profile{ID: "stream-id", Name: "workshop", APIKey: "k",
		LAN: []string{strings.TrimPrefix(srv.URL, "http://")}}
	profiles.Add(prof)
	c, err := client.Connect(context.Background(), prof, client.Options{SkipDiscovery: true})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	store, err := session.NewStore()
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	m := New(Connected(c), store, profiles, "workshop", session.New("llama3.2:latest", "workshop"))
	m.client = c
	m.sess.Append(client.Message{Role: client.RoleUser, Content: "hi"})
	m.startStream()

	// Let the buffer fill before anything is read, so the error arrives to
	// find no room.
	deadline := time.Now().Add(5 * time.Second)
	for len(m.events) < streamBuffer {
		if time.Now().After(deadline) {
			t.Fatalf("buffer never filled: %d of %d events", len(m.events), streamBuffer)
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)

	for ev := range m.events {
		m.handleStreamEvent(ev)
	}
	m.finishStream()

	if !m.statusErr || m.status == "" {
		t.Errorf("status = %q (err=%v), want the stream's failure reported", m.status, m.statusErr)
	}
	if got := m.sess.Messages[len(m.sess.Messages)-1].Content; got != strings.Repeat("x", streamBuffer) {
		t.Errorf("partial reply is %d bytes, want the %d that arrived", len(got), streamBuffer)
	}
}
