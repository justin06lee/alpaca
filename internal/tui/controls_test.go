package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/justin06lee/alpaca/internal/agent"
)

func TestControlKeysCycleAndToggle(t *testing.T) {
	m := newTestModel(t)
	m.splashDone = true
	if m.effort() != "" || !m.searchAllowed() {
		t.Fatalf("defaults: effort %q, search %v", m.effort(), m.searchAllowed())
	}
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlT})
	if m.effort() != "none" {
		t.Errorf("ctrl+t: effort %q, want none (off)", m.effort())
	}
	// shift+tab cycles the permission modes, once there is a folder.
	m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	if !m.statusErr {
		t.Error("shift+tab without a folder to work in should say so")
	}
	if err := m.WithWorkspace(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []agent.Mode{agent.AutoEdit, agent.Yolo, agent.AskAll, agent.Ask} {
		m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
		if m.permMode != want {
			t.Fatalf("shift+tab: mode %s, want %s", m.permMode, want)
		}
	}
}

func runes(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

func TestArrowsAndVimKeysDriveTheControls(t *testing.T) {
	m := newTestModel(t)
	m.splashDone = true
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 32})

	// ↓ off the (empty) text lands on the first control, the model.
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m.ctlFocus != 0 || m.input.Focused() {
		t.Fatalf("↓: focus %d, input focused %v; want the model control and a blurred input", m.ctlFocus, m.input.Focused())
	}
	// l and → move along; h comes back; the ends hold.
	m.Update(runes("l"))
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	if m.ctlFocus != 4 {
		t.Fatalf("after l, →, →, →, →: focus %d, want 4 (settings, the last)", m.ctlFocus)
	}
	m.Update(runes("h"))
	m.Update(runes("h"))
	m.Update(runes("h"))
	if m.ctlFocus != 1 {
		t.Fatalf("after h: focus %d, want 1 (effort)", m.ctlFocus)
	}
	// enter opens effort's choices on the current one; l l moves to low.
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.menu == nil || m.menu.kind != ctlEffort || m.menu.cursor != 0 {
		t.Fatalf("enter did not open effort on auto: %+v", m.menu)
	}
	m.Update(runes("l"))
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.effort() != "low" || m.menu != nil || m.ctlFocus != -1 || !m.input.Focused() {
		t.Fatalf("choosing: effort %q, menu %v, focus %d, input focused %v; want low and back in the text",
			m.effort(), m.menu, m.ctlFocus, m.input.Focused())
	}

	// esc inside the choices goes back to the row without choosing; k leaves it.
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m.Update(runes("l"))
	m.Update(runes("l"))
	m.Update(runes("l"))
	m.Update(runes("j"))
	if m.menu == nil || m.menu.kind != ctlSearch {
		t.Fatalf("j on web search did not open it: %+v", m.menu)
	}
	m.Update(runes("l"))
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.menu != nil || m.ctlFocus != 3 || !m.searchAllowed() {
		t.Fatalf("esc: menu %v, focus %d, search %v; want the row, nothing changed", m.menu, m.ctlFocus, m.searchAllowed())
	}
	m.Update(runes("k"))
	if m.ctlFocus != -1 || !m.input.Focused() {
		t.Fatalf("k: focus %d; want back in the text", m.ctlFocus)
	}

	// Typing from the row goes to the text.
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m.Update(runes("w"))
	if m.ctlFocus != -1 || m.input.Value() != "w" {
		t.Fatalf("typing from the row: focus %d, text %q", m.ctlFocus, m.input.Value())
	}
}

func TestDownOnlyLeavesTheTextFromItsLastRow(t *testing.T) {
	m := newTestModel(t)
	m.splashDone = true
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 32})
	m.input.SetValue("one\ntwo")
	m.input.CursorStart()
	m.Update(tea.KeyMsg{Type: tea.KeyUp}) // to the first line
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m.ctlFocus != -1 {
		t.Fatal("↓ from the first of two lines left the text")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if m.ctlFocus != 0 {
		t.Fatalf("↓ from the last line: focus %d, want the controls", m.ctlFocus)
	}
}

