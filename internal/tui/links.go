package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/kitty"
	"github.com/justin06lee/alpaca/internal/client"
)

// The chat holds the mouse, so a terminal opens a link in it only when the
// click is taken back from the chat, which is shift: cmd+shift+click. The
// chat opens what is clicked itself instead — a web address, or a file that
// is there — so cmd+click, or a plain click, does it. A desk screenshot is
// drawn under the step that took it, and a click on the picture opens it
// full size.

// screenshotPath finds the screenshot a desk step saved: in what the
// transcript shows under the step, or in what went back to the model, for a
// chat reopened later.
func screenshotPath(detail, output string) string {
	for _, line := range strings.Split(detail, "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "screenshot: "); ok {
			return strings.TrimSpace(rest)
		}
	}
	for _, re := range shotSaid {
		if m := re.FindStringSubmatch(output); m != nil {
			return m[1]
		}
	}
	return ""
}

// shotSaid are the ways a desk step has told the model where its
// screenshot went.
var shotSaid = []*regexp.Regexp{
	regexp.MustCompile(`saved on the user's machine at (\S+?) —`),
	regexp.MustCompile(`screenshot saved to (\S+?)\. `),
}

// shotPreview draws a screenshot to sit under its step, cached by file and
// width. It is "" for a file that is gone.
func (m *Model) shotPreview(path string, width int) string {
	if path == "" {
		return ""
	}
	cols := clampInt(width-6, 20, 72)
	key := fmt.Sprintf("%s\x00%d", path, cols)
	if out, ok := m.shotCache[key]; ok {
		return out
	}
	out, err := renderImage(path, cols, cols*10/32+1)
	if err != nil {
		out = ""
	}
	if m.shotCache == nil {
		m.shotCache = map[string]string{}
	}
	m.shotCache[key] = out
	return out
}

// isPreviewRow reports a transcript row that is part of a drawn picture:
// nothing on it but half blocks.
func isPreviewRow(stripped string) bool {
	t := strings.TrimSpace(stripped)
	if t == "" {
		return false
	}
	for _, r := range t {
		// Half blocks, or Kitty placeholders and the marks that number them.
		if r != '▀' && r != ' ' && r != kitty.Placeholder && !unicode.Is(unicode.Mn, r) {
			return false
		}
	}
	return true
}

// clickOpens opens what a click on a transcript row landed on: a web
// address, a file that exists, or a screenshot drawn there. ok reports a
// click that was one of those.
func (m *Model) clickOpens(idx, x int) (tea.Cmd, bool) {
	line := ansi.Strip(m.paneLines[idx])
	if isPreviewRow(line) {
		// The picture belongs to the desk step it is drawn under.
		if i, ok := m.messageAt(idx); ok {
			msg := m.sess.Messages[i]
			if msg.Role == client.RoleTool {
				if path := screenshotPath(m.shown[toolKey(msg)].detail, msg.Content); path != "" {
					return m.openTarget(path), true
				}
			}
		}
		return nil, false
	}
	if target, ok := m.clickWouldOpen(idx, x); ok {
		return m.openTarget(target), true
	}
	return nil, false
}

// opener hands a link or a file to the system; tests replace it.
var opener = openInViewer

func (m *Model) openTarget(target string) tea.Cmd {
	if err := opener(target); err != nil {
		return m.setStatus("could not open "+target+": "+err.Error(), true)
	}
	return m.setStatus("opened "+target, false)
}

// wrappedWordAt is wordAt, with a link the transcript wrapped onto two
// rows put back together: a word that ends its row runs on into the first
// word of the next, and one that starts its row continues the last word of
// the row before.
func (m *Model) wrappedWordAt(idx, x int) string {
	line := ansi.Strip(m.paneLines[idx])
	word := wordAt(line, x)
	if word == "" {
		return ""
	}
	trimmed := strings.TrimRight(line, " ")
	if strings.HasSuffix(trimmed, word) && idx+1 < len(m.paneLines) {
		next := strings.TrimSpace(ansi.Strip(m.paneLines[idx+1]))
		if f := strings.Fields(next); len(f) > 0 && !looksLikeStart(f[0]) {
			word += wordAt(f[0], 0)
		}
	}
	if strings.HasPrefix(strings.TrimSpace(line), word) && !looksLikeStart(word) && idx > 0 {
		prev := strings.Fields(ansi.Strip(m.paneLines[idx-1]))
		if n := len(prev); n > 0 && looksLikeStart(prev[n-1]) {
			word = wordAt(prev[n-1], 0) + word
		}
	}
	return word
}

