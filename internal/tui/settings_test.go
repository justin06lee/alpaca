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
	m.Update(settingsSavedMsg{model: "qwen3:8b", key: "ctx-size", view: view})
	if p.busy || p.bad || !strings.Contains(p.note, "ctx-size = 16384") || !strings.Contains(p.note, "reloads") {
		t.Errorf("note = %q", p.note)
	}

	m.Update(settingsSavedMsg{model: "qwen3:8b", key: "ctx-size", err: errors.New("server says no")})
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
