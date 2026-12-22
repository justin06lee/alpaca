package tui

import (
	"fmt"
	tea "github.com/charmbracelet/bubbletea"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// stylePanel frames a floating overlay, borrowing the active composer's accent
// so popups read as the same furniture as the rest of the interface.
var stylePanel = lipgloss.NewStyle().
	Border(lipgloss.RoundedBorder()).
	BorderForeground(colorAccent).
	Padding(0, 1)

// panel wraps content in a floating box with the given outer width. Width on
// the style covers content plus padding, and the border adds two more, so the
// content area is outerWidth-4.
func panel(content string, outerWidth int) string {
	return stylePanel.Width(outerWidth - 2).Render(content)
}

// modelPopover floats the model picker over the conversation instead of
// replacing it: choosing a model is a small decision, and the chat underneath
// is the context it is made in.
// pickHit is where the open list's rows sit on screen, for clicks.
type pickHit struct {
	top, left, right int
	rows             int
}

// clickPicker chooses the row of the open list under a click.
func (m *Model) clickPicker(x, y int) tea.Cmd {
	h := m.pickHit
	row := y - h.top
	if row < 0 || row >= h.rows || x < h.left || x >= h.right {
		return nil
	}
	m.pick.cursor = m.pick.offset + row
	return m.choosePicked()
}

func (m *Model) modelPopover(base string) string {
	outer := clampInt(m.width*60/100, 46, 72)
	if m.width < outer+4 || m.height < 14 {
		// No room to float; take the screen. Its rows start under the
		// title and its rule.
		view := m.pick.view(m.width, m.height)
		m.pickHit = pickHit{top: 2, left: 0, right: m.width, rows: minInt(maxInt(1, m.height-4), len(m.pick.visible)-m.pick.offset)}
		return view
	}
	inner := outer - 4
	rows := clampInt(m.height-11, 3, 12)

	lines := []string{m.pick.headerLine(inner), ""}
	items := m.pick.itemLines(inner, rows)
	lines = append(lines, items...)
	lines = append(lines, "", m.pick.footerLine(inner))

	popup := panel(strings.Join(lines, "\n"), outer)
	x := (m.width - outer) / 2
	y := maxInt(2, (m.height-(len(lines)+2))/2)
	// Inside the border: the title, a blank line, then the rows.
	m.pickHit = pickHit{top: y + 3, left: x + 1, right: x + outer - 1, rows: minInt(len(items), len(m.pick.visible)-m.pick.offset)}
	return overlay(base, popup, x, y)
}

// sessionSidebar slides the saved-chat list in from the left edge, leaving the
// conversation visible beside it the way a drawer would.
func (m *Model) sessionSidebar(base string) string {
	outer := clampInt(m.width*38/100, 34, 48)
	if m.width < outer+20 || m.height < 12 {
		return m.pick.view(m.width, m.height)
	}
	inner := outer - 4
	// Full height between the header and the status bar.
	height := m.height - 3
	contentRows := height - 2 // inside the border

	// Title, blank, items at two rows each, then a footer pinned to the bottom.
	perScreen := maxInt(1, (contentRows-4)/2)
	lines := []string{m.pick.headerLine(inner), ""}
	lines = append(lines, m.pick.sidebarItemLines(inner, perScreen)...)
	if len(lines) > contentRows-2 {
		lines = lines[:contentRows-2]
	}
	for len(lines) < contentRows-1 {
		lines = append(lines, "")
	}
	lines = append(lines, m.pick.footerLine(inner))

	sidebar := panel(strings.Join(lines, "\n"), outer)
	return overlay(base, sidebar, 0, headerHeight)
}

// helpOverlay floats the key reference over whatever the user was looking at,
// falling back to the whole screen when the terminal is too small for a panel.
func (m *Model) helpOverlay(base string) string {
	content := helpContent()
	fullScreen := func() string { return lipgloss.NewStyle().Width(m.width).Render(content) }
	if m.width < 56 {
		return fullScreen()
	}

	// As wide as its longest row whenever the terminal has the room. At a
	// fixed width the longer descriptions wrapped onto second lines, and the
	// panel came out taller than the row count it had been positioned by.
	outer := minInt(m.width-8, lipgloss.Width(content)+4)
	popup := panel(content, outer)

	// Measured as rendered, because on a narrower terminal rows still wrap.
	// The panel sits at row 1 or lower, so it needs its own height and that
	// one row; positioned by a count that missed the wrapped lines, its last
	// rows — the hint that any key closes it among them — fell off the
	// bottom of the screen.
	rows := lipgloss.Height(popup)
	if m.height < rows+1 {
		return fullScreen()
	}

	x := (m.width - outer) / 2
	y := maxInt(1, (m.height-rows)/2)
	return overlay(base, popup, x, y)
}

// helpKey pads a help row's key to its column, keeping a space after one
// that fills it.
func helpKey(k string) string {
	k = fmt.Sprintf("%-18s", k)
	if !strings.HasSuffix(k, " ") {
		k += " "
	}
	return k
}

func helpContent() string {
	var b strings.Builder
	b.WriteString(stylePickerTitle.Render("keys"))
	b.WriteString("\n\n")
	for _, row := range [][2]string{
		{"enter", "send the message"},
		{"ctrl+j", "insert a newline (see README for shift+enter)"},
		{"esc", "stop the reply or a command, or clear the text"},
		{"ctrl+c", "quit"},
		{"", ""},
		{"ctrl+p · ctrl+t", "switch model · cycle thinking effort"},
		{"shift+tab", "permissions: ask all · ask · auto edits · yolo"},
		{"↓ off the text", "onto those controls: ←/→ or h/l, enter, esc"},
		{"ctrl+n · ctrl+s", "new chat · browse saved chats"},
		{"ctrl+r · ctrl+x", "regenerate · let the next message change settings"},
		{"ctrl+y · ctrl+g", "copy the last reply · its last code block"},
		{"", ""},
		{"big paste", "staged as a chip — ↑ focuses it, enter views it"},
		{"image path", "drop a file on the terminal to attach a preview"},
		{"ctrl+v", "paste from the OS clipboard, images included"},
		{"o", "in an image preview: open it full-res in the viewer"},
		{"click a bubble", "read that message · e edits it · ←/→ its ✦ branches"},
		{"drag · click", "select and copy · a click opens a link, path or screenshot"},
		{"", ""},
		{"y · a · n", "allow a change, command or desk action · always · no"},
		{"wheel · pgup/pgdn", "scroll (ctrl+u/ctrl+d: half a page)"},
		{"?", "toggle this help"},
	} {
		if row[0] == "" {
			b.WriteString("\n")
			continue
		}
		b.WriteString(styleStatusKey.Render(helpKey(row[0])) + styleMuted.Render(row[1]))
		b.WriteString("\n")
	}

	b.WriteString("\n")
	b.WriteString(stylePickerTitle.Render("slash commands"))
	b.WriteString("\n\n")
	for _, row := range [][2]string{
		{"/model [name]", "switch model, or open the picker"},
		{"/install · /remove", "add a model (llama3.2, hf:owner/repo, a URL) · delete one"},
		{"/new · /sessions", "start a new chat · browse saved chats"},
		{"/system <text>", "system prompt, remembered per server (empty clears)"},
		{"/retry · /copy", "regenerate the last reply · copy it"},
		{"/settings · ctrl+o", "llama.cpp's settings: ←/→ adjust, enter types a value"},
		{"/clear", "delete this chat's messages"},
		{"/search <query>", "search the web and add the results here"},
		{"/graph", "map the whole conversation tree, summarized"},
		{"/graph model", "choose the summarizing model, or name one"},
		{"/computer · /stats", "where the model's own desk runs · connection details"},
		{"/help · /quit", "this screen · exit"},
	} {
		b.WriteString(styleStatusKey.Render(helpKey(row[0])) + styleMuted.Render(row[1]))
		b.WriteString("\n")
	}

	b.WriteString("\n")
	b.WriteString(styleFaint.Render("any key to close"))
	return b.String()
}
