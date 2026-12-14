package client

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/justin06lee/alpaca/internal/config"
	"github.com/justin06lee/alpaca/internal/ollama"
)

func stubOllama(t *testing.T, models []string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"version":"0.9.0"}`)
	})
	mux.HandleFunc("/api/tags", func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		b.WriteString(`{"models":[`)
		for i, name := range models {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `{"name":%q,"size":100,"details":{"family":"llama","parameter_size":"3B","quantization_level":"Q4_K_M"}}`, name)
		}
		b.WriteString(`]}`)
		fmt.Fprint(w, b.String())
	})
	mux.HandleFunc("/api/chat", func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		for _, tok := range []string{"hello ", "local"} {
			fmt.Fprintf(w, "{\"message\":{\"role\":\"assistant\",\"content\":%q},\"done\":false}\n", tok)
			if flusher != nil {
				flusher.Flush()
			}
		}
		fmt.Fprint(w, `{"message":{"content":""},"done":true,"done_reason":"stop","prompt_eval_count":2,"eval_count":2,"eval_duration":1000000}`+"\n")
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// daemonAt is a backend for the stub daemon at url.
func daemonAt(t *testing.T, url string) *ollama.Client {
	t.Helper()
	d, err := ollama.New(url)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func closedAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return "http://" + addr
}

func TestNewLocalStreamsAndPromotesTheDefault(t *testing.T) {
	srv := stubOllama(t, []string{"llama3.2:latest", "qwen2.5:7b"})
	stored := &config.Profile{ID: "local", Name: "local", APIKey: "stored-key", Local: true}

	c, stop, err := NewLocal(context.Background(), LocalOptions{
		Backend: daemonAt(t, srv.URL),
		Model:   "qwen2.5:7b",
		Version: "test",
		Profile: stored,
	})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	defer stop()

	if stored.APIKey != "stored-key" {
		t.Errorf("APIKey = %q, the ephemeral gateway key was written onto the saved profile", stored.APIKey)
	}
	if c.Route().Source != SourceLocal {
		t.Errorf("source = %q, want %q", c.Route().Source, SourceLocal)
	}
	if got := c.Route().Describe(); got != "this machine" {
		t.Errorf("Describe() = %q, want %q", got, "this machine")
	}

	models, err := c.Models(context.Background())
	if err != nil {
		t.Fatalf("Models: %v", err)
	}
	if len(models) != 2 || models[0].ID != "qwen2.5:7b" {
		t.Fatalf("models = %+v, want qwen2.5:7b promoted to the front", models)
	}

	var reply strings.Builder
	err = c.Chat(context.Background(), ChatRequest{
		Model:    "qwen2.5:7b",
		Messages: []Message{{Role: RoleUser, Content: "hi"}},
	}, func(ch Chunk) error {
		reply.WriteString(ch.Content)
		return nil
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if reply.String() != "hello local" {
		t.Errorf("reply = %q, want the daemon's tokens joined", reply.String())
	}
}

func TestNewLocalReportsAnUnreachableDaemon(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	addr := closedAddr(t)
	_, _, err := ProbeOllama(ctx, addr)
	if err == nil || !strings.Contains(err.Error(), "ollama serve") {
		t.Fatalf("ProbeOllama error = %v, want it to say how to start the daemon", err)
	}

}

// serve, chat, ask, and status all report a missing daemon through this one
// function, so its wording is the wording everywhere. Pinned exactly: it was
// moved here from a copy in `alpaca serve` and must not drift from it.
func TestUnreachableOllamaWording(t *testing.T) {
	got := UnreachableOllama("http://127.0.0.1:11434", errors.New("connection refused")).Error()
	want := "cannot reach ollama at http://127.0.0.1:11434.\n" +
		"  Start it with `ollama serve`, or point alpaca elsewhere with --ollama URL.\n" +
		"  (connection refused)"
	if got != want {
		t.Errorf("UnreachableOllama =\n%s\nwant\n%s", got, want)
	}
}

func TestRememberRouteSkipsTheLocalGateway(t *testing.T) {
	t.Setenv("ALPACA_HOME", t.TempDir())
	srv := stubOllama(t, []string{"llama3.2:latest"})

	profiles, err := config.LoadProfiles()
	if err != nil {
		t.Fatalf("LoadProfiles: %v", err)
	}
	profiles.Add(&config.Profile{
		ID: "local", Name: "local", Local: true, LastGood: "keep-me:1",
	})
	if err := profiles.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}

	c, stop, err := NewLocal(context.Background(), LocalOptions{
		Backend: daemonAt(t, srv.URL),
		Profile: profiles.Entries["local"],
	})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	defer stop()

	if err := c.RememberRoute(profiles); err != nil {
		t.Fatalf("RememberRoute: %v", err)
	}
	reloaded, err := config.LoadProfiles()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := reloaded.Entries["local"].LastGood; got != "keep-me:1" {
		t.Errorf("LastGood = %q, a local gateway must not persist its ephemeral port", got)
	}
}

func TestNewLocalStopClosesTheGateway(t *testing.T) {
	srv := stubOllama(t, []string{"llama3.2:latest"})
	closed := 0
	c, stop, err := NewLocal(context.Background(), LocalOptions{
		Backend: daemonAt(t, srv.URL),
		Close:   func() { closed++ },
	})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	stop()
	stop() // once is enough, and a second call must not panic
	if closed != 1 {
		t.Errorf("the backend was closed %d times, want once", closed)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := c.Models(ctx); err == nil {
		t.Fatal("Models succeeded after the gateway was shut down")
	}
}

func TestNewLocalClosesTheBackendOnFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	closed := 0
	c, stop, err := NewLocal(ctx, LocalOptions{
		Backend: daemonAt(t, closedAddr(t)),
		Close:   func() { closed++ },
	})
	if err == nil {
		stop()
		t.Fatal("NewLocal succeeded with a cancelled context")
	}
	if c != nil || stop != nil {
		t.Fatal("failure left a client or a running gateway behind")
	}
	if closed != 1 {
		t.Errorf("the backend was closed %d times on failure, want once", closed)
	}
}