func TestClickingAControlOpensItsChoices(t *testing.T) {
	m := newTestModel(t)
	m.splashDone = true
	m.sess.Model = "llama3.2:latest"
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 32})
	m.View()
	find := func(kind controlKind, choice int) *ctlSpan {
		for i := range m.ctlSpans {
			if m.ctlSpans[i].kind == kind && m.ctlSpans[i].choice == choice {
				return &m.ctlSpans[i]
			}
		}
		t.Fatalf("control %d choice %d not on screen: row %d, spans %+v", kind, choice, m.ctlRow, m.ctlSpans)
		return nil
	}
	effort := find(ctlEffort, -1)
	m.clickControls(effort.x0, m.ctlRow)
	if m.menu == nil || m.menu.kind != ctlEffort {
		t.Fatal("click did not open effort's choices")
	}
	m.View()
	medium := find(ctlEffort, 3)
	m.clickControls(medium.x1-1, m.ctlRow)
	if m.menu != nil || m.effort() != "medium" {
		t.Fatalf("menu %v, effort %q, want medium chosen", m.menu, m.effort())
	}
	// A click off the row closes open choices.
	m.View()
	m.clickControls(find(ctlSearch, -1).x0, m.ctlRow)
	if m.menu == nil {
		t.Fatal("click did not open web search's choices")
	}
	if _, ok := m.clickControls(0, 0); ok || m.menu != nil || !m.input.Focused() {
		t.Fatalf("click elsewhere: menu %v, input focused %v", m.menu, m.input.Focused())
	}
}

// A server without search that can install it offers to: the control says
// so, and opening it starts the install rather than a menu.
func TestTheSearchControlOffersTheInstall(t *testing.T) {
	m := newTestModel(t)
	m.splashDone = true
	m.searchKnown, m.searchOnServer, m.searchInstallable = true, false, true
	var search control
	for _, c := range m.controls() {
		if c.kind == ctlSearch {
			search = c
		}
	}
	if search.value != "not installed" {
		t.Fatalf("search control = %+v", search)
	}
	m.openControlMenu(ctlSearch)
	if m.menu != nil || m.status != "not connected yet" {
		t.Errorf("opening it did not go to the install: menu %v, status %q", m.menu, m.status)
	}
	if !isSearchRef("search") || isSearchRef("llama3.2") {
		t.Error("isSearchRef")
	}
}

// An install draws its progress into the composer's top edge: named, with
// a percentage and a filled share while downloading, a sweep otherwise.
func TestInstallBarFillsTheComposerTop(t *testing.T) {
	m := newTestModel(t)
	m.splashDone = true
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 32})
	plain := stripANSI(m.renderComposer(80))
	m.installing, m.installFrac = "web search", 0.5
	box := stripANSI(m.renderComposer(80))
	top := strings.SplitN(box, "\n", 2)[0]
	if !strings.Contains(top, "web search 50%") || !strings.HasPrefix(top, "╭") || !strings.HasSuffix(top, "╮") {
		t.Fatalf("top edge = %q", top)
	}
	if n := strings.Count(top, "━"); n < 25 || n > 40 {
		t.Errorf("half done filled %d cells of the edge: %q", n, top)
	}
	if lipgloss.Width(top) != lipgloss.Width(strings.SplitN(plain, "\n", 2)[0]) {
		t.Error("the bar changed the composer's width")
	}
	if strings.Count(box, "\n") != strings.Count(plain, "\n") {
		t.Error("the bar changed the composer's height")
	}
	m.installFrac = -1
	if top := strings.SplitN(stripANSI(m.renderComposer(80)), "\n", 2)[0]; strings.Contains(top, "%") || !strings.Contains(top, "━") {
		t.Errorf("unknown size: %q", top)
	}
	_, cmd := m.Update(installTickMsg{})
	if cmd == nil {
		t.Error("the bar stopped repainting mid-install")
	}
	m.installing = ""
	if _, cmd := m.Update(installTickMsg{}); cmd != nil {
		t.Error("the bar kept repainting after the install")
	}
}
