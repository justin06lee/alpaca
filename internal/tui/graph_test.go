package tui

import (
	"strings"
	"testing"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/justin06lee/alpaca/internal/client"
)

// The tree flattens with chains at one indent and forks pushed sideways.
func TestGraphFlattensForksSideways(t *testing.T) {
	m := branchedModel(t)
	m.openGraph()

	if !m.graphOpen {
		t.Fatal("openGraph did not open the graph")
	}
	// u1, a1, then two variants of u2 each with a reply: six rows.
	if len(m.graphRows) != 6 {
		t.Fatalf("graph rows = %d, want 6", len(m.graphRows))
	}

	// The unbranched chain sits at the left edge.
	if m.graphRows[0].prefix != "" || m.graphRows[1].prefix != "" {
		t.Errorf("chain rows are indented: %q, %q", m.graphRows[0].prefix, m.graphRows[1].prefix)
	}
	// The two variants carry connectors and the fork star.
	var forks []graphRow
	for _, row := range m.graphRows {
		if row.fork {
			forks = append(forks, row)
		}
	}
	if len(forks) != 2 {
		t.Fatalf("fork rows = %d, want the 2 variants", len(forks))
	}
	if !strings.Contains(forks[0].prefix, "├─") || !strings.Contains(forks[1].prefix, "└─") {
		t.Errorf("variant connectors wrong: %q, %q", forks[0].prefix, forks[1].prefix)
	}

	// The live branch is marked; the abandoned one is not.
	onPath := 0
	for _, row := range m.graphRows {
		if row.onPath {
			onPath++
		}
	}
	if onPath != 4 {
		t.Errorf("onPath rows = %d, want the 4 live messages", onPath)
	}
}

// The cursor opens on the newest live message, and enter on an off-path row
// swaps that branch in and lands the transcript on it.
func TestGraphJumpActivatesTheChosenBranch(t *testing.T) {
	m := branchedModel(t)
	m.openGraph()

	if got := m.graphRows[m.graphCur].id; got != m.sess.Head {
		t.Errorf("cursor opened on %q, want the head", got)
	}

	// Find the abandoned branch's reply.
	target := -1
	for i, row := range m.graphRows {
		if !row.onPath && strings.Contains(row.label, "original answer") {
			target = i
		}
	}
	if target < 0 {
		t.Fatal("abandoned branch missing from the graph")
	}

	m.graphCur = target
	m.handleKey(tea.KeyMsg{Type: tea.KeyEnter})

	if m.graphOpen {
		t.Error("jump left the graph open")
	}
	if got := m.sess.Messages[3].Content; got != "original answer" {
		t.Errorf("jump did not activate the branch: message 3 = %q", got)
	}
}

// Node summaries label the graph once they exist; excerpts stand in before.
func TestGraphPrefersSummaries(t *testing.T) {
	m := branchedModel(t)
	m.sess.EnsureTree()
	for _, node := range m.sess.Tree {
		if node.Msg.Content == "first question" {
			node.Sum = "asks the opening question"
		}
	}
	m.openGraph()

	var labels []string
	for _, row := range m.graphRows {
		labels = append(labels, row.label)
	}
	joined := strings.Join(labels, "\n")
	if !strings.Contains(joined, "asks the opening question") {
		t.Errorf("summary not used as a label:\n%s", joined)
	}
	if !strings.Contains(joined, "edited prompt") {
		t.Errorf("excerpt stand-in missing:\n%s", joined)
	}

	view := stripANSI(m.graphView())
	if !strings.Contains(view, "asks the opening question") {
		t.Errorf("graph view missing the summary:\n%s", view)
	}
	if !strings.Contains(view, "conversation graph") {
		t.Errorf("graph view missing its header:\n%s", view)
	}
}

// /graph on an empty chat degrades to a status line, not a blank screen.
func TestGraphNeedsAConversation(t *testing.T) {
	m := readyModel(t)
	m.runSlash("/graph")
	if m.graphOpen {
		t.Error("graph opened over an empty conversation")
	}
	if m.status == "" {
		t.Error("no status explaining why nothing happened")
	}
}

