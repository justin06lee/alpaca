package tui

import (
	"context"
	"strings"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/settings"
)

// The settings panel (/settings) shows llama.cpp's settings for the chat's
// model or for every model, grouped, and changes them in place: ↑/↓ moves,
// enter edits — a value is typed in, a choice is picked from the row the
// way the composer's controls lay theirs out — x clears a value, tab
// switches between this model and all models, and / narrows the list.

// settingsPanel is the open panel's state.
type settingsPanel struct {
	// model is the model being configured; "" is all models. chatModel is
	// the chat's own, which tab returns to.
	model, chatModel string

	view    settings.View
	loaded  bool
	loadErr string

	// rows are the entries shown, as indices into view.Entries.
	rows []int
	sel  int
	top  int

	filter    string
	filtering bool
	// changedOnly lists only the settings that have a value set.
	changedOnly bool

	// editing is a typed value in progress; choosing picks one of choices.
	editing  bool
	edit     string
	choosing bool
	choices  []string
	choice   int

	// nudged are values stepped with ←/→ and not saved yet; gen numbers
	// every change, and latest is the newest change to each setting, so an
	// answer to an older one is not shown over a newer one.
	nudged map[string]string
	gen    int
	latest map[string]int

	busy bool
	// note says what the last change did; bad marks a failure, and
	// quiet a remark rather than a change.
	note  string
	bad   bool
	quiet bool
}

type settingsLoadedMsg struct {
	model string
	view  settings.View
	err   error
}

type settingsSavedMsg struct {
	model string
	key   string
	gen   int
	unset bool
	view  settings.View
	err   error
}

// openSettings opens the panel on the chat's model.
func (m *Model) openSettings(arg string) tea.Cmd {
	if m.client == nil {
		return m.setStatus("not connected yet", true)
	}
	p := &settingsPanel{model: m.sess.Model, chatModel: m.sess.Model}
	switch strings.ToLower(strings.TrimSpace(arg)) {
	case "all", "global", "all models":
		p.model = ""
	case "":
	default:
		p.filter = strings.TrimSpace(arg)
	}
	m.settings = p
	return loadSettings(m.client, p.model)
}

func loadSettings(c *client.Client, model string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		view, err := c.Settings(ctx, model)
		return settingsLoadedMsg{model: model, view: view, err: err}
	}
}

func saveSetting(c *client.Client, model, key, value string, unset bool, gen int) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		var set map[string]string
		var clear []string
		if unset {
			clear = []string{key}
		} else {
			set = map[string]string{key: value}
		}
		view, err := c.UpdateSettings(ctx, model, set, clear)
		return settingsSavedMsg{model: model, key: key, gen: gen, unset: unset, view: view, err: err}
	}
}

func (m *Model) handleSettingsLoaded(msg settingsLoadedMsg) tea.Cmd {
	p := m.settings
	if p == nil || msg.model != p.model {
		return nil
	}
	if msg.err != nil {
		p.loadErr = msg.err.Error()
		return nil
	}
	p.view, p.loaded, p.loadErr = msg.view, true, ""
	p.refilter()
	return nil
}

func (m *Model) handleSettingsSaved(msg settingsSavedMsg) tea.Cmd {
	p := m.settings
	if p == nil || msg.model != p.model || msg.gen != p.latest[msg.key] {
		// Gone, or overtaken by a newer change to the same setting.
		return nil
	}
	p.busy = false
	delete(p.nudged, msg.key)
	if msg.err != nil {
		p.note, p.bad = msg.err.Error(), true
		return nil
	}
	p.view = msg.view
	p.refilter()
	e, _ := p.view.Lookup(msg.key)
	switch {
	case msg.unset && e.Value != "":
		p.note = e.Key + " cleared · now " + e.Value + " from " + string(e.Source)
	case msg.unset:
		p.note = e.Key + " back to " + e.Default
	default:
		p.note = e.Key + " = " + e.Value
	}
	if e.Scope == settings.Load {
		p.note += " · the model reloads on its next reply"
	}
	p.bad, p.quiet = false, false
	return nil
}

