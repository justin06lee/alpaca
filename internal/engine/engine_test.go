package engine

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/justin06lee/alpaca/internal/gguf/gguftest"
	"github.com/justin06lee/alpaca/internal/models"
	"github.com/justin06lee/alpaca/internal/ollama"
	"github.com/justin06lee/alpaca/internal/settings"
)

// The test binary doubles as a fake llama-server: the manager runs it with
// llama-server's flags and ALPACA_FAKE_ENGINE set.
func TestMain(m *testing.M) {
	if os.Getenv("ALPACA_FAKE_ENGINE") == "1" {
		fakeServer(os.Args[1:])
		return
	}
	os.Exit(m.Run())
}

func flagValue(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func hasFlag(args []string, name string) bool {
	for _, a := range args {
		if a == name {
			return true
		}
	}
	return false
}

func fakeServer(args []string) {
	if len(args) > 0 && args[0] == "--version" {
		fmt.Fprintln(os.Stderr, "version: 1.1.1-dev (build 12977, commit 1579b0254)")
		os.Exit(0)
	}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "LLAMA_ARG_") || strings.HasPrefix(kv, "HF_") {
			fmt.Fprintln(os.Stderr, "E leaked environment: "+kv)
			os.Exit(3)
		}
	}
	model := flagValue(args, "--model")
	if strings.Contains(model, "broken") {
		fmt.Fprintln(os.Stderr, "0.00.001 I srv  load_model: loading model")
		fmt.Fprintln(os.Stderr, "0.00.002 E llama_model_load: error loading model: unknown model architecture: 'mystery'")
		os.Exit(1)
	}
	for _, required := range []string{"--offline", "--no-webui"} {
		if !hasFlag(args, required) {
			fmt.Fprintln(os.Stderr, "E missing "+required)
			os.Exit(4)
		}
	}
	key := os.Getenv("LLAMA_API_KEY")
	alias := flagValue(args, "--alias")
	embeddings := hasFlag(args, "--embeddings")
	readyAt := time.Now().Add(300 * time.Millisecond)

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if time.Now().Before(readyAt) {
			http.Error(w, `{"error":{"code":503,"message":"Loading model"}}`, http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(`{"status":"ok"}`))
	})
	authed := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if key == "" || r.Header.Get("Authorization") != "Bearer "+key {
				http.Error(w, `{"error":{"code":401,"message":"Invalid API Key"}}`, http.StatusUnauthorized)
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("/v1/chat/completions", authed(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model       string           `json:"model"`
			Messages    []map[string]any `json:"messages"`
			Tools       []any            `json:"tools"`
			Temperature *float64         `json:"temperature"`
			MinP        *float64         `json:"min_p"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		if embeddings {
			http.Error(w, `{"error":{"code":501,"message":"This server does not support completions."}}`, http.StatusNotImplemented)
			return
		}
		if req.Model != alias {
			http.Error(w, `{"error":{"code":400,"message":"wrong model"}}`, 400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(v string) {
			fmt.Fprintf(w, "data: %s\n\n", v)
			w.(http.Flusher).Flush()
		}
		send(`{"choices":[{"index":0,"delta":{"role":"assistant","content":null}}]}`)
		send(`{"choices":[{"index":0,"delta":{"reasoning_content":"thinking hard"}}]}`)
		last := req.Messages[len(req.Messages)-1]
		if len(req.Tools) > 0 && last["role"] == "user" {
			send(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"abc","type":"function","function":{"name":"web_search","arguments":"{\"que"}}]}}]}`)
			send(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"ry\":\"go\"}"}}]}}]}`)
			send(`{"choices":[{"index":0,"finish_reason":"tool_calls","delta":{}}]}`)
		} else {
			reply := fmt.Sprintf("roles=%d", len(req.Messages))
			if req.Temperature != nil {
				reply += fmt.Sprintf(" temp=%.1f", *req.Temperature)
			}
			if req.MinP != nil {
				reply += fmt.Sprintf(" min_p=%.2f", *req.MinP)
			}
			if ctx := flagValue(args, "--ctx-size"); ctx != "8192" {
				reply += " ctx=" + ctx
			}
			if v := flagValue(args, "--cache-type-k"); v != "" {
				reply += " ctk=" + v
			}
			if last["role"] == "tool" {
				reply += " tool_call_id=" + fmt.Sprint(last["tool_call_id"])
			}
			for _, tok := range []string{"<think>inline</think>", "hello ", reply} {
				b, _ := json.Marshal(tok)
				send(`{"choices":[{"index":0,"delta":{"content":` + string(b) + `}}]}`)
			}
			send(`{"choices":[{"index":0,"finish_reason":"stop","delta":{}}]}`)
		}
		send(`{"choices":[],"usage":{"prompt_tokens":7,"completion_tokens":3},"timings":{"prompt_ms":10,"predicted_ms":30,"predicted_n":3}}`)
		send(`[DONE]`)
	}))
	mux.HandleFunc("/v1/embeddings", authed(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input []string `json:"input"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		var data []map[string]any
		for i := len(req.Input) - 1; i >= 0; i-- {
			data = append(data, map[string]any{"index": i, "embedding": []float64{float64(i), 1}})
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	srv := &http.Server{Addr: flagValue(args, "--host") + ":" + flagValue(args, "--port"), Handler: mux}
	fmt.Fprintln(os.Stderr, "I srv  server_on_li: listening")
	if err := srv.ListenAndServe(); err != nil {
		fmt.Fprintln(os.Stderr, "E "+err.Error())
		os.Exit(2)
	}
}

