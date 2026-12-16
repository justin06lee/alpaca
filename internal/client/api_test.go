package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/justin06lee/alpaca/internal/config"
)

// connectTo builds a client pointed at a fake gateway.
func connectTo(t *testing.T, extra http.HandlerFunc) *Client {
	t.Helper()
	srv := fakeGateway(t, "server-1", extra)
	prof := &config.Profile{
		ID:     "server-1",
		Name:   "test",
		APIKey: testKey,
		LAN:    []string{hostPort(srv.URL)},
	}
	c, err := Connect(context.Background(), prof, Options{SkipDiscovery: true})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	return c
}

func TestChatAssemblesStream(t *testing.T) {
	c := connectTo(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+testKey {
			t.Errorf("Authorization = %q, want the profile key", got)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hel\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"lo\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],"+
			"\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2,\"total_tokens\":7}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	})

	var text strings.Builder
	var finish string
	var usage *Usage
	var sawDone bool

	err := c.Chat(context.Background(), ChatRequest{
		Model:    "m",
		Messages: []Message{{Role: RoleUser, Content: "hi"}},
	}, func(ch Chunk) error {
		text.WriteString(ch.Content)
		if ch.FinishReason != "" {
			finish = ch.FinishReason
		}
		if ch.Usage != nil {
			usage = ch.Usage
		}
		if ch.Done {
			sawDone = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}

	if text.String() != "Hello" {
		t.Errorf("content = %q, want %q", text.String(), "Hello")
	}
	if finish != "stop" {
		t.Errorf("finish_reason = %q, want stop", finish)
	}
	if usage == nil || usage.TotalTokens != 7 {
		t.Errorf("usage = %+v, want 7 total tokens", usage)
	}
	if !sawDone {
		t.Error("callback never received a Done chunk")
	}
}

// The gateway reports a post-headers failure as an error frame in the stream.
func TestChatSurfacesStreamErrorFrame(t *testing.T) {
	c := connectTo(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"error\":{\"message\":\"gpu ran out of memory\"}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	})

	err := c.Chat(context.Background(), ChatRequest{Model: "m"}, func(Chunk) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "gpu ran out of memory") {
		t.Fatalf("Chat error = %v, want the server's message", err)
	}
}

// A dropped connection must not look like a complete answer.
func TestChatDetectsTruncatedStream(t *testing.T) {
	c := connectTo(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"half a sen\"}}]}\n\n")
		// No [DONE]: the connection simply ends.
	})

	err := c.Chat(context.Background(), ChatRequest{Model: "m"}, func(Chunk) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "closed before the reply finished") {
		t.Fatalf("Chat error = %v, want a truncation error", err)
	}
}

func TestChatPropagatesCallbackError(t *testing.T) {
	c := connectTo(t, func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 50; i++ {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"%d\"}}]}\n\n", i)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	})

	stop := errors.New("user pressed escape")
	err := c.Chat(context.Background(), ChatRequest{Model: "m"}, func(Chunk) error { return stop })
	if !errors.Is(err, stop) {
		t.Fatalf("Chat error = %v, want the callback's error", err)
	}
}

func TestChatCancellation(t *testing.T) {
	c := connectTo(t, func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		for i := 0; i < 1000; i++ {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"%d \"}}]}\n\n", i)
			if flusher != nil {
				flusher.Flush()
			}
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	err := c.Chat(ctx, ChatRequest{Model: "m"}, func(Chunk) error {
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Chat error = %v, want context.Canceled", err)
	}
}

// An expired key is a common real failure; the message must say what to do.
func TestUnauthorizedExplainsHowToRecover(t *testing.T) {
	c := connectTo(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"message":"missing or invalid API key","type":"authentication_error"}}`)
	})

	_, err := c.Models(context.Background())
	if err == nil {
		t.Fatal("Models succeeded against a 401")
	}
	if !strings.Contains(err.Error(), "re-link") {
		t.Errorf("error = %v, want it to suggest re-linking", err)
	}
}

func TestModelsDecodesMetadata(t *testing.T) {
	c := connectTo(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"object":"list","data":[
			{"id":"llama3.2:latest","size":2019393189,"parameter_size":"3.2B","quantization":"Q4_K_M","family":"llama"}]}`)
	})

	models, err := c.Models(context.Background())
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if len(models) != 1 || models[0].ID != "llama3.2:latest" {
		t.Fatalf("models = %+v", models)
	}
	if models[0].ParameterSize != "3.2B" || models[0].Family != "llama" {
		t.Errorf("metadata lost: %+v", models[0])
	}
}

