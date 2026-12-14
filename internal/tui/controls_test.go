package tui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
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
	m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	if m.searchAllowed() {
		t.Error("shift+tab did not turn web search off")
	}
	m.searchKnown, m.searchOnServer = true, false
	m.Update(tea.KeyMsg{Type: tea.KeyShiftTab})
	if !m.statusErr {
		t.Error("toggling search on a server without it should say so")
	}
}

func TestClickingAControlOpensItsMenu(t *testing.T) {
	m := newTestModel(t)
	m.splashDone = true
	m.sess.Model = "llama3.2:latest"
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 32})
	m.View()
	var effort *chipSpan
	for i := range m.chipSpans {
		if m.chipSpans[i].kind == ctlEffort {
			effort = &m.chipSpans[i]
		}
	}
	if effort == nil {
		t.Fatalf("effort control not found on screen: row %d, spans %+v", m.chipRow, m.chipSpans)
	}
	m.clickControls(effort.x0+1, m.chipRow)
	if m.menu == nil || m.menu.kind != ctlEffort {
		t.Fatal("click did not open the effort menu")
	}
	m.View()
	// Fourth row: "medium".
	m.clickControls(m.menuX+3, m.menuY+1+3)
	if m.menu != nil || m.effort() != "medium" {
		t.Fatalf("menu %v, effort %q, want medium chosen", m.menu, m.effort())
	}
	// Keyboard: open, move, choose.
	m.clickControls(effort.x0+1, m.chipRow)
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.effort() != "high" {
		t.Errorf("keyboard choice: effort %q, want high", m.effort())
	}
}