func TestExcerptCollapsesWhitespace(t *testing.T) {
	got := excerpt("  a\n\n  question\tover   lines  ")
	if got != "a question over lines" {
		t.Errorf("excerpt = %q", got)
	}
	long := excerpt(strings.Repeat("word ", 40))
	if !strings.HasSuffix(long, "…") {
		t.Errorf("long excerpt not truncated: %q", long)
	}
}

func TestFirstSentenceLineTidiesModelOutput(t *testing.T) {
	got := firstSentenceLine("\n\n\"Asks about baking bread.\"\nExtra commentary.")
	if got != "Asks about baking bread." {
		t.Errorf("firstSentenceLine = %q", got)
	}
}

// The clip must not cut a character in half: a byte offset that lands inside
// one leaves invalid UTF-8 at the end of the request.
func TestClipForSummaryCutsOnACharacterBoundary(t *testing.T) {
	// One byte of ASCII, then three-byte characters, so the limit falls
	// mid-character.
	long := "a" + strings.Repeat("語", summaryClip)
	got := clipForSummary(long)

	if !utf8.ValidString(got) {
		t.Fatalf("clip split a character: ends %q", got[len(got)-8:])
	}
	if !strings.HasSuffix(got, "…") {
		t.Errorf("clipped text is not marked as clipped: ends %q", got[len(got)-8:])
	}
	head := strings.TrimSuffix(got, "…")
	if !strings.HasPrefix(long, head) {
		t.Error("clip changed the text it kept")
	}
	if len(head) > summaryClip || len(head) < summaryClip-utf8.UTFMax {
		t.Errorf("kept %d bytes, want just under the %d-byte limit", len(head), summaryClip)
	}

	// Anything that fits goes through untouched, to the byte.
	for _, short := range []string{"", "a short message", strings.Repeat("x", summaryClip), strings.Repeat("語", summaryClip/3)} {
		if clipForSummary(short) != short {
			t.Errorf("a %d-byte message was clipped", len(short))
		}
	}
	// ASCII over the limit is cut exactly at it, as before.
	if got := clipForSummary(strings.Repeat("x", summaryClip+50)); got != strings.Repeat("x", summaryClip)+"…" {
		t.Errorf("ASCII clip kept %d bytes, want %d", len(got)-len("…"), summaryClip)
	}
}

// graphingModel is a branched chat with a client behind it, so opening the
// graph starts a summarization chain. The requests themselves are never run:
// the tests play the answers in by hand.
func graphingModel(t *testing.T) *Model {
	t.Helper()
	m := branchedModel(t)
	c, stop, err := client.NewDemo()
	if err != nil {
		t.Fatalf("NewDemo: %v", err)
	}
	t.Cleanup(stop)
	m.client = c
	return m
}

