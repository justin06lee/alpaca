package tui

import (
	"strings"
	"testing"

	"github.com/justin06lee/alpaca/internal/client"
)

// Search results are context for the conversation that asked for them. A
// search outlives a chat switch easily, and its results used to be appended
// to whichever chat was open when they landed.
func TestSearchResultsForAnotherChatAreDropped(t *testing.T) {
	m := readyModel(t)
	results := []client.SearchResult{{Title: "Alpacas", URL: "https://example.com/alpacas", Snippet: "They hum."}}

	m.Update(searchDoneMsg{session: "some-other-chat", query: "alpacas", results: results})

	if len(m.sess.Messages) != 0 {
		t.Errorf("results for another chat were added to this one: %+v", m.sess.Messages)
	}
	if m.statusErr || !strings.Contains(m.status, "after switching chats") {
		t.Errorf("status = %q (err=%v), want a plain note that the results came late", m.status, m.statusErr)
	}

	// Results for the chat that is open still land.
	m.Update(searchDoneMsg{session: m.sess.ID, query: "alpacas", results: results})
	if len(m.sess.Messages) != 1 || m.sess.Messages[0].Role != client.RoleSystem {
		t.Fatalf("results for the open chat were not added: %+v", m.sess.Messages)
	}
	if !strings.Contains(m.sess.Messages[0].Content, "https://example.com/alpacas") {
		t.Errorf("search context lost its results: %q", m.sess.Messages[0].Content)
	}
}
