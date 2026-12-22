package tui

import (
	"encoding/base64"
	"fmt"
	"hash/fnv"
	"image"
	"os"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/kitty"
)

// Pictures in the chat come at the terminal's own resolution where it
// speaks Kitty's graphics protocol, as Ghostty and kitty do: the image is
// handed over once and shown through placeholder characters, one per cell,
// that are ordinary text to everything drawing the screen — they scroll,
// cut and redraw with the lines they sit in. Elsewhere a picture is half
// blocks, two pixels a cell.

// kittyImages reports a terminal that shows Kitty placeholders.
// ALPACA_IMAGES=blocks or =kitty decides instead.
var kittyImages = func() bool {
	switch strings.ToLower(os.Getenv("ALPACA_IMAGES")) {
	case "blocks", "off":
		return false
	case "kitty":
		return true
	}
	if os.Getenv("TMUX") != "" || strings.HasPrefix(os.Getenv("TERM"), "screen") {
		return false // tmux keeps the protocol from the terminal
	}
	term := strings.ToLower(os.Getenv("TERM"))
	return strings.EqualFold(os.Getenv("TERM_PROGRAM"), "ghostty") || os.Getenv("KITTY_WINDOW_ID") != "" ||
		strings.Contains(term, "ghostty") || strings.Contains(term, "kitty")
}()

// kittyImage draws a PNG file at full resolution in cols×rows cells. The
// terminal reads the file itself (t=f), so drawing the same row again costs
// a path, not the picture. ok is false when it cannot be drawn this way.
func kittyImage(path string, cols, rows int) (string, bool) {
	if !strings.EqualFold(filepath.Ext(path), ".png") || cols < 1 || rows < 1 {
		return "", false
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	id := imageID(abs)
	send := ansi.KittyGraphics([]byte(base64.StdEncoding.EncodeToString([]byte(abs))),
		"a=T", "t=f", "f=100", fmt.Sprintf("i=%d", id), "U=1",
		fmt.Sprintf("c=%d", cols), fmt.Sprintf("r=%d", rows), "q=2")
	// The placeholders carry the image's id in their colour.
	style := lipgloss.NewStyle().Foreground(lipgloss.Color(fmt.Sprintf("#%06x", id)))
	var b strings.Builder
	for r := 0; r < rows; r++ {
		if r > 0 {
			b.WriteByte('\n')
		} else {
			b.WriteString(send)
		}
		var row strings.Builder
		for c := 0; c < cols; c++ {
			row.WriteRune(kitty.Placeholder)
			row.WriteRune(kitty.Diacritic(r))
			row.WriteRune(kitty.Diacritic(c))
		}
		b.WriteString(style.Render(row.String()))
	}
	return b.String(), true
}

// imageID is a picture's number for the terminal: from its path, kept to
// 24 bits for the colour that carries it, never 0.
func imageID(path string) uint32 {
	h := fnv.New32a()
	h.Write([]byte(path))
	if id := h.Sum32() & 0xffffff; id != 0 {
		return id
	}
	return 1
}

// fitCells is how many cells an image of w×h pixels takes at most maxCols
// wide and maxRows tall, a cell being about twice as tall as it is wide.
func fitCells(w, h, maxCols, maxRows int) (cols, rows int) {
	cols = maxCols
	rows = maxInt(1, (cols*h+w)/(2*w))
	if rows > maxRows {
		rows = maxRows
		cols = maxInt(1, (2*rows*w+h/2)/h)
	}
	return cols, rows
}

// imageSize reads an image file's size from its header.
func imageSize(path string) (int, int, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(f)
	if err != nil || cfg.Width == 0 || cfg.Height == 0 {
		return 0, 0, false
	}
	return cfg.Width, cfg.Height, true
}
