package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/justin06lee/alpaca/internal/models"
	"github.com/justin06lee/alpaca/internal/ollama"
	"github.com/justin06lee/alpaca/internal/search"
)

// fakeEngine is a backend that keeps its own models.
type fakeEngine struct {
	installed  []string
	allowFiles bool
	failWith   error
	caps       map[string][]string
}

func (f *fakeEngine) Name() string                                { return "llama.cpp" }
func (f *fakeEngine) Location() string                            { return "/fake/llama-server" }
func (f *fakeEngine) Version(ctx context.Context) (string, error) { return "b1", nil }
func (f *fakeEngine) Models(ctx context.Context) ([]ollama.Model, error) {
	var out []ollama.Model
	for _, n := range f.installed {
		out = append(out, ollama.Model{Name: n})
	}
	return out, nil
}
func (f *fakeEngine) Capabilities(ctx context.Context, model string) ([]string, error) {
	return f.caps[model], nil
}
func (f *fakeEngine) Chat(ctx context.Context, req ollama.ChatRequest, on func(ollama.Chunk) error) error {
	return errors.New("not used")
}
func (f *fakeEngine) Embed(ctx context.Context, model string, in []string) ([][]float64, error) {
	return nil, errors.New("not used")
}
func (f *fakeEngine) Install(ctx context.Context, ref string, allowFiles bool, progress func(models.Progress)) (*models.Model, error) {
	f.allowFiles = allowFiles
	if f.failWith != nil {
		return nil, f.failWith
	}
	progress(models.Progress{Status: "downloading", File: "m.gguf", Completed: 5, Total: 10})
	progress(models.Progress{Status: "downloading", File: "m.gguf", Completed: 10, Total: 10})
	f.installed = append(f.installed, ref+":latest")
	return &models.Model{Name: ref + ":latest", Size: 10, Kind: models.KindChat, Quantization: "Q4_K_M"}, nil
}
func (f *fakeEngine) Remove(ctx context.Context, name string) error {
	for i, n := range f.installed {
		if n == name {
			f.installed = append(f.installed[:i], f.installed[i+1:]...)
			return nil
		}
	}
	return &notFound{name}
}

type notFound struct{ name string }

func (e *notFound) Error() string         { return "model " + e.name + " is not installed" }
func (e *notFound) StatusCode() int       { return 404 }
func (e *notFound) ClientMessage() string { return e.Error() }

func engineGateway(t *testing.T, b Backend) string {
	t.Helper()
	s := New(Options{Backend: b, APIKey: testKey, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestPullStreamsProgressThenTheModel(t *testing.T) {
	eng := &fakeEngine{caps: map[string][]string{}}
	base := engineGateway(t, eng)

	resp := do(t, http.MethodPost, base+"/api/pull", testKey, `{"model":"llama3.2"}`)
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/x-ndjson" {
		t.Fatalf("status %d, type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	var lines []map[string]any
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		var ev map[string]any
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			t.Fatalf("bad line %q", sc.Text())
		}
		lines = append(lines, ev)
	}
	if len(lines) != 3 || lines[0]["status"] != "downloading" || lines[0]["completed"].(float64) != 5 {
		t.Fatalf("lines = %v", lines)
	}
	last := lines[2]
	if last["status"] != "success" || last["model"].(map[string]any)["name"] != "llama3.2:latest" {
		t.Fatalf("final line = %v", last)
	}
	if !eng.allowFiles {
		t.Error("a request from this machine was refused file installs")
	}
}

func TestPullReportsFailureInTheStream(t *testing.T) {
	base := engineGateway(t, &fakeEngine{failWith: errors.New("hf.co/x/y was not found on Hugging Face")})
	resp := do(t, http.MethodPost, base+"/api/pull", testKey, `{"model":"hf:x/y"}`)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), `"error":"hf.co/x/y was not found on Hugging Face"`) {
		t.Fatalf("body = %s", body)
	}
}

func TestPullNeedsTheKeyAndAModel(t *testing.T) {
	base := engineGateway(t, &fakeEngine{})
	if resp := do(t, http.MethodPost, base+"/api/pull", "wrong", `{"model":"x"}`); resp.StatusCode != 401 {
		t.Errorf("wrong key: status %d", resp.StatusCode)
	}
	if resp := do(t, http.MethodPost, base+"/api/pull", testKey, `{"model":" "}`); resp.StatusCode != 400 {
		t.Errorf("no model: status %d", resp.StatusCode)
	}
}