// refilter rebuilds the rows from the filter, keeping the selection on the
// same setting where it can.
func (p *settingsPanel) refilter() {
	current := ""
	if e, ok := p.selected(); ok {
		current = e.Key
	}
	p.rows = p.rows[:0]
	want := strings.ToLower(p.filter)
	for _, g := range p.view.Groups {
		for i, e := range p.view.Entries {
			if e.Group != g.Key {
				continue
			}
			// A group's name counts once it is clearly what is meant.
			inGroup := len(want) >= 3 && strings.Contains(strings.ToLower(g.Title), want)
			if want != "" && !strings.Contains(e.Key, want) && !inGroup {
				continue
			}
			if _, pending := p.nudged[e.Key]; p.changedOnly && e.Value == "" && !pending {
				continue
			}
			p.rows = append(p.rows, i)
		}
	}
	p.sel = 0
	for i, idx := range p.rows {
		if p.view.Entries[idx].Key == current {
			p.sel = i
		}
	}
}

func (p *settingsPanel) selected() (settings.Entry, bool) {
	if p.sel < 0 || p.sel >= len(p.rows) {
		return settings.Entry{}, false
	}
	return p.view.Entries[p.rows[p.sel]], true
}

func (p *settingsPanel) move(d int) {
	if len(p.rows) == 0 {
		return
	}
	p.sel = clampInt(p.sel+d, 0, len(p.rows)-1)
}

// layerValue is what is set at the panel's own layer: the model's value, or
// the all-models one.
func (p *settingsPanel) layerValue(e settings.Entry) string {
	if p.model == "" {
		return e.Global
	}
	return e.ModelValue
}