// Closing the graph does not recall the request in flight. Its answer used to
// schedule the next request regardless — so after close and reopen, the old
// chain carried on beside the new one, two requests at a time against a
// server that can only usefully run one.
func TestStaleSummaryDoesNotContinueAClosedChain(t *testing.T) {
	m := graphingModel(t)

	if cmd := m.openGraph(); cmd == nil || !m.graphBusy {
		t.Fatal("opening the graph did not start summarizing")
	}
	first := m.graphRows[0].id
	stale := m.graphGen

	// Close with that first request still out, and open again: a new chain.
	m.closeGraph()
	if cmd := m.openGraph(); cmd == nil || !m.graphBusy {
		t.Fatal("reopening the graph did not start summarizing")
	}
	if m.graphGen == stale {
		t.Fatal("the reopened graph is running the old chain's generation")
	}
	total := m.graphTotal

	// The old chain's answer lands. The work is kept; the chain is not.
	if cmd := m.handleGraphSum(graphSumMsg{id: first, sum: "asks the first question", gen: stale}); cmd != nil {
		t.Error("a stale answer scheduled something — a second chain is running")
	}
	if got := m.sess.Tree[first].Sum; got != "asks the first question" {
		t.Errorf("stale answer's summary = %q, want it kept: the work was done", got)
	}
	if !m.graphRows[0].sum || m.graphRows[0].label != "asks the first question" {
		t.Errorf("open graph still shows %q for a node that has its summary", m.graphRows[0].label)
	}
	if m.graphDone != 0 || m.graphTotal != total || !m.graphBusy {
		t.Errorf("a stale answer moved the current chain's progress: %d/%d busy=%v",
			m.graphDone, m.graphTotal, m.graphBusy)
	}

	// A stale failure is nobody's news.
	if cmd := m.handleGraphSum(graphSumMsg{id: first, err: errFake{"timed out"}, gen: stale}); cmd != nil || m.statusErr || !m.graphBusy {
		t.Errorf("a stale failure disturbed the current chain: status %q, busy=%v", m.status, m.graphBusy)
	}

	// The current chain's own answer counts, and asks for the next.
	second := m.graphRows[1].id
	if cmd := m.handleGraphSum(graphSumMsg{id: second, sum: "answers it", gen: m.graphGen}); cmd == nil {
		t.Error("the current chain's answer did not schedule the next request")
	}
	if m.graphDone != 1 {
		t.Errorf("graphDone = %d after one current answer, want 1", m.graphDone)
	}

	// And a late answer never overwrites what a newer chain already wrote.
	m.handleGraphSum(graphSumMsg{id: second, sum: "an older take", gen: stale})
	if got := m.sess.Tree[second].Sum; got != "answers it" {
		t.Errorf("a stale answer replaced a newer summary with %q", got)
	}
}

// An answer that arrives after the graph was simply closed is still saved
// with the session — and still starts nothing.
func TestSummaryArrivingAfterCloseIsKept(t *testing.T) {
	m := graphingModel(t)
	m.openGraph()
	first, gen := m.graphRows[0].id, m.graphGen
	m.closeGraph()

	if cmd := m.handleGraphSum(graphSumMsg{id: first, sum: "asks the first question", gen: gen}); cmd != nil {
		t.Error("an answer for a closed graph scheduled another request")
	}
	if m.graphBusy {
		t.Error("a closed graph is marked busy")
	}
	saved, err := m.store.Load(m.sess.ID)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := saved.Tree[first].Sum; got != "asks the first question" {
		t.Errorf("saved summary = %q, want the late answer persisted", got)
	}
}

// With no profile to record it on — the offline demo — choosing a graphing
// model announced the choice and then went on using the chat model.
func TestGraphModelChoiceHoldsWithoutAProfile(t *testing.T) {
	m := branchedModel(t)
	m.models = []client.Model{{ID: "llama3.2:latest"}, {ID: "qwen2.5:7b"}}
	m.profileName = "demo" // no such entry, as in demo mode

	if got := m.graphModelName(); got != "llama3.2:latest" {
		t.Fatalf("graphing model = %q before any choice, want the chat model", got)
	}

	m.runSlash("/graph model qwen")

	if m.status != "graphing model: qwen2.5:7b" {
		t.Fatalf("status = %q, want the choice confirmed", m.status)
	}
	if got := m.graphModelName(); got != "qwen2.5:7b" {
		t.Errorf("graphing model = %q after choosing qwen2.5:7b", got)
	}
	m.openGraph()
	if view := stripANSI(m.graphView()); !strings.Contains(view, "graphing model · qwen2.5:7b") {
		t.Errorf("graph header does not show the chosen model:\n%s", view)
	}
}

// With a profile, the choice is recorded there and wins.
func TestGraphModelChoiceIsRecordedOnTheProfile(t *testing.T) {
	m := branchedModel(t)
	m.setGraphModel("qwen2.5:7b")

	if got := m.profiles.Entries["test"].GraphModel; got != "qwen2.5:7b" {
		t.Errorf("profile graphing model = %q, want the choice recorded", got)
	}
	if got := m.graphModelName(); got != "qwen2.5:7b" {
		t.Errorf("graphing model = %q, want the profile's", got)
	}
}
