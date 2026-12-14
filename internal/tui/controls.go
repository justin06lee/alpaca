package tui

import (
	"context"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/config"
)

// The composer's foot carries three controls: the model, how hard it thinks,
// and whether it may search the web. Each is a chip; clicking one opens its
// choices just above it (the model chip opens the model picker), and each has
// a key — ctrl+p, ctrl+t, shift+tab.

type controlKind int

const (
	ctlNone controlKind = iota
	ctlModel
	ctlEffort
	ctlSearch
)

// effortLevels are the choices, in cycling order. "" lets the model decide.
var effortLevels = []string{"", "none", "low", "medium", "high"}

func effortLabel(e string) string {
	switch e {
	case "":
		return "auto"
	case "none":
		return "off"
	}
	return e
}

// prof is the profile this chat remembers its choices on, or nil.
func (m *Model) prof() *config.Profile {
	if m.profiles == nil {
		return nil
	}
	return m.profiles.Entries[m.profileName]
}

func (m *Model) effort() string {
	if p := m.prof(); p != nil {
		return p.Effort
	}
	return m.effortChoice
}

func (m *Model) searchAllowed() bool {
	if p := m.prof(); p != nil {
		return !p.NoSearch
	}
	return !m.noSearchChoice
}

// setEffort records the choice for this server, like the model.
func (m *Model) setEffort(e string) tea.Cmd {
	m.effortChoice = e
	if p := m.prof(); p != nil && p.Effort != e {
		p.Effort = e
		_, _ = config.UpdateProfiles(func(all *config.Profiles) error {
			if entry, ok := all.Entries[m.profileName]; ok {
				entry.Effort = e
			}
			return nil
		})
	}
	return m.setStatus("effort: "+effortLabel(e), false)
}

func (m *Model) setSearchAllowed(allowed bool) tea.Cmd {
	m.noSearchChoice = !allowed
	if p := m.prof(); p != nil && p.NoSearch == allowed {
		p.NoSearch = !allowed
		_, _ = config.UpdateProfiles(func(all *config.Profiles) error {
			if entry, ok := all.Entries[m.profileName]; ok {
				entry.NoSearch = !allowed
			}
			return nil
		})
	}
	if allowed {
		return m.setStatus("web search: on", false)
	}
	return m.setStatus("web search: off", false)
}

// cycleEffort moves to the next effort level (ctrl+t).
func (m *Model) cycleEffort() tea.Cmd {
	cur := m.effort()
	for i, e := range effortLevels {
		if e == cur {
			return m.setEffort(effortLevels[(i+1)%len(effortLevels)])
		}
	}
	return m.setEffort("")
}

// toggleSearch flips the web-search permission (shift+tab).
func (m *Model) toggleSearch() tea.Cmd {
	if m.searchKnown && !m.searchOnServer {
		return m.setStatus("this server has no web search", true)
	}
	return m.setSearchAllowed(!m.searchAllowed())
}

// chip is one control as drawn: its kind and its plain text.
type chip struct {
	kind  controlKind
	text  string
	style lipgloss.Style
}

// chips are the three controls in order.
func (m *Model) chips() []chip {
	model := m.sess.Model
	if model == "" {
		model = "choose a model"
	}
	out := []chip{
		{kind: ctlModel, text: " " + model + " ▾ ", style: styleControl},
		{kind: ctlEffort, text: " effort " + effortLabel(m.effort()) + " ▾ ", style: styleControl},
	}
	switch {
	case m.searchKnown && !m.searchOnServer:
		out = append(out, chip{kind: ctlNone, text: " no web search ", style: styleControlOff})
	case m.searchAllowed():
		out = append(out, chip{kind: ctlSearch, text: " web search on ▾ ", style: styleControl})
	default:
		out = append(out, chip{kind: ctlSearch, text: " web search off ▾ ", style: styleControl})
	}
	return out
}

// controlsRow draws the chips, with "? for keys" at the far right when there
// is room for it.
func (m *Model) controlsRow(width int) string {
	var parts []string
	m.drawnChips = m.drawnChips[:0]
	for i, c := range m.chips() {
		if i == 0 {
			// A long model name gives way before the other controls do.
			if room := width - 2 - m.otherChipsWidth(); lipgloss.Width(c.text) > room && room > 6 {
				c.text = truncate(c.text, room-1) + " "
			}
		}
		m.drawnChips = append(m.drawnChips, c)
		parts = append(parts, c.style.Render(c.text))
	}
	row := strings.Join(parts, "  ")
	const hint = "? for keys"
	if gap := width - lipgloss.Width(row) - len(hint); gap >= 3 {
		row += strings.Repeat(" ", gap) + styleFaint.Render(hint)
	}
	return row
}

func (m *Model) otherChipsWidth() int {
	n := 0
	for _, c := range m.chips()[1:] {
		n += lipgloss.Width(c.text) + 2
	}
	return n
}

// chipSpan is where a chip landed on screen.
type chipSpan struct {
	kind   controlKind
	x0, x1 int
}