func (m *Model) handleSettingsKey(msg tea.KeyMsg) tea.Cmd {
	p := m.settings
	// Keys typed or repeated quickly can arrive as one run of letters;
	// outside a text field each is a key of its own.
	if msg.Type == tea.KeyRunes && len(msg.Runes) > 1 && !p.editing && !p.filtering {
		var cmds []tea.Cmd
		for _, r := range msg.Runes {
			if m.settings == nil {
				break
			}
			cmds = append(cmds, m.handleSettingsKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}))
		}
		return tea.Batch(cmds...)
	}
	key := msg.String()

	if p.editing {
		switch msg.Type {
		case tea.KeyEsc:
			p.editing = false
		case tea.KeyEnter:
			e, _ := p.selected()
			p.editing = false
			if strings.TrimSpace(p.edit) == "" {
				return m.settingsChange(e, "", true)
			}
			return m.settingsChange(e, p.edit, false)
		case tea.KeyBackspace:
			if r := []rune(p.edit); len(r) > 0 {
				p.edit = string(r[:len(r)-1])
			}
		case tea.KeyCtrlU:
			p.edit = ""
		case tea.KeySpace:
			p.edit += " "
		case tea.KeyRunes:
			p.edit += string(msg.Runes)
		}
		return nil
	}

	if p.choosing {
		switch key {
		case "esc":
			p.choosing = false
		case "left", "h", "shift+tab":
			p.choice = (p.choice + len(p.choices) - 1) % len(p.choices)
		case "right", "l", "tab", " ":
			p.choice = (p.choice + 1) % len(p.choices)
		case "enter":
			e, _ := p.selected()
			p.choosing = false
			return m.settingsChange(e, p.choices[p.choice], false)
		}
		return nil
	}

	if p.filtering {
		switch msg.Type {
		case tea.KeyEsc:
			p.filtering, p.filter = false, ""
			p.refilter()
		case tea.KeyEnter, tea.KeyDown, tea.KeyUp:
			p.filtering = false
		case tea.KeyBackspace:
			if r := []rune(p.filter); len(r) > 0 {
				p.filter = string(r[:len(r)-1])
				p.refilter()
			}
		case tea.KeyRunes:
			p.filter += string(msg.Runes)
			p.refilter()
		}
		return nil
	}

	switch key {
	case "esc", "q", "ctrl+o":
		if p.filter != "" && key == "esc" {
			p.filter = ""
			p.refilter()
			return nil
		}
		m.settings = nil
	case "up", "k":
		p.move(-1)
	case "down", "j":
		p.move(1)
	case "pgup", "ctrl+u":
		p.move(-10)
	case "pgdown", "ctrl+d":
		p.move(10)
	case "home", "g":
		p.sel = 0
	case "end", "G":
		p.move(len(p.rows))
	case "/":
		p.filtering = true
	case "c":
		p.changedOnly = !p.changedOnly
		p.refilter()
	case "left", "h":
		if p.busy && p.nudged == nil {
			return nil
		}
		return m.nudgeSelected(-1)
	case "right", "l", " ":
		if p.busy && p.nudged == nil {
			return nil
		}
		return m.nudgeSelected(1)
	case "tab":
		if p.chatModel == "" {
			return nil
		}
		if p.model == "" {
			p.model = p.chatModel
		} else {
			p.model = ""
		}
		p.loaded, p.note, p.nudged = false, "", nil
		return loadSettings(m.client, p.model)
	case "x", "delete", "backspace":
		e, ok := p.selected()
		if !ok || p.busy {
			return nil
		}
		if p.layerValue(e) == "" {
			p.note, p.bad, p.quiet = e.Key+" has nothing set "+p.scopeLabel(), false, true
			return nil
		}
		return m.settingsChange(e, "", true)
	case "enter", "e":
		e, ok := p.selected()
		if !ok || p.busy {
			return nil
		}
		if e.LocalOnly {
			p.note, p.bad = e.Key+" is set on the server itself: alpaca config set "+e.Key+" …", true
			return nil
		}
		if len(e.Choices) > 0 {
			p.choosing, p.choices, p.choice = true, e.Choices, 0
			current := e.Value
			if current == "" {
				current = e.Default
			}
			for i, c := range e.Choices {
				if c == current {
					p.choice = i
				}
			}
			return nil
		}
		p.editing, p.edit = true, p.layerValue(e)
	}
	return nil
}

func (m *Model) settingsChange(e settings.Entry, value string, unset bool) tea.Cmd {
	p := m.settings
	if !unset {
		d, ok := settings.Lookup(e.Key)
		if !ok {
			return nil
		}
		if _, err := d.Normalize(value); err != nil {
			p.note, p.bad = err.Error(), true
			return nil
		}
	}
	p.busy, p.note, p.quiet = true, "", false
	delete(p.nudged, e.Key)
	return saveSetting(m.client, p.model, e.Key, value, unset, p.bump(e.Key))
}

func (p *settingsPanel) scopeLabel() string {
	if p.model == "" {
		return "for all models"
	}
	return "for " + p.model
}

// settingsOverlay draws the panel over the conversation.
func (m *Model) settingsOverlay(base string) string {
	p := m.settings
	outer := minInt(m.width-4, 80)
	height := m.height - 4
	if outer < 50 || height < 14 {
		outer, height = m.width, m.height
	}
	inner := outer - 4
	content := p.render(inner, height-2)
	popup := panel(content, outer)
	x := (m.width - outer) / 2
	y := maxInt(0, (m.height-lipgloss.Height(popup))/2)
	return overlay(base, popup, x, y)
}

