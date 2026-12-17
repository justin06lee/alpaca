package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/justin06lee/alpaca/internal/engine"
	"github.com/justin06lee/alpaca/internal/gguf/gguftest"
	"github.com/justin06lee/alpaca/internal/models"
	"github.com/justin06lee/alpaca/internal/settings"
)

// The settings routes, through alpaca's real engine: nothing here starts a
// model, so no llama-server is needed.
func TestSettingsRoutes(t *testing.T) {
	store, err := models.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "chat.gguf")
	gguftest.WriteFile(t, src, gguftest.Chat("qwen3"))
	if _, err := store.Install(context.Background(), src, models.InstallOptions{AllowFiles: true}); err != nil {
		t.Fatal(err)
	}
	st := settings.Open(filepath.Join(t.TempDir(), "settings.json"))
	mgr := engine.New(engine.Options{Binary: "/fake/llama-server", Store: store, Settings: st,
		Session: map[string]string{"threads": "4"}})
	base := engineGateway(t, mgr)

	view := func(resp *http.Response) settings.View {
		t.Helper()
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("status %d: %s", resp.StatusCode, body)
		}
		var v settings.View
		if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}

	v := view(do(t, http.MethodGet, base+"/api/settings", testKey, ""))
	if e, _ := v.Lookup("threads"); e.Value != "4" || e.Source != settings.FromSession {
		t.Errorf("session value not shown: %+v", e)
	}

	v = view(do(t, http.MethodPost, base+"/api/settings", testKey, `{"model":"chat","set":{"ctx":"16384","temp":"0.4"}}`))
	if v.Model != "chat" {
		t.Errorf("model not resolved to its installed name: %q", v.Model)
	}
	if e, _ := v.Lookup("ctx-size"); e.Value != "16384" || e.Source != settings.FromModel {
		t.Errorf("ctx not set for the model: %+v", e)
	}
	f, _ := st.Load()
	if f.Models["chat"]["temperature"] != "0.4" {
		t.Errorf("not saved: %+v", f)
	}

	for body, want := range map[string]int{
		`{"set":{"extra-args":"--verbose"}}`:  http.StatusForbidden,
		`{"set":{"temperature":"hot"}}`:       http.StatusBadRequest,
		`{"set":{"warp-speed":"9"}}`:          http.StatusBadRequest,
		`{"model":"nope","set":{"temp":"1"}}`: http.StatusNotFound,
	} {
		resp := do(t, http.MethodPost, base+"/api/settings", testKey, body)
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: status %d, want %d", body, resp.StatusCode, want)
		}
	}

	resp := do(t, http.MethodGet, base+"/api/show?model=chat", testKey, "")
	defer resp.Body.Close()
	var r models.Report
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil || resp.StatusCode != 200 {
		t.Fatalf("show: %d, %v", resp.StatusCode, err)
	}
	cmd := strings.Join(r.Command, " ")
	if r.Model.Name != "chat" || !strings.Contains(cmd, "--ctx-size 16384") || !strings.Contains(cmd, "--threads 4") {
		t.Errorf("show = %s %q", r.Model.Name, cmd)
	}

	resp2 := do(t, http.MethodGet, base+"/api/settings", "wrong", "")
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Errorf("settings readable without the key: %d", resp2.StatusCode)
	}
}

// A backend that keeps no settings says so plainly.
func TestSettingsUnsupported(t *testing.T) {
	base := engineGateway(t, &fakeEngine{})
	resp := do(t, http.MethodGet, base+"/api/settings", testKey, "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotImplemented {
		t.Errorf("status %d", resp.StatusCode)
	}
}