// looksLikeStart reports a word that begins a link or a path.
func looksLikeStart(w string) bool {
	w = strings.TrimLeft(w, "\"'`(<[")
	return strings.HasPrefix(w, "/") || strings.HasPrefix(w, "~/") || strings.HasPrefix(w, "http://") || strings.HasPrefix(w, "https://")
}

// wordAt is the run of non-space text under column x, without the quotes,
// brackets and closing punctuation prose puts around a link.
func wordAt(line string, x int) string {
	var cells []rune // one entry per column; wide runes leave a 0 after them
	for _, r := range line {
		cells = append(cells, r)
		for w := lipgloss.Width(string(r)); w > 1; w-- {
			cells = append(cells, 0)
		}
	}
	if x < 0 || x >= len(cells) || cells[x] == ' ' {
		return ""
	}
	isSpace := func(r rune) bool { return r != 0 && unicode.IsSpace(r) }
	start, end := x, x
	for start > 0 && !isSpace(cells[start-1]) {
		start--
	}
	for end < len(cells)-1 && !isSpace(cells[end+1]) {
		end++
	}
	var b strings.Builder
	for _, r := range cells[start : end+1] {
		if r != 0 {
			b.WriteRune(r)
		}
	}
	word := strings.TrimLeft(b.String(), "\"'`(<[")
	return strings.TrimRight(word, "\"'`)>],.;:!?")
}

// hoverLink is the link under the pointer, underlined so it reads as one:
// the row of the frame and its columns.
type hoverLink struct {
	y, x0, x1 int
	on        bool
}

// hoverAt finds the link, path or picture under the pointer. Terminals do
// not tell a program that holds the mouse whether ⌘ is down, so a link
// shows on any hover; a click opens it.
func (m *Model) hoverAt(x, y int) hoverLink {
	if m.mode != pickerNone || m.viewAttach >= 0 || m.viewMsg >= 0 {
		return hoverLink{}
	}
	row := y - headerHeight
	if row < 0 || row >= m.viewport.Height {
		return hoverLink{}
	}
	idx := m.viewport.YOffset + row
	if idx < 0 || idx >= len(m.paneLines) {
		return hoverLink{}
	}
	line := ansi.Strip(m.paneLines[idx])
	if isPreviewRow(line) {
		return hoverLink{}
	}
	word := wordAt(line, x)
	if word == "" {
		return hoverLink{}
	}
	if _, ok := m.clickWouldOpen(idx, x); !ok {
		return hoverLink{}
	}
	// The word's columns on the row, as wordAt found them.
	x0, x1 := x, x
	for x0 > 0 && wordAt(line, x0-1) == word {
		x0--
	}
	for x1+1 < lipgloss.Width(line) && wordAt(line, x1+1) == word {
		x1++
	}
	return hoverLink{y: y, x0: x0, x1: x1 + 1, on: true}
}

// clickWouldOpen is clickOpens without opening anything.
func (m *Model) clickWouldOpen(idx, x int) (string, bool) {
	target := m.wrappedWordAt(idx, x)
	switch {
	case strings.HasPrefix(target, "http://"), strings.HasPrefix(target, "https://"):
		return target, true
	case strings.HasPrefix(target, "/"), strings.HasPrefix(target, "~/"):
		path := target
		if strings.HasPrefix(path, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				path = filepath.Join(home, path[2:])
			}
		}
		if _, err := os.Stat(path); err == nil {
			return path, true
		}
	}
	return "", false
}

// applyHover underlines the link under the pointer in the finished frame.
func (m *Model) applyHover(frame string) string {
	h := m.hover
	if !h.on {
		return frame
	}
	rows := strings.Split(frame, "\n")
	if h.y < 0 || h.y >= len(rows) {
		return frame
	}
	row := rows[h.y]
	left := ansi.Truncate(row, h.x0, "")
	mid := ansi.Truncate(ansi.TruncateLeft(row, h.x0, ""), h.x1-h.x0, "")
	right := ansi.TruncateLeft(row, h.x1, "")
	rows[h.y] = left + "\x1b[4m" + mid + "\x1b[24m" + right
	return strings.Join(rows, "\n")
}