func TestRemove(t *testing.T) {
	eng := &fakeEngine{installed: []string{"a:latest"}}
	base := engineGateway(t, eng)
	if resp := do(t, http.MethodPost, base+"/api/remove", testKey, `{"model":"a:latest"}`); resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if len(eng.installed) != 0 {
		t.Fatal("not removed")
	}
	if resp := do(t, http.MethodPost, base+"/api/remove", testKey, `{"model":"a:latest"}`); resp.StatusCode != 404 {
		t.Fatalf("second remove: status %d", resp.StatusCode)
	}
}

func TestInstallsNeedAnInstallingBackend(t *testing.T) {
	client, err := ollama.New("http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	base := engineGateway(t, client)
	for _, path := range []string{"/api/pull", "/api/remove"} {
		resp := do(t, http.MethodPost, base+path, testKey, `{"model":"x"}`)
		if resp.StatusCode != http.StatusNotImplemented {
			t.Errorf("%s: status %d", path, resp.StatusCode)
		}
	}
}

func TestInfoDescribesTheBackend(t *testing.T) {
	base := engineGateway(t, &fakeEngine{installed: []string{"a", "b"}})
	resp := do(t, http.MethodGet, base+"/api/info", testKey, "")
	var info struct {
		Models  int            `json:"models"`
		Backend map[string]any `json:"backend"`
		Ollama  map[string]any `json:"ollama"`
	}
	json.NewDecoder(resp.Body).Decode(&info)
	if info.Models != 2 || info.Backend["name"] != "llama.cpp" || info.Backend["version"] != "b1" || info.Backend["installs"] != true {
		t.Fatalf("info = %+v", info)
	}
	if info.Ollama != nil {
		t.Errorf("an engine server claimed to be ollama: %v", info.Ollama)
	}
}

func TestInstallForgetsCachedCapabilities(t *testing.T) {
	eng := &fakeEngine{caps: map[string][]string{"m": nil}}
	s := New(Options{Backend: eng, APIKey: testKey, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if s.modelSupportsTools(context.Background(), "m") {
		t.Fatal("tools before reinstall")
	}
	eng.caps["m"] = []string{"completion", "tools"}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	resp := do(t, http.MethodPost, srv.URL+"/api/pull", testKey, `{"model":"m"}`)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if !s.modelSupportsTools(context.Background(), "m") {
		t.Fatal("a stale capability survived the reinstall")
	}
}

func TestFromLoopback(t *testing.T) {
	cases := map[string]bool{
		"127.0.0.1:5000":    true,
		"[::1]:5000":        true,
		"192.168.1.20:5000": false,
		"[fd00::1]:5000":    false,
		"not an address":    false,
	}
	for addr, want := range cases {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.RemoteAddr = addr
		if got := fromLoopback(r); got != want {
			t.Errorf("%s: %v, want %v", addr, got, want)
		}
	}
}

// effortEngine records what it was asked for.
type effortEngine struct {
	fakeEngine
	got ollama.ChatRequest
}

func (e *effortEngine) Chat(ctx context.Context, req ollama.ChatRequest, on func(ollama.Chunk) error) error {
	e.got = req
	return on(ollama.Chunk{Done: true})
}

func TestEffortAndToolChoiceReachTheBackend(t *testing.T) {
	eng := &effortEngine{fakeEngine: fakeEngine{caps: map[string][]string{"m": {"completion", "tools"}}}}
	s := New(Options{Backend: eng, APIKey: testKey, Search: stubProvider{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	do(t, http.MethodPost, srv.URL+"/v1/chat/completions", testKey,
		`{"model":"m","messages":[{"role":"user","content":"x"}],"reasoning_effort":"minimal"}`).Body.Close()
	if eng.got.Effort != "low" || len(eng.got.Tools) != 1 {
		t.Fatalf("effort %q, tools %d", eng.got.Effort, len(eng.got.Tools))
	}
	do(t, http.MethodPost, srv.URL+"/v1/chat/completions", testKey,
		`{"model":"m","messages":[{"role":"user","content":"x"}],"reasoning_effort":"none","tool_choice":"none"}`).Body.Close()
	if eng.got.Effort != "none" || len(eng.got.Tools) != 0 {
		t.Fatalf("effort %q, tools %d — tool_choice none must keep search out", eng.got.Effort, len(eng.got.Tools))
	}
	resp := do(t, http.MethodPost, srv.URL+"/v1/chat/completions", testKey,
		`{"model":"m","messages":[{"role":"user","content":"x"}],"reasoning_effort":"max"}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("unknown effort: status %d", resp.StatusCode)
	}
}

type stubProvider struct{}

func (stubProvider) Name() string { return "stub" }
func (stubProvider) Search(ctx context.Context, q string, n int) ([]search.Result, error) {
	return nil, nil
}