// newManager builds a manager over a store holding a chat model, an
// embedding model, and a model whose load fails.
func newManager(t *testing.T, keepAlive time.Duration) *Manager {
	t.Helper()
	t.Setenv("ALPACA_FAKE_ENGINE", "1")
	t.Setenv("LLAMA_ARG_TOOLS", "all")
	t.Setenv("HF_TOKEN", "hf_secret")
	store, err := models.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	install := func(file string, data []byte) {
		path := filepath.Join(src, file)
		gguftest.WriteFile(t, path, data)
		if _, err := store.Install(context.Background(), path, models.InstallOptions{AllowFiles: true}); err != nil {
			t.Fatal(err)
		}
	}
	install("chat.gguf", gguftest.Chat("qwen3"))
	install("other.gguf", gguftest.Chat("llama"))
	install("embed.gguf", gguftest.Embedding())
	install("broken.gguf", gguftest.Chat("mystery"))

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m := New(Options{Binary: exe, Store: store, KeepAlive: keepAlive})
	t.Cleanup(m.Close)
	return m
}

func collect(t *testing.T, m *Manager, req ollama.ChatRequest) (text string, calls []ollama.ToolCall, final ollama.Chunk) {
	t.Helper()
	var b strings.Builder
	err := m.Chat(context.Background(), req, func(ch ollama.Chunk) error {
		b.WriteString(ch.Content)
		calls = append(calls, ch.ToolCalls...)
		if ch.Done {
			final = ch
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	return b.String(), calls, final
}

func TestChatStreamsTheAnswerOnly(t *testing.T) {
	m := newManager(t, time.Minute)
	text, calls, final := collect(t, m, ollama.ChatRequest{
		Model:    "chat",
		Messages: []ollama.Message{{Role: "user", Content: "hi"}},
	})
	if text != "hello roles=1" {
		t.Errorf("text = %q", text)
	}
	if len(calls) != 0 {
		t.Errorf("calls = %+v", calls)
	}
	if !final.Done || final.Reason != "stop" || final.Stats.PromptTokens != 7 || final.Stats.EvalTokens != 3 {
		t.Errorf("final = %+v", final)
	}
	if final.Stats.LoadDuration <= 0 || final.Stats.EvalDuration != 30*time.Millisecond {
		t.Errorf("stats = %+v", final.Stats)
	}
	if loaded := m.Loaded(); len(loaded) != 1 || loaded[0] != "chat" {
		t.Errorf("loaded = %v", loaded)
	}

	// A second request reuses the loaded model.
	_, _, final = collect(t, m, ollama.ChatRequest{Model: "chat", Messages: []ollama.Message{{Role: "user", Content: "again"}}})
	if final.Stats.LoadDuration != 0 {
		t.Errorf("a loaded model was reloaded: %v", final.Stats.LoadDuration)
	}
}

func TestChatAppliesModelDefaultsAndSystemPrompt(t *testing.T) {
	m := newManager(t, time.Minute)
	mod, _ := m.Store().Get("chat")
	temp := 0.3
	req, err := translate(ollama.ChatRequest{Model: "chat", Messages: []ollama.Message{{Role: "user", Content: "x"}}},
		withParams(mod, models.Params{Temperature: &temp, System: "be brief", Stop: []string{"<|im_end|>"}}), nil)
	if err != nil {
		t.Fatal(err)
	}
	if req.Temperature == nil || *req.Temperature != 0.3 || len(req.Stop) != 1 {
		t.Errorf("defaults not applied: %+v", req)
	}
	if len(req.Messages) != 2 || req.Messages[0].Role != "system" || req.Messages[0].Content != "be brief" {
		t.Errorf("system prompt not prepended: %+v", req.Messages)
	}

	mine := 0.9
	req, _ = translate(ollama.ChatRequest{Model: "chat", Options: &ollama.Options{Temperature: &mine},
		Messages: []ollama.Message{{Role: "system", Content: "mine"}, {Role: "user", Content: "x"}}},
		withParams(mod, models.Params{Temperature: &temp, System: "be brief"}), nil)
	if *req.Temperature != 0.9 || len(req.Messages) != 2 || req.Messages[0].Content != "mine" {
		t.Errorf("request settings were overridden: %+v", req)
	}
}

func withParams(m *models.Model, p models.Params) *models.Model {
	c := *m
	c.Params = p
	return &c
}

func TestChatCollectsStreamedToolCalls(t *testing.T) {
	m := newManager(t, time.Minute)
	tool := ollama.Tool{Type: "function", Function: ollama.ToolFunction{Name: "web_search"}}
	_, calls, final := collect(t, m, ollama.ChatRequest{
		Model: "chat", Tools: []ollama.Tool{tool},
		Messages: []ollama.Message{{Role: "user", Content: "search go"}},
	})
	if len(calls) != 1 || calls[0].ID != "abc" || calls[0].Function.Name != "web_search" {
		t.Fatalf("calls = %+v", calls)
	}
	if q, ok := calls[0].Function.StringArg("query"); !ok || q != "go" {
		t.Errorf("arguments = %s", calls[0].Function.Arguments)
	}
	if final.Reason != "tool_calls" {
		t.Errorf("reason = %q", final.Reason)
	}

	// The tool's answer goes back tied to the call's id.
	text, _, _ := collect(t, m, ollama.ChatRequest{
		Model: "chat", Tools: []ollama.Tool{tool},
		Messages: []ollama.Message{
			{Role: "user", Content: "search go"},
			{Role: "assistant", ToolCalls: calls},
			{Role: "tool", Content: "results", ToolName: "web_search", ToolCallID: "abc"},
		},
	})
	if !strings.Contains(text, "tool_call_id=abc") {
		t.Errorf("text = %q", text)
	}
}

func TestUnknownModelIsNotFound(t *testing.T) {
	m := newManager(t, time.Minute)
	err := m.Chat(context.Background(), ollama.ChatRequest{Model: "nope", Messages: []ollama.Message{{Role: "user", Content: "x"}}},
		func(ollama.Chunk) error { return nil })
	var se *StatusError
	if !errors.As(err, &se) || se.Status != 404 || !strings.Contains(se.Message, "alpaca install nope") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadFailureQuotesTheEngine(t *testing.T) {
	m := newManager(t, time.Minute)
	err := m.Chat(context.Background(), ollama.ChatRequest{Model: "broken", Messages: []ollama.Message{{Role: "user", Content: "x"}}},
		func(ollama.Chunk) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "unknown model architecture: 'mystery'") {
		t.Fatalf("err = %v", err)
	}
	if len(m.Loaded()) != 0 {
		t.Errorf("a failed model stayed registered: %v", m.Loaded())
	}
}

func TestOneChatModelAtATime(t *testing.T) {
	m := newManager(t, time.Minute)
	collect(t, m, ollama.ChatRequest{Model: "chat", Messages: []ollama.Message{{Role: "user", Content: "x"}}})
	collect(t, m, ollama.ChatRequest{Model: "other", Messages: []ollama.Message{{Role: "user", Content: "x"}}})
	if _, err := m.Embed(context.Background(), "embed", []string{"a"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		loaded := strings.Join(sorted(m.Loaded()), ",")
		return loaded == "embed,other"
	})
}

func TestIdleModelsUnload(t *testing.T) {
	m := newManager(t, 150*time.Millisecond)
	collect(t, m, ollama.ChatRequest{Model: "chat", Messages: []ollama.Message{{Role: "user", Content: "x"}}})
	waitFor(t, func() bool { return len(m.Loaded()) == 0 })
}

func TestEmbed(t *testing.T) {
	m := newManager(t, time.Minute)
	vecs, err := m.Embed(context.Background(), "embed", []string{"a", "b", "c"})
	if err != nil {
		t.Fatal(err)
	}
	if len(vecs) != 3 || vecs[0][0] != 0 || vecs[2][0] != 2 {
		t.Fatalf("vectors out of order: %v", vecs)
	}
	if _, err := m.Embed(context.Background(), "chat", []string{"a"}); err == nil {
		t.Fatal("a chat model produced embeddings")
	}
	caps, _ := m.Capabilities(context.Background(), "embed")
	if len(caps) != 1 || caps[0] != "embedding" {
		t.Errorf("caps = %v", caps)
	}
	caps, _ = m.Capabilities(context.Background(), "chat")
	if strings.Join(caps, ",") != "completion,tools" {
		t.Errorf("caps = %v", caps)
	}
}

func TestRemoveUnloadsFirst(t *testing.T) {
	m := newManager(t, time.Minute)
	collect(t, m, ollama.ChatRequest{Model: "chat", Messages: []ollama.Message{{Role: "user", Content: "x"}}})
	if err := m.Remove(context.Background(), "chat"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(m.Loaded()) == 0 })
	if list, _ := m.Models(context.Background()); len(list) != 3 {
		t.Errorf("models after remove = %d", len(list))
	}
}

func TestCloseStopsEverything(t *testing.T) {
	m := newManager(t, -1)
	collect(t, m, ollama.ChatRequest{Model: "chat", Messages: []ollama.Message{{Role: "user", Content: "x"}}})
	m.mu.Lock()
	var procs []*proc
	for _, p := range m.procs {
		procs = append(procs, p)
	}
	m.mu.Unlock()
	m.Close()
	for _, p := range procs {
		if !p.exited() {
			t.Fatal("a llama-server outlived Close")
		}
	}
	err := m.Chat(context.Background(), ollama.ChatRequest{Model: "chat", Messages: []ollama.Message{{Role: "user", Content: "x"}}},
		func(ollama.Chunk) error { return nil })
	if err == nil {
		t.Fatal("a closed manager started a model")
	}
}

func TestVersion(t *testing.T) {
	t.Setenv("ALPACA_FAKE_ENGINE", "1")
	exe, _ := os.Executable()
	v, err := BinaryVersion(exe)
	if err != nil || v != "b12977" {
		t.Fatalf("version = %q, %v", v, err)
	}
}

func TestContextIsCapped(t *testing.T) {
	ctxOf := func(m *Manager, mod *models.Model) int {
		t.Helper()
		mod.Files = []string{"x.gguf"}
		l, err := m.plan(mod)
		if err != nil {
			t.Fatal(err)
		}
		return l.ctx
	}
	m := New(Options{})
	if got := ctxOf(m, &models.Model{ContextLength: 524288}); got != DefaultContext {
		t.Errorf("huge model ctx = %d", got)
	}
	if got := ctxOf(m, &models.Model{ContextLength: 2048}); got != 2048 {
		t.Errorf("small model ctx = %d", got)
	}
	m = New(Options{Context: 32768})
	if got := ctxOf(m, &models.Model{ContextLength: 524288}); got != 32768 {
		t.Errorf("configured ctx = %d", got)
	}
	m = New(Options{Session: map[string]string{"ctx-size": "0"}})
	if got := ctxOf(m, &models.Model{ContextLength: 524288}); got != 0 {
		t.Errorf("ctx-size 0 should ask for the model's full window, got %d", got)
	}
}

// Settings reach llama-server: load ones as flags, request ones in the
// body, and a model restarts when its load settings change.
func TestSettingsReachTheEngine(t *testing.T) {
	m := newManager(t, time.Minute)
	store := settings.Open(filepath.Join(t.TempDir(), "settings.json"))
	m.opts.Settings = store
	chat := func() string {
		t.Helper()
		var text strings.Builder
		err := m.Chat(context.Background(), ollama.ChatRequest{Model: "chat", Messages: []ollama.Message{{Role: "user", Content: "x"}}},
			func(c ollama.Chunk) error { text.WriteString(c.Content); return nil })
		if err != nil {
			t.Fatal(err)
		}
		return text.String()
	}
	set := func(model, key, value string) {
		t.Helper()
		if _, err := store.Update(func(f *settings.File) error { _, err := f.Set(model, key, value); return err }); err != nil {
			t.Fatal(err)
		}
	}

	if got := chat(); strings.Contains(got, "min_p") || strings.Contains(got, "ctk=") {
		t.Fatalf("settings sent before any were set: %q", got)
	}
	set("", "min-p", "0.1")
	set("", "temperature", "0.5")
	if got := chat(); !strings.Contains(got, "min_p=0.10") || !strings.Contains(got, "temp=0.5") {
		t.Errorf("request settings not sent: %q", got)
	}
	pidOf := func() int {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.procs["chat"].cmd.Process.Pid
	}
	pid := pidOf()

	// A request setting leaves the running model alone.
	set("chat", "temperature", "0.2")
	if got := chat(); !strings.Contains(got, "temp=0.2") {
		t.Errorf("this model's value did not beat the all-models one: %q", got)
	}
	if pidOf() != pid {
		t.Error("a request setting restarted the model")
	}

	// A load setting restarts it with the new flags.
	set("chat", "cache-type-k", "q8_0")
	set("chat", "ctx", "4096")
	if got := chat(); !strings.Contains(got, "ctk=q8_0") || !strings.Contains(got, "ctx=4096") {
		t.Errorf("load settings not applied: %q", got)
	}
	if pidOf() == pid {
		t.Error("the model was not restarted for a load setting")
	}

	// The session beats them all.
	m.opts.Session = map[string]string{"temperature": "1.5"}
	if got := chat(); !strings.Contains(got, "temp=1.5") {
		t.Errorf("session value ignored: %q", got)
	}
}

func TestChildEnvDropsLlamaAndHFVariables(t *testing.T) {
	t.Setenv("LLAMA_ARG_TOOLS", "all")
	t.Setenv("llama_arg_agent", "1")
	t.Setenv("HF_TOKEN", "x")
	t.Setenv("KEEP_ME", "1")
	env := strings.Join(childEnv("k"), "\n")
	for _, bad := range []string{"LLAMA_ARG_TOOLS", "llama_arg_agent", "HF_TOKEN"} {
		if strings.Contains(env, bad+"=") {
			t.Errorf("%s leaked into the engine's environment", bad)
		}
	}
	if !strings.Contains(env, "KEEP_ME=1") || !strings.Contains(env, "LLAMA_API_KEY=k") {
		t.Error("environment lost what it needs")
	}
}

func TestUntarRefusesEscapes(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, entries func(*tar.Writer)) string {
		path := filepath.Join(dir, name)
		f, _ := os.Create(path)
		gz := gzip.NewWriter(f)
		tw := tar.NewWriter(gz)
		entries(tw)
		tw.Close()
		gz.Close()
		f.Close()
		return path
	}
	file := func(tw *tar.Writer, name, body string) {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg})
		tw.Write([]byte(body))
	}

	good := write("good.tar.gz", func(tw *tar.Writer) {
		tw.WriteHeader(&tar.Header{Name: "llama-b1/", Mode: 0o755, Typeflag: tar.TypeDir})
		file(tw, "llama-b1/llama-server", "#!/bin/sh\n")
		file(tw, "llama-b1/libx.so.1.0", "lib")
		tw.WriteHeader(&tar.Header{Name: "llama-b1/libx.so", Linkname: "libx.so.1.0", Typeflag: tar.TypeSymlink})
		tw.WriteHeader(&tar.Header{Name: "llama-b1/libx.so", Linkname: "libx.so.1.0", Typeflag: tar.TypeSymlink})
	})
	out := filepath.Join(dir, "out")
	if err := untar(good, out); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(out, "llama-server")); err != nil || st.Mode().Perm()&0o100 == 0 {
		t.Fatalf("server not unpacked executable at the top: %v", err)
	}
	if target, err := os.Readlink(filepath.Join(out, "libx.so")); err != nil || target != "libx.so.1.0" {
		t.Fatalf("link = %q, %v", target, err)
	}

	for name, entries := range map[string]func(*tar.Writer){
		"link.tar.gz": func(tw *tar.Writer) {
			tw.WriteHeader(&tar.Header{Name: "a/evil", Linkname: "/etc/passwd", Typeflag: tar.TypeSymlink})
		},
		"uplink.tar.gz": func(tw *tar.Writer) {
			tw.WriteHeader(&tar.Header{Name: "a/evil", Linkname: "../../secret", Typeflag: tar.TypeSymlink})
		},
	} {
		if err := untar(write(name, entries), filepath.Join(dir, name+"-out")); err == nil {
			t.Errorf("%s unpacked", name)
		}
	}

	// A name that tries to climb is cleaned into the destination.
	climbOut := filepath.Join(dir, "climb", "out")
	if err := untar(write("climb.tar.gz", func(tw *tar.Writer) { file(tw, "../../evil", "x") }), climbOut); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(climbOut, "evil")); err != nil {
		t.Fatalf("climbing entry not contained: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "evil")); err == nil {
		t.Fatal("a file escaped the destination")
	}
}