func TestInfoDecodes(t *testing.T) {
	c := connectTo(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"id":"server-1","name":"workshop","version":"1.0","models":3,
			"ollama":{"version":"0.32.5","url":"http://127.0.0.1:11434"}}`)
	})

	info, err := c.Info(context.Background())
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.Name != "workshop" || info.Models != 3 || info.Ollama.Version != "0.32.5" {
		t.Errorf("info = %+v", info)
	}
}

func TestRouteDescribeIsReadable(t *testing.T) {
	r := Route{Endpoint: "192.168.1.20:8080", Source: SourceMDNS, Latency: 1234567}
	got := r.Describe()
	for _, want := range []string{"192.168.1.20:8080", "mdns", "http"} {
		if !strings.Contains(got, want) {
			t.Errorf("Describe() = %q, missing %q", got, want)
		}
	}

	secure := Route{Endpoint: "203.0.113.9:8080", Source: SourcePublic, TLS: true}
	if !strings.Contains(secure.Describe(), "tls") {
		t.Errorf("Describe() = %q, want it to mention tls", secure.Describe())
	}
}

// collectSSE runs parseSSE over a literal stream and returns the content it
// produced alongside the error.
func collectSSE(stream string) (string, error) {
	var text strings.Builder
	err := parseSSE(context.Background(), strings.NewReader(stream), func(ch Chunk) error {
		text.WriteString(ch.Content)
		return nil
	})
	return text.String(), err
}

// Each frame is decoded once, and the outcome for every shape of frame is
// pinned here: an error frame ends the stream with the server's message, and a
// frame that does not parse is unreadable.
//
// An "error" member is a failure whatever its shape. Only the gateway's own
// {"message": …} used to count; a bare string or an object without a usable
// message was skipped, and with [DONE] right behind it the failed reply came
// back as a complete one.
func TestParseSSEFrameOutcomes(t *testing.T) {
	const content = `data: {"choices":[{"delta":{"content":"ok"}}]}` + "\n\n"
	const done = "data: [DONE]\n\n"

	cases := []struct {
		name    string
		frame   string
		wantErr string // the whole message, or a prefix ending in "…"; empty means the stream completes
	}{
		{"error frame", `{"error":{"message":"gpu ran out of memory"}}`, "server: gpu ran out of memory"},
		{"error frame with other members", `{"error":{"message":"boom","type":"x"},"choices":[]}`, "server: boom"},
		{"error beside a malformed member", `{"error":{"message":"boom"},"choices":"oops"}`, "server: boom"},
		{"error after a malformed member", `{"choices":"oops","error":{"message":"boom"}}`, "server: boom"},
		{"error is a string", `{"error":"boom"}`, "server: boom"},
		{"error beside content", `{"error":"boom","choices":[{"delta":{"content":"more"}}]}`, "server: boom"},
		{"error message is not a string", `{"error":{"message":7}}`, `server reported an error: {"message":7}`},
		{"error has no message", `{"error":{"code":"overloaded","status":529}}`,
			`server reported an error: {"code":"overloaded","status":529}`},
		{"error message is empty", `{"error":{"message":""}}`, `server reported an error: {"message":""}`},
		{"error is an empty object", `{"error":{}}`, "server reported an error: {}"},
		{"error is an empty string", `{"error":""}`, `server reported an error: ""`},
		{"error is a boolean", `{"error":true}`, "server reported an error: true"},
		{"error is an array", `{"error":[ "a",  "b" ]}`, `server reported an error: ["a","b"]`},
		{"not json", `{"choices":[`, "unreadable stream frame…"},
		{"wrong shape", `{"choices":"oops"}`, "unreadable stream frame…"},
		{"null error", `{"error":null,"choices":[{"delta":{"content":"ok"}}]}`, ""},
	}
	for _, tc := range cases {
		text, err := collectSSE(content + "data: " + tc.frame + "\n\n" + done)
		if tc.wantErr == "" {
			if err != nil {
				t.Errorf("%s: error = %v, want the stream to complete", tc.name, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: the stream completed, so a failed reply would read as a whole one", tc.name)
			continue
		}
		if prefix, isPrefix := strings.CutSuffix(tc.wantErr, "…"); isPrefix {
			if !strings.HasPrefix(err.Error(), prefix) {
				t.Errorf("%s: error = %q, want it to start %q", tc.name, err, prefix)
			}
		} else if err.Error() != tc.wantErr {
			t.Errorf("%s: error = %q, want %q", tc.name, err, tc.wantErr)
		}
		if text != "ok" {
			t.Errorf("%s: content = %q, want only what came before the bad frame", tc.name, text)
		}
	}
}

// An error with no message to quote is shown as sent, but the server does not
// get to choose how much of the terminal that takes.
func TestStreamFailureClipsWhatItCannotRead(t *testing.T) {
	for _, pad := range []string{strings.Repeat("x", 500), strings.Repeat("é", 500), "x" + strings.Repeat("🦙", 200)} {
		err := streamFailure(json.RawMessage(`{"detail":"` + pad + `"}`))
		if err == nil {
			t.Fatal("an error object was not treated as a failure")
		}
		msg := err.Error()
		if len(msg) > 200 {
			t.Errorf("message is %d bytes, want it clipped: %q", len(msg), msg)
		}
		if !utf8.ValidString(msg) || !strings.HasSuffix(msg, "…") {
			t.Errorf("message was not cut cleanly: %q", msg)
		}
		if !strings.HasPrefix(msg, `server reported an error: {"detail":"`) {
			t.Errorf("message = %q, want the start of what was sent", msg)
		}
	}

	if err := streamFailure(nil); err != nil {
		t.Errorf("no error member: %v", err)
	}
	if err := streamFailure(json.RawMessage(" null ")); err != nil {
		t.Errorf("a null error member: %v", err)
	}
}

// SSE makes the space after "data:" optional, and not every OpenAI-compatible
// server or proxy in front of one sends it. Requiring it dropped every frame,
// terminator included, so a complete reply was reported as a dropped connection.
func TestParseSSEAcceptsDataWithoutASpace(t *testing.T) {
	stream := `data:{"choices":[{"delta":{"content":"Hel"}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"content":"lo"}}]}` + "\n\n" +
		": a comment, which is still ignored\n\n" +
		"event: ping\n\n" +
		"data:[DONE]\n\n"

	text, err := collectSSE(stream)
	if err != nil {
		t.Fatalf("parseSSE: %v", err)
	}
	if text != "Hello" {
		t.Errorf("content = %q, want %q", text, "Hello")
	}

	_, err = collectSSE(`data:{"error":{"message":"boom"}}` + "\n\ndata:[DONE]\n\n")
	if err == nil || !strings.Contains(err.Error(), "server: boom") {
		t.Errorf("error = %v, want the error frame surfaced without the space too", err)
	}
}

func TestHumanBytes(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{0, "-"}, // a size the server did not report
		{-1, "-"},
		{1, "1 B"},
		{512, "512 B"},
		{999, "999 B"},
		{1000, "1.0 kB"},
		{1500, "1.5 kB"},
		{999_999, "1000.0 kB"},
		{1_000_000, "1.0 MB"},
		{2_019_393_189, "2.0 GB"},
		{4_683_087_519, "4.7 GB"},
		{1_000_000_000_000, "1.0 TB"},
		{5_000_000_000_000_000, "5000.0 TB"}, // TB is the largest unit
	}
	for _, tc := range cases {
		if got := HumanBytes(tc.in); got != tc.want {
			t.Errorf("HumanBytes(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// Tool calls stream in fragments keyed by index; the parser hands them over
// whole, on one chunk ahead of Done.
func TestParseSSEAssemblesToolCalls(t *testing.T) {
	stream := `data: {"choices":[{"delta":{"content":"Looking."}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"read_file","arguments":"{\"pa"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"th\":\"x\"}"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":1,"id":"b","function":{"name":"list_files","arguments":""}}]}}]}

data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}

data: [DONE]

`
	var calls []ToolCall
	finish := ""
	err := parseSSE(context.Background(), strings.NewReader(stream), func(ch Chunk) error {
		if len(ch.ToolCalls) > 0 {
			calls = ch.ToolCalls
		}
		if ch.FinishReason != "" {
			finish = ch.FinishReason
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if finish != "tool_calls" || len(calls) != 2 {
		t.Fatalf("finish %q, calls %+v", finish, calls)
	}
	if calls[0].ID != "a" || calls[0].Function.Name != "read_file" || calls[0].Function.Arguments != `{"path":"x"}` {
		t.Errorf("first call = %+v", calls[0])
	}
	if calls[1].Function.Arguments != "{}" {
		t.Errorf("empty arguments = %q, want {}", calls[1].Function.Arguments)
	}
}

func TestInstallSearchReportsProgressThenSuccess(t *testing.T) {
	c := connectTo(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/search/install" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		fmt.Fprint(w, `{"status":"fetching Python 3.13"}`+"\n"+`{"status":"installing SearXNG","file":"12s"}`+"\n"+`{"status":"success"}`+"\n")
	})
	var seen []string
	if err := c.InstallSearch(context.Background(), func(p PullProgress) { seen = append(seen, p.Status) }); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen[0] != "fetching Python 3.13" {
		t.Errorf("progress = %v", seen)
	}

	failing := connectTo(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"status":"downloading"}`+"\n"+`{"error":"no network"}`+"\n")
	})
	if err := failing.InstallSearch(context.Background(), nil); err == nil || err.Error() != "no network" {
		t.Errorf("err = %v", err)
	}
}