// render lays out the panel's content in rows lines of width columns.
func (p *settingsPanel) render(width, rows int) string {
	var out []string

	// Title and the scope tabs.
	tabs := []string{}
	if p.chatModel != "" {
		label := truncate(p.chatModel, maxInt(8, width/3))
		if p.model != "" {
			tabs = append(tabs, styleChipFocused.Render(" "+label+" "))
		} else {
			tabs = append(tabs, styleMuted.Render(" "+label+" "))
		}
	}
	if p.model == "" {
		tabs = append(tabs, styleChipFocused.Render(" all models "))
	} else {
		tabs = append(tabs, styleMuted.Render(" all models "))
	}
	title := stylePickerTitle.Render("llama.cpp settings") + "   " + strings.Join(tabs, " ")
	out = append(out, title, "")

	// The help area at the foot: the selected setting explained, then the
	// keys. Two lines of help, one note, one line of keys.
	const footLines = 5
	bodyRows := maxInt(3, rows-len(out)-footLines)

	switch {
	case p.loadErr != "":
		out = append(out, styleError.Render(truncate(p.loadErr, width)))
		out = fillLines(out, len(out)+bodyRows-1)
	case !p.loaded:
		out = append(out, styleFaint.Render("loading…"))
		out = fillLines(out, len(out)+bodyRows-1)
	default:
		out = append(out, p.bodyLines(width, bodyRows)...)
	}

	// Foot.
	out = append(out, "")
	if e, ok := p.selected(); ok && p.loaded {
		help := wrapWords(e.Help, width)
		for i := 0; i < 2; i++ {
			line := ""
			if i < len(help) {
				line = help[i]
			}
			out = append(out, styleMuted.Render(line))
		}
	} else {
		out = append(out, "", "")
	}
	switch {
	case p.busy:
		out = append(out, styleFaint.Render("saving…"))
	case p.note != "" && p.bad:
		out = append(out, styleError.Render(truncate(p.note, width)))
	case p.note != "" && p.quiet:
		out = append(out, styleMuted.Render(truncate(p.note, width)))
	case p.note != "":
		out = append(out, styleStatusKey.Render("✓ ")+styleControl.Render(truncate(p.note, width-2)))
	default:
		out = append(out, "")
	}
	out = append(out, p.keysLine(width))
	return strings.Join(out, "\n")
}

func (p *settingsPanel) keysLine(width int) string {
	var keys [][2]string
	switch {
	case p.editing:
		keys = [][2]string{{"enter", "save"}, {"empty", "clears it"}, {"esc", "cancel"}}
	case p.choosing:
		keys = [][2]string{{"←/→", "choose"}, {"enter", "save"}, {"esc", "cancel"}}
	case p.filtering:
		keys = [][2]string{{"type", "to narrow"}, {"enter", "keep it"}, {"esc", "clear"}}
	default:
		keys = [][2]string{{"←→", "adjust"}, {"enter", "type"}, {"x", "clear"}, {"c", "changed"}, {"/", "find"}}
		if p.chatModel != "" {
			keys = append(keys, [2]string{"tab", "model/all"})
		}
		keys = append(keys, [2]string{"esc", "close"})
	}
	var parts []string
	for _, k := range keys {
		parts = append(parts, styleStatusKey.Render(k[0])+" "+styleFaint.Render(k[1]))
	}
	return truncate(strings.Join(parts, styleFaint.Render("  ·  ")), width)
}

// bodyLines is the grouped list, scrolled to keep the selection in view.
func (p *settingsPanel) bodyLines(width, rows int) []string {
	if p.filtering || p.filter != "" || p.changedOnly {
		var head string
		if p.filtering || p.filter != "" {
			head = styleStatusKey.Render("/ ") + styleControl.Render(p.filter)
			if p.filtering {
				head += styleStatusKey.Render("▏")
			}
		}
		if p.changedOnly {
			if head != "" {
				head += styleFaint.Render("  ·  ")
			}
			head += styleMuted.Render("changed only") + styleFaint.Render("  c shows all")
		}
		rows--
		lines := p.listLines(width, rows)
		return append([]string{head}, lines...)
	}
	return p.listLines(width, rows)
}

