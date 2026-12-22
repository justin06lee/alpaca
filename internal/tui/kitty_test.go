package tui

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

func TestKittyPicturesTakeTheirCellsAndNoMore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "desk.png")
	writePNG(t, path)
	out, ok := kittyImage(path, 30, 5)
	if !ok {
		t.Fatal("a PNG was not drawn")
	}
	rows := strings.Split(out, "\n")
	if len(rows) != 5 {
		t.Fatalf("%d rows", len(rows))
	}
	for i, row := range rows {
		if w := lipgloss.Width(row); w != 30 {
			t.Errorf("row %d is %d cells wide", i, w)
		}
		if w := ansi.StringWidth(row); w != 30 {
			t.Errorf("row %d is %d cells wide to the renderer", i, w)
		}
		if !isPreviewRow(ansi.Strip(row)) {
			t.Errorf("row %d is not seen as a picture", i)
		}
	}
	// Handed over once, by path, at the top; nothing asks the terminal to
	// answer, which would arrive as typing.
	abs, _ := filepath.Abs(path)
	if !strings.HasPrefix(rows[0], "\x1b_Ga=T,t=f,f=100,") || !strings.Contains(rows[0], "q=2") ||
		strings.Contains(strings.Join(rows[1:], ""), "\x1b_G") {
		t.Errorf("transmission: %q", rows[0][:80])
	}
	if !strings.Contains(rows[0], "U=1,c=30,r=5") || strings.Contains(rows[0], abs) {
		t.Errorf("placement, or the path sent unencoded: %q", rows[0][:80])
	}
	// Cutting a row, as an overlay does, keeps the widths right.
	if w := lipgloss.Width(ansi.Truncate(rows[0], 10, "")); w != 10 {
		t.Errorf("a cut row is %d wide", w)
	}
	if _, ok := kittyImage(filepath.Join(t.TempDir(), "x.jpg"), 3, 3); ok {
		t.Error("a JPEG, which the protocol does not take by path, was drawn")
	}
}

func TestFitCellsKeepsTheShape(t *testing.T) {
	for _, c := range []struct{ w, h, maxC, maxR, cols, rows int }{
		{1280, 800, 72, 40, 72, 23},
		{1280, 800, 72, 10, 32, 10},
		{100, 1000, 40, 20, 4, 20},
	} {
		if cols, rows := fitCells(c.w, c.h, c.maxC, c.maxR); cols != c.cols || rows != c.rows {
			t.Errorf("fitCells(%d×%d in %d×%d) = %d×%d, want %d×%d", c.w, c.h, c.maxC, c.maxR, cols, rows, c.cols, c.rows)
		}
	}
}