func TestStripTop(t *testing.T) {
	if got := stripTop([]string{"llama-b1/", "llama-b1/llama-server", "llama-b1/lib.so"}); got != "llama-b1" {
		t.Errorf("tarball top = %q", got)
	}
	if got := stripTop([]string{"llama-server.exe", "ggml.dll"}); got != "" {
		t.Errorf("flat zip top = %q", got)
	}
	if got := stripTop([]string{"a/x", "b/y"}); got != "" {
		t.Errorf("mixed top = %q", got)
	}
}

func TestEveryPlatformIsPinned(t *testing.T) {
	for key, a := range assets {
		if len(a.sha256) != 64 || a.size <= 0 || !strings.Contains(a.name, Build) {
			t.Errorf("%s: incomplete pin %+v", key, a)
		}
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition never held")
}

func sorted(s []string) []string {
	out := append([]string(nil), s...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func TestTranslateEffort(t *testing.T) {
	mod := &models.Model{Name: "m"}
	off, _ := translate(ollama.ChatRequest{Effort: "none", Messages: []ollama.Message{{Role: "user", Content: "x"}}}, mod, nil)
	if off.ReasoningEffort != "none" || off.ChatTemplateKwargs["enable_thinking"] != false {
		t.Errorf("off = %+v", off)
	}
	high, _ := translate(ollama.ChatRequest{Effort: "high", Messages: []ollama.Message{{Role: "user", Content: "x"}}}, mod, nil)
	if high.ReasoningEffort != "high" || high.ChatTemplateKwargs != nil {
		t.Errorf("high = %+v", high)
	}
	auto, _ := translate(ollama.ChatRequest{Messages: []ollama.Message{{Role: "user", Content: "x"}}}, mod, nil)
	if auto.ReasoningEffort != "" || auto.ChatTemplateKwargs != nil {
		t.Errorf("auto = %+v", auto)
	}
}
