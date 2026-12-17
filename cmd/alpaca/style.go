package main

import (
	"os"

	"github.com/charmbracelet/lipgloss"
)

// The CLI's colours, the chat interface's own: a warm accent for what
// matters, and two greys for what explains it.
var (
	colorAccent = lipgloss.Color("#E0A177")
	colorMuted  = lipgloss.Color("#9A928B")
	colorFaint  = lipgloss.Color("#4A4440")
	colorBad    = lipgloss.Color("#E07777")
)

// cliStyle styles output for one stream. Its renderer reads the stream's
// own colour support, so a pipe, a dumb terminal or NO_COLOR gets plain
// text from the same code.
type cliStyle struct {
	accent, muted, faint, bad, bold, title lipgloss.Style
}

func stylesFor(f *os.File) cliStyle {
	r := lipgloss.NewRenderer(f)
	return cliStyle{
		accent: r.NewStyle().Foreground(colorAccent),
		muted:  r.NewStyle().Foreground(colorMuted),
		faint:  r.NewStyle().Foreground(colorFaint),
		bad:    r.NewStyle().Foreground(colorBad),
		bold:   r.NewStyle().Bold(true),
		title:  r.NewStyle().Foreground(colorAccent).Bold(true),
	}
}
