package tui

import (
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/justin06lee/alpaca/internal/settings"
)

// settingsModel opens the panel on a view as the server would send it.
func settingsModel(t *testing.T) *Model {
	t.Helper()
	m := panelModel(t)
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 40})
	f := &settings.File{}
	f.Set("", "temperature", "0.6")
	f.Set("qwen3:8b", "ctx", "32768")
	vals := settings.Resolve(f, "qwen3:8b", nil, nil)
	m.settings = &settingsPanel{model: "qwen3:8b", chatModel: "qwen3:8b"}
	m.handleSettingsLoaded(settingsLoadedMsg{model: "qwen3:8b", view: settings.NewView(f, "qwen3:8b", vals)})
	return m
}

func key(s string) tea.KeyMsg {
	switch s {
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	case "right":
		return tea.KeyMsg{Type: tea.KeyRight}
	case "tab":
		return tea.KeyMsg{Type: tea.KeyTab}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

func selectKey(t *testing.T, m *Model, want string) {
	t.Helper()
	p := m.settings
	p.sel = 0
	for range p.rows {
		if e, _ := p.selected(); e.Key == want {
			return
		}
		p.move(1)
	}
	t.Fatalf("no row for %s", want)
}

func TestSettingsPanelShowsValuesAndSources(t *testing.T) {
	m := settingsModel(t)
	plain := ansi.Strip(m.View())
	for _, want := range []string{"llama.cpp settings", "Context & memory", "32768", "this model"} {
		if !strings.Contains(plain, want) {
			t.Errorf("panel is missing %q", want)
		}
	}
	assertWellFormed(t, m, m.View())

	// The keys go to the panel, not the composer underneath.
	m.handleKey(key("j"))
	if m.input.Value() != "" || m.settings.sel != 1 {
		t.Errorf("j typed into the composer or did not move: %q, %d", m.input.Value(), m.settings.sel)
	}
	m.handleKey(key("esc"))
	if m.settings != nil {
		t.Error("esc did not close the panel")
	}
}

func TestSettingsPanelEditsAValue(t *testing.T) {
	m := settingsModel(t)
	selectKey(t, m, "ctx-size")
	m.handleKey(key("enter"))
	p := m.settings
	if !p.editing || p.edit != "32768" {
		t.Fatalf("editing %v with %q", p.editing, p.edit)
	}

	// A bad value is caught before it is sent.
	p.edit = ""
	m.handleKey(key("lots"))
	if _, cmd := m.handleKey(key("enter")); cmd != nil || !p.bad || !strings.Contains(p.note, "whole number") {
		t.Errorf("bad value sent, or not explained: %q", p.note)
	}

	m.handleKey(key("enter"))
	p.edit = ""
	m.handleKey(key("16384"))
	if _, cmd := m.handleKey(key("enter")); cmd == nil || !p.busy {
		t.Fatal("a good value was not sent")
	}

	// The server's answer lands as the new view.
	f := &settings.File{}
	f.Set("qwen3:8b", "ctx", "16384")
	view := settings.NewView(f, "qwen3:8b", settings.Resolve(f, "qwen3:8b", nil, nil))
	m.Update(settingsSavedMsg{model: "qwen3:8b", key: "ctx-size", gen: p.latest["ctx-size"], view: view})
	if p.busy || p.bad || !strings.Contains(p.note, "ctx-size = 16384") || !strings.Contains(p.note, "reloads") {
		t.Errorf("note = %q", p.note)
	}

	m.Update(settingsSavedMsg{model: "qwen3:8b", key: "ctx-size", gen: p.latest["ctx-size"], err: errors.New("server says no")})
	if !p.bad || p.note != "server says no" {
		t.Errorf("failure not shown: %q", p.note)
	}
}

func TestSettingsPanelPicksAChoice(t *testing.T) {
	m := settingsModel(t)
	selectKey(t, m, "flash-attn")
	m.handleKey(key("enter"))
	p := m.settings
	if !p.choosing || p.choices[p.choice] != "auto" {
		t.Fatalf("choosing %v at %v", p.choosing, p.choices)
	}
	m.handleKey(key("right"))
	if p.choices[p.choice] != "on" {
		t.Errorf("right moved to %q", p.choices[p.choice])
	}
	if !strings.Contains(ansi.Strip(m.View()), "auto  on  off") {
		t.Error("the choices are not laid out in the row")
	}
	if _, cmd := m.handleKey(key("enter")); cmd == nil {
		t.Error("choice not sent")
	}
}

func TestSettingsPanelFindsAndRefusesLocalOnly(t *testing.T) {
	m := settingsModel(t)
	m.handleKey(key("/"))
	m.handleKey(key("extra"))
	p := m.settings
	if len(p.rows) != 1 {
		t.Fatalf("filter left %d rows", len(p.rows))
	}
	m.handleKey(key("enter")) // leaves the filter
	m.handleKey(key("enter"))
	if p.editing || !p.bad || !strings.Contains(p.note, "alpaca config set extra-args") {
		t.Errorf("local-only setting opened for editing: %q", p.note)
	}

	// x on something with nothing set at this level says so, and sends nothing.
	m.handleKey(key("esc"))
	selectKey(t, m, "temperature")
	if _, cmd := m.handleKey(key("x")); cmd != nil || !strings.Contains(p.note, "nothing set for qwen3:8b") {
		t.Errorf("cleared an all-models value from the model level: %q", p.note)
	}
}

func TestNudgeSteps(t *testing.T) {
	entry := func(key string) settings.Entry {
		d, _ := settings.Lookup(key)
		return settings.Entry{Key: d.Key, Default: d.Default}
	}
	for _, tc := range []struct {
		key, from string
		dir       int
		want      string
	}{
		{"temperature", "", 1, "0.9"}, // from the default 0.8
		{"temperature", "0.8", -1, "0.7"},
		{"temperature", "0", -1, "0"}, // the range holds
		{"top-p", "0.95", 1, "1"},
		{"min-p", "0.05", 1, "0.1"},
		{"ctx-size", "", 1, "16384"}, // from 8192, doubling
		{"ctx-size", "16384", -1, "8192"},
		{"ctx-size", "256", -1, "0"}, // down to the model's full window
		{"top-k", "40", 1, "41"},
		{"seed", "", 1, "0"},             // "random" is no number: start at the bottom
		{"kv-offload", "", 1, "off"},     // default on flips
		{"flash-attn", "", 1, "on"},      // auto → on
		{"flash-attn", "off", 1, "auto"}, // and round again
		{"numa", "", 1, "distribute"},
	} {
		got, ok := nudge(entry(tc.key), tc.from, tc.dir)
		if !ok || got != tc.want {
			t.Errorf("%s from %q by %d = %q, %v; want %q", tc.key, tc.from, tc.dir, got, ok, tc.want)
		}
	}
	if _, ok := nudge(entry("tensor-split"), "", 1); ok {
		t.Error("free text stepped")
	}
}

// Arrows change the value at once and save once the keys rest: only the
// last of a burst is sent, and an answer to an older save is not shown.
func TestSettingsPanelNudgesAndSavesOnce(t *testing.T) {
	m := settingsModel(t)
	selectKey(t, m, "temperature")
	var flushes []settingsFlushMsg
	for _, k := range []string{"l", "l", "right"} {
		_, cmd := m.handleKey(key(k))
		if cmd == nil {
			t.Fatal("no save scheduled")
		}
		flushes = append(flushes, settingsFlushMsg{key: "temperature", gen: m.settings.latest["temperature"]})
	}
	p := m.settings
	if p.shown(p.view.Entries[p.rows[p.sel]]) != "0.9" {
		t.Errorf("shown %q after three steps up from 0.6", p.nudged["temperature"])
	}
	if !strings.Contains(ansi.Strip(m.View()), "saving…") {
		t.Error("an unsaved value is not marked")
	}
	for _, f := range flushes[:2] {
		if m.flushNudge(f) != nil {
			t.Error("an older step was saved")
		}
	}
	if m.flushNudge(flushes[2]) == nil {
		t.Fatal("the last step was not saved")
	}

	old := settings.NewView(&settings.File{}, "qwen3:8b", settings.Resolve(&settings.File{}, "qwen3:8b", nil, nil))
	m.Update(settingsSavedMsg{model: "qwen3:8b", key: "temperature", gen: flushes[0].gen, view: old})
	if p.nudged["temperature"] != "0.9" {
		t.Error("a stale answer replaced the newer value")
	}

	// c lists what has been changed, and back.
	m.handleKey(key("c"))
	if len(p.rows) != 2 { // ctx-size for the model, temperature for all
		t.Errorf("changed only: %d rows", len(p.rows))
	}
	m.handleKey(key("c"))
	if len(p.rows) < 50 {
		t.Errorf("c did not show everything again: %d rows", len(p.rows))
	}
}

func TestSettingsReachableFromTheControlsRow(t *testing.T) {
	m := panelModel(t)
	ctls := m.controls()
	if ctls[len(ctls)-1].kind != ctlSettings {
		t.Fatal("the controls row does not end on settings")
	}
	if !strings.Contains(ansi.Strip(m.View()), "settings") {
		t.Error("settings not drawn in the row")
	}
}
