package tui

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/config"
	"github.com/justin06lee/alpaca/internal/models"
	"github.com/justin06lee/alpaca/internal/ollama"
	"github.com/justin06lee/alpaca/internal/session"
)

// installingBackend keeps its own models, as alpaca's engine does.
type installingBackend struct {
	mu        sync.Mutex
	installed []string
}

func (b *installingBackend) Name() string                                { return "llama.cpp" }
func (b *installingBackend) Location() string                            { return "/fake" }
func (b *installingBackend) Version(ctx context.Context) (string, error) { return "b1", nil }
func (b *installingBackend) Models(ctx context.Context) ([]ollama.Model, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []ollama.Model
	for _, n := range b.installed {
		out = append(out, ollama.Model{Name: n})
	}
	return out, nil
}
func (b *installingBackend) Capabilities(ctx context.Context, m string) ([]string, error) {
	return []string{"completion"}, nil
}
func (b *installingBackend) Chat(ctx context.Context, r ollama.ChatRequest, on func(ollama.Chunk) error) error {
	return errors.New("not used")
}
func (b *installingBackend) Embed(ctx context.Context, m string, in []string) ([][]float64, error) {
	return nil, errors.New("not used")
}
func (b *installingBackend) Install(ctx context.Context, ref string, files bool, progress func(models.Progress)) (*models.Model, error) {
	if ref == "missing" {
		return nil, errors.New("missing:latest was not found in Ollama's registry")
	}
	progress(models.Progress{Status: "downloading", File: "model.gguf", Completed: 50, Total: 100})
	b.mu.Lock()
	b.installed = append(b.installed, ref+":latest")
	b.mu.Unlock()
	return &models.Model{Name: ref + ":latest", Size: 100, Kind: models.KindChat}, nil
}
func (b *installingBackend) Remove(ctx context.Context, name string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, n := range b.installed {
		if n == name {
			b.installed = append(b.installed[:i], b.installed[i+1:]...)
			return nil
		}
	}
	return errors.New("not installed")
}

// pump runs cmd and every command its messages lead to, feeding the messages
// to the model, until until reports the one being waited for.
func pump(t *testing.T, m *Model, cmd tea.Cmd, until func(tea.Msg) bool) {
	t.Helper()
	msgs := make(chan tea.Msg, 256)
	run := func(c tea.Cmd) {
		if c != nil {
			go func() { msgs <- c() }()
		}
	}
	run(cmd)
	deadline := time.After(10 * time.Second)
	for {
		select {
		case msg := <-msgs:
			if batch, ok := msg.(tea.BatchMsg); ok {
				for _, c := range batch {
					run(c)
				}
				continue
			}
			if msg == nil {
				continue
			}
			if _, ok := msg.(statusExpiredMsg); ok {
				continue
			}
			_, next := m.Update(msg)
			run(next)
			if until(msg) {
				return
			}
		case <-deadline:
			t.Fatal("never saw the message waited for")
		}
	}
}

func installModel(t *testing.T) (*Model, *installingBackend) {
	t.Helper()
	t.Setenv("ALPACA_HOME", t.TempDir())
	backend := &installingBackend{}
	c, stop, err := client.NewLocal(context.Background(), client.LocalOptions{
		Backend: backend,
		Profile: &config.Profile{ID: "local", Name: "local", Local: true},
	})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	t.Cleanup(stop)
	store, err := session.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	profiles := &config.Profiles{Entries: map[string]*config.Profile{"local": {ID: "local", Name: "local", Local: true}}}
	m := New(Connected(c), store, profiles, "local", session.New("", "local"))
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	finishSplash(t, m, c)
	return m, backend
}

func isModels(msg tea.Msg) bool { _, ok := msg.(modelsMsg); return ok }

func TestInstallAdoptsTheFirstModel(t *testing.T) {
	m, _ := installModel(t)

	pump(t, m, m.runSlash("/install llama3.2"), isModels)
	if m.sess.Model != "llama3.2:latest" {
		t.Fatalf("session model = %q, want the installed one", m.sess.Model)
	}
	if len(m.models) != 1 || m.installing != "" {
		t.Fatalf("models = %+v, installing = %q", m.models, m.installing)
	}

	// A second model is installed without taking over the chat.
	pump(t, m, m.runSlash("/install qwen3"), isModels)
	if m.sess.Model != "llama3.2:latest" || len(m.models) != 2 {
		t.Fatalf("model = %q, models = %d", m.sess.Model, len(m.models))
	}

	pump(t, m, m.runSlash("/remove qwen3:latest"), isModels)
	if len(m.models) != 1 {
		t.Fatalf("models after remove = %+v", m.models)
	}
}

func TestInstallFailureIsReported(t *testing.T) {
	m, _ := installModel(t)
	pump(t, m, m.runSlash("/install missing"), func(msg tea.Msg) bool { _, ok := msg.(installDoneMsg); return ok })
	if !m.statusErr || !strings.Contains(m.status, "was not found in Ollama's registry") {
		t.Fatalf("status = %q (err=%v)", m.status, m.statusErr)
	}
	if m.installing != "" {
		t.Fatal("a failed install still counts as running")
	}
}

func TestRemoveWantsTheFullName(t *testing.T) {
	m, _ := installModel(t)
	pump(t, m, m.runSlash("/install llama3.2"), isModels)
	m.runSlash("/remove llama")
	if !m.statusErr || !strings.Contains(m.status, "no model named") {
		t.Fatalf("status = %q", m.status)
	}
	// The tag Ollama assumes is understood.
	pump(t, m, m.runSlash("/remove llama3.2"), isModels)
	if len(m.models) != 0 {
		t.Fatalf("models = %+v", m.models)
	}
}

func TestPickerInstallRowStartsAnInstall(t *testing.T) {
	m := newTestModel(t)
	m.models = []client.Model{{ID: "a:latest"}}
	m.openModelPicker()
	m.pick.cursor = len(m.pick.visible) - 1
	m.choosePicked()
	if got := m.input.Value(); got != "/install " {
		t.Fatalf("composer = %q", got)
	}
}

func TestInstallStatusLine(t *testing.T) {
	got := installStatus("llama3.2", client.PullProgress{Status: "downloading", File: "model.gguf", Completed: 500e6, Total: 2e9})
	if got != "installing llama3.2 · downloading 500.0 MB / 2.0 GB (25%)" {
		t.Errorf("status = %q", got)
	}
	got = installStatus("llama3.2", client.PullProgress{Status: "linking", File: "model.gguf"})
	if got != "installing llama3.2 · linking model.gguf" {
		t.Errorf("status = %q", got)
	}
}