// locateChips finds the controls row in a rendered frame. The frame is the
// only place their position is known: the composer moves between the
// welcome screen, the slide and the chat.
func (m *Model) locateChips(frame string) {
	m.chipRow, m.chipSpans = -1, nil
	chips := m.drawnChips
	if len(chips) < 2 {
		return
	}
	key := chips[1].text
	lines := strings.Split(ansi.Strip(frame), "\n")
	for y := len(lines) - 1; y >= 0; y-- {
		line := lines[y]
		if !strings.Contains(line, key) {
			continue
		}
		m.chipRow = y
		from := 0
		for _, c := range chips {
			text := c.text
			at := strings.Index(line[from:], text)
			if at < 0 {
				continue
			}
			at += from
			x0 := lipgloss.Width(line[:at])
			m.chipSpans = append(m.chipSpans, chipSpan{kind: c.kind, x0: x0, x1: x0 + lipgloss.Width(text)})
			from = at + len(text)
		}
		return
	}
}

// controlMenu is an open dropdown of choices for one control.
type controlMenu struct {
	kind   controlKind
	items  []string // values
	labels []string
	cursor int
	// x is the left edge of the chip it hangs from.
	x int
}

func (m *Model) openControlMenu(kind controlKind, x int) tea.Cmd {
	switch kind {
	case ctlModel:
		return m.openModelPicker()
	case ctlEffort:
		menu := &controlMenu{kind: kind, items: effortLevels, x: x}
		for i, e := range effortLevels {
			menu.labels = append(menu.labels, effortLabel(e))
			if e == m.effort() {
				menu.cursor = i
			}
		}
		m.menu = menu
	case ctlSearch:
		menu := &controlMenu{kind: kind, items: []string{"on", "off"}, labels: []string{"on", "off"}, x: x}
		if !m.searchAllowed() {
			menu.cursor = 1
		}
		m.menu = menu
	}
	return nil
}

func (m *Model) chooseMenu(i int) tea.Cmd {
	menu := m.menu
	m.menu = nil
	if menu == nil || i < 0 || i >= len(menu.items) {
		return nil
	}
	switch menu.kind {
	case ctlEffort:
		return m.setEffort(menu.items[i])
	case ctlSearch:
		return m.setSearchAllowed(menu.items[i] == "on")
	}
	return nil
}

func (m *Model) handleMenuKey(msg tea.KeyMsg) tea.Cmd {
	switch msg.Type {
	case tea.KeyEsc:
		m.menu = nil
	case tea.KeyUp, tea.KeyShiftTab:
		m.menu.cursor = (m.menu.cursor + len(m.menu.items) - 1) % len(m.menu.items)
	case tea.KeyDown, tea.KeyTab:
		m.menu.cursor = (m.menu.cursor + 1) % len(m.menu.items)
	case tea.KeyEnter, tea.KeySpace:
		return m.chooseMenu(m.menu.cursor)
	}
	return nil
}

// menuPanel renders the open menu: the choices, the current one ticked.
func (m *Model) menuPanel() string {
	current := m.effort()
	if m.menu.kind == ctlSearch {
		current = "off"
		if m.searchAllowed() {
			current = "on"
		}
	}
	width := 0
	for _, l := range m.menu.labels {
		width = maxInt(width, lipgloss.Width(l))
	}
	var lines []string
	for i, label := range m.menu.labels {
		mark := "  "
		if m.menu.items[i] == current {
			mark = "✓ "
		}
		line := " " + mark + label + strings.Repeat(" ", width-lipgloss.Width(label)) + " "
		if i == m.menu.cursor {
			lines = append(lines, stylePickerSelected.Render(line))
		} else {
			lines = append(lines, stylePickerDesc.Render(line))
		}
	}
	return panel(strings.Join(lines, "\n"), width+8)
}

// menuOverlay hangs the open menu just above its chip.
func (m *Model) menuOverlay(frame string) string {
	if m.menu == nil || m.chipRow < 0 {
		return frame
	}
	popup := m.menuPanel()
	y := m.chipRow - lipgloss.Height(popup)
	x := minInt(m.menu.x, maxInt(0, m.width-lipgloss.Width(popup)))
	m.menuX, m.menuY = x, y
	return overlay(frame, popup, x, maxInt(0, y))
}

// clickControls handles a click on the chips or an open menu, reporting
// whether the click was theirs.
func (m *Model) clickControls(x, y int) (tea.Cmd, bool) {
	if m.menu != nil {
		// The panel's border is one row and two columns; items start inside.
		item := y - m.menuY - 1
		if item >= 0 && item < len(m.menu.items) && x > m.menuX && x < m.menuX+lipgloss.Width(m.menuPanel())-1 {
			return m.chooseMenu(item), true
		}
		m.menu = nil
		return nil, true
	}
	if y != m.chipRow {
		return nil, false
	}
	for _, s := range m.chipSpans {
		if x >= s.x0 && x < s.x1 {
			return m.openControlMenu(s.kind, s.x0), true
		}
	}
	return nil, false
}

// infoMsg reports what the server can do.
type infoMsg struct {
	search bool
	ok     bool
}

func loadInfo(c *client.Client) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		info, err := c.Info(ctx)
		if err != nil {
			return infoMsg{}
		}
		return infoMsg{search: info.Search.Enabled, ok: true}
	}
}
