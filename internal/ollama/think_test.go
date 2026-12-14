package ollama

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// filterFragments runs a reply through the filter in the given fragments and
// returns the answer text it let through.
func filterFragments(fragments ...string) string {
	var f ThinkFilter
	var out strings.Builder
	for _, fragment := range fragments {
		out.WriteString(f.Feed(fragment))
	}
	out.WriteString(f.Flush())
	return out.String()
}

var thinkCases = []struct {
	name  string
	reply string
	want  string
}{
	{"no reasoning", "Hello, world", "Hello, world"},
	{"the reported leak", "<think>\nWe need answer to \"yo\". Let's craft.\n</think>\n\nHey! 👋 What can I help you with today?",
		"Hey! 👋 What can I help you with today?"},
	{"empty block, as with thinking switched off", "<think>\n\n</think>\n\nYo!", "Yo!"},
	{"whitespace before the block", "\n  <think>plan</think>answer", "answer"},
	{"no gap after the block", "<think>plan</think>answer", "answer"},
	{"multi-byte reasoning and answer", "<think>考えます…</think>\nこんにちは", "こんにちは"},
	{"a lone angle bracket inside the reasoning", "<think>if a < b then</think>ok", "ok"},
	{"a second block is the model writing about tags", "<think>a</think>Use <think>like this</think> in a prompt.",
		"Use <think>like this</think> in a prompt."},
	{"a tag that does not open the reply is left alone", "The <think> tag wraps reasoning.", "The <think> tag wraps reasoning."},
	{"leading whitespace is kept when there is no block", "\n\nHello", "\n\nHello"},
	{"something that only resembles the tag", "<thinking about it> hmm", "<thinking about it> hmm"},
	{"a reply that is only the start of a tag", "<thi", "<thi"},
	{"a reply that is only a bracket", "<", "<"},
	{"markup that is not the tag", "<b>bold</b>", "<b>bold</b>"},
	{"reasoning that never closes", "<think>still going when the tokens ran out", ""},
	{"a block and nothing after it", "<think>plan</think>\n\n", ""},
	{"empty reply", "", ""},
	{"whitespace only", "  \n", "  \n"},
}

func TestThinkFilterOnAWholeReply(t *testing.T) {
	for _, tc := range thinkCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := filterFragments(tc.reply); got != tc.want {
				t.Errorf("answer = %q, want %q", got, tc.want)
			}
		})
	}
}

// A reply arrives in fragments the model's tokenizer chose, and a tag can be
// cut between any two bytes. The answer must not depend on where.
func TestThinkFilterIsTheSameHoweverTheReplyIsCut(t *testing.T) {
	for _, tc := range thinkCases {
		t.Run(tc.name, func(t *testing.T) {
			// Every way of cutting the reply in two.
			for cut := 0; cut <= len(tc.reply); cut++ {
				if got := filterFragments(tc.reply[:cut], tc.reply[cut:]); got != tc.want {
					t.Fatalf("cut at %d: answer = %q, want %q", cut, got, tc.want)
				}
			}
			// And one byte at a time, the worst a stream can do.
			fragments := make([]string, len(tc.reply))
			for i := 0; i < len(tc.reply); i++ {
				fragments[i] = tc.reply[i : i+1]
			}
			if got := filterFragments(fragments...); got != tc.want {
				t.Errorf("byte by byte: answer = %q, want %q", got, tc.want)
			}
		})
	}
}

// Nothing already handed on may be taken back, so answer text must never be
// held once the block is behind it: each token shows up as it arrives.
func TestThinkFilterDoesNotDelayTheAnswer(t *testing.T) {
	var f ThinkFilter
	if got := f.Feed("<think>plan</think>\n\n"); got != "" {
		t.Fatalf("reasoning let through: %q", got)
	}
	for _, token := range []string{"Hey", "!", " <", "b>"} {
		if got := f.Feed(token); got != token {
			t.Errorf("feed(%q) = %q, want it passed straight through", token, got)
		}
	}
}

// streamOf builds a fake daemon that sends each fragment as its own frame.
func streamOf(t *testing.T, fragments ...string) *Client {
	t.Helper()
	return newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		for _, fragment := range fragments {
			content, _ := json.Marshal(fragment)
			w.Write([]byte(`{"message":{"role":"assistant","content":` + string(content) + `},"done":false}` + "\n"))
		}
		w.Write([]byte(`{"message":{"role":"assistant","content":""},"done":true,"done_reason":"stop",` +
			`"prompt_eval_count":4,"eval_count":9}` + "\n"))
	})
}

func TestChatKeepsInlineReasoningOutOfTheReply(t *testing.T) {
	c := streamOf(t, "<th", "ink>\nWe need answer to \"yo\".", " Let's craft.\n</thi", "nk>\n\n", "Hey! ", "👋")

	var chunks []Chunk
	err := c.Chat(context.Background(), ChatRequest{Model: "m"}, func(ch Chunk) error {
		chunks = append(chunks, ch)
		return nil
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}

	var got strings.Builder
	for _, ch := range chunks {
		got.WriteString(ch.Content)
	}
	if got.String() != "Hey! 👋" {
		t.Errorf("reply = %q, want only the answer", got.String())
	}
	final := chunks[len(chunks)-1]
	if !final.Done || final.Reason != "stop" || final.Stats.EvalTokens != 9 {
		t.Errorf("final chunk = %+v, want the daemon's done frame intact", final)
	}
}

// Text held back as a possible tag is still owed to the caller when the reply
// ends, and it has to arrive before the final frame: consumers read that one
// for its counters and ignore its content.
func TestChatDeliversHeldTextBeforeTheFinalFrame(t *testing.T) {
	c := streamOf(t, "<")

	var chunks []Chunk
	err := c.Chat(context.Background(), ChatRequest{Model: "m"}, func(ch Chunk) error {
		chunks = append(chunks, ch)
		return nil
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if len(chunks) < 2 {
		t.Fatalf("got %d chunks, want the held text and then the final frame", len(chunks))
	}
	held, final := chunks[len(chunks)-2], chunks[len(chunks)-1]
	if held.Content != "<" || held.Done {
		t.Errorf("chunk before the final one = %+v, want the held text on its own", held)
	}
	if !final.Done || final.Content != "" {
		t.Errorf("final chunk = %+v, want done with no content", final)
	}
}
