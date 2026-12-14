package tui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/config"
	"github.com/justin06lee/alpaca/internal/ollama"
	"github.com/justin06lee/alpaca/internal/session"
)

func TestLocalChatHeaderSaysLocal(t *testing.T) {
	t.Setenv("ALPACA_HOME", t.TempDir())

	mux := http.NewServeMux()
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"version":"0.9.0"}`)
	})
	mux.HandleFunc("/api/tags", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"models":[{"name":"llama3.2:latest","size":100,"details":{"parameter_size":"3B","quantization_level":"Q4"}}]}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	daemon, err := ollama.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	c, stop, err := client.NewLocal(context.Background(), client.LocalOptions{
		Backend: daemon,
		Profile: &config.Profile{ID: "local", Name: "local", Local: true},
	})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	defer stop()

	store, err := session.NewStore()
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	profiles := &config.Profiles{Entries: map[string]*config.Profile{
		"local": {ID: "local", Name: "local", Local: true},
	}}
	sess := session.New("llama3.2:latest", "local")
	m := New(Connected(c), store, profiles, "local", sess)
	m.Update(tea.WindowSizeMsg{Width: 96, Height: 28})
	finishSplash(t, m, c)

	view := stripANSI(m.View())
	if !strings.Contains(view, "llama3.2:latest · local") {
		t.Errorf("header does not say this is the local daemon:\n%s", view)
	}
}