func (p *settingsPanel) listLines(width, rows int) []string {
	if len(p.rows) == 0 {
		empty := "no setting matches"
		if p.changedOnly && p.filter == "" {
			empty = "nothing changed " + p.scopeLabel() + " — every setting is at its default"
		}
		return fillLines([]string{styleFaint.Render(empty)}, rows)
	}
	// Every line, group headings included, and which line each row is on.
	type line struct {
		text string
		row  int // -1 for a heading or a gap
	}
	var all []line
	group := ""
	selLine := 0
	const keyW, srcW = 22, 12
	valW := clampInt(width-2-keyW-srcW-2, 8, 26)
	for i, idx := range p.rows {
		e := p.view.Entries[idx]
		if e.Group != group {
			if group != "" {
				all = append(all, line{"", -1})
			}
			group = e.Group
			all = append(all, line{styleControl.Bold(true).Render(settings.GroupTitle(group)), -1})
		}
		if i == p.sel {
			selLine = len(all)
		}
		all = append(all, line{p.entryLine(e, i == p.sel, keyW, valW, srcW), i})
	}

	// Scroll so the selection, and its group's heading when it fits, show.
	if selLine < p.top {
		p.top = selLine
		if p.top > 0 && all[p.top-1].row < 0 {
			p.top--
		}
	}
	if selLine >= p.top+rows {
		p.top = selLine - rows + 1
	}
	p.top = clampInt(p.top, 0, maxInt(0, len(all)-rows))
	end := minInt(len(all), p.top+rows)
	out := make([]string, 0, rows)
	for _, l := range all[p.top:end] {
		out = append(out, l.text)
	}
	return fillLines(out, rows)
}

func (p *settingsPanel) entryLine(e settings.Entry, selected bool, keyW, valW, srcW int) string {
	marker := "  "
	keyStyle := styleControl
	if selected {
		marker = styleStatusKey.Render("▸ ")
		keyStyle = styleStatusKey
	}
	key := keyStyle.Render(padTo(truncate(e.Key, keyW-1), keyW))

	var value, source string
	switch {
	case selected && p.editing:
		value = styleChipFocused.Render(truncate(p.edit, valW-2)) + styleStatusKey.Render("▏")
	case selected && p.choosing:
		var parts []string
		for i, c := range p.choices {
			if i == p.choice {
				parts = append(parts, styleChipFocused.Render(c))
			} else {
				parts = append(parts, styleMuted.Render(c))
			}
		}
		value = strings.Join(parts, "  ")
	case p.nudged[e.Key] != "":
		value = styleStatusKey.Render(truncate(p.nudged[e.Key], valW))
		source = styleFaint.Render("saving…")
	case e.Value != "":
		value = styleStatusKey.Render(truncate(e.Value, valW))
		source = styleMuted.Render(sourceWord(e.Source))
	default:
		value = styleFaint.Render(truncate(e.Default, valW))
	}
	if p.choosing && selected {
		return marker + key + value
	}
	return marker + key + padTo(value, valW+2) + source
}

// sourceWord is where a value came from, short enough for its column.
func sourceWord(s settings.Source) string {
	switch s {
	case settings.FromSession:
		return "this run"
	case settings.FromModelFile:
		return "model file"
	}
	return string(s)
}

func padTo(s string, w int) string {
	if pad := w - lipgloss.Width(s); pad > 0 {
		return s + strings.Repeat(" ", pad)
	}
	return s
}

func fillLines(lines []string, n int) []string {
	for len(lines) < n {
		lines = append(lines, "")
	}
	return lines
}

// wrapWords breaks text into lines of at most width columns.
func wrapWords(text string, width int) []string {
	var lines []string
	var cur strings.Builder
	for _, word := range strings.FieldsFunc(text, unicode.IsSpace) {
		if cur.Len() > 0 && lipgloss.Width(cur.String())+1+lipgloss.Width(word) > width {
			lines = append(lines, cur.String())
			cur.Reset()
		}
		if cur.Len() > 0 {
			cur.WriteByte(' ')
		}
		cur.WriteString(word)
	}
	if cur.Len() > 0 {
		lines = append(lines, cur.String())
	}
	return lines
}
