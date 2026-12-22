package tui

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/justin06lee/alpaca/internal/agent"
	"github.com/justin06lee/alpaca/internal/client"
)

func TestWordAtFindsTheLinkUnderTheClick(t *testing.T) {
	line := `  see https://example.com/a?b=1, or "/tmp/x.png".`
	for x, want := range map[int]string{8: "https://example.com/a?b=1", 20: "https://example.com/a?b=1", 38: "/tmp/x.png", 2: "see", 5: "", 6: "https://example.com/a?b=1", 99: ""} {
		if got := wordAt(line, x); got != want {
			t.Errorf("wordAt(%d) = %q, want %q", x, got, want)
		}
	}
	// A wide character before the link shifts its columns.
	if got := wordAt("界 https://x.io", 4); got != "https://x.io" {
		t.Errorf("after a wide rune: %q", got)
	}
}

func TestScreenshotPathFromEitherPlace(t *testing.T) {
	if got := screenshotPath("exit 0\nscreenshot: /a/b.png", ""); got != "/a/b.png" {
		t.Errorf("detail: %q", got)
	}
	out := "did it\n[A screenshot of the desk was saved on the user's machine at /c/d.png — tell them that path]"
	if got := screenshotPath("", out); got != "/c/d.png" {
		t.Errorf("output: %q", got)
	}
	if got := screenshotPath("", "[screenshot saved to /e/f.png. You cannot see images]"); got != "/e/f.png" {
		t.Errorf("older output: %q", got)
	}
}

// writePNG makes a small picture: red over blue.
func writePNG(t *testing.T, path string) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 40))
	for y := 0; y < 40; y++ {
		for x := 0; x < 64; x++ {
			c := color.RGBA{200, 30, 30, 255}
			if y >= 20 {
				c = color.RGBA{30, 30, 200, 255}
			}
			img.Set(x, y, c)
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}

func TestADeskScreenshotShowsInTheChatAndAClickOpensIt(t *testing.T) {
	for _, sharp := range []bool{false, true} {
		old := kittyImages
		kittyImages = sharp
		t.Run(map[bool]string{false: "blocks", true: "kitty"}[sharp], testDeskScreenshot)
		kittyImages = old
	}
}

func testDeskScreenshot(t *testing.T) {
	m, _ := agentModel(t)
	shot := filepath.Join(t.TempDir(), "desk.png")
	writePNG(t, shot)
	var opened []string
	old := opener
	opener = func(target string) error { opened = append(opened, target); return nil }
	defer func() { opener = old }()

	// A desk step that took a screenshot, then the model's answer naming it.
	call := client.ToolCall{ID: "call_1", Type: "function"}
	call.Function.Name = agent.ToolDeskScreen
	call.Function.Arguments = `{"action":"screenshot"}`
	m.sess.Append(client.Message{Role: client.RoleUser, Content: "show me the desk"})
	m.sess.Append(client.Message{Role: client.RoleAssistant, ToolCalls: []client.ToolCall{call}})
	m.sess.Append(client.Message{Role: client.RoleTool, ToolCallID: "call_1",
		Content: "[A screenshot of the desk was saved on the user's machine at " + shot + " — tell them that path if they asked to see the screen.]"})
	m.sess.Append(client.Message{Role: client.RoleAssistant, Content: "Here it is: " + shot + " — and https://example.com"})
	m.rebuildCache()
	m.Update(tea.WindowSizeMsg{Width: 220, Height: 60})
	m.refreshViewport(true)
	m.viewport.GotoTop()

	view := stripANSI(m.View())
	if !strings.Contains(view, "● desk: screenshot") || !strings.ContainsAny(view, "▀\U0010EEEE") {
		t.Fatalf("no picture under the step:\n%s", view)
	}

	find := func(match func(string) bool) (int, int) {
		for i, l := range m.paneLines {
			s := ansi.Strip(l)
			if match(s) {
				return i, len(s) - len(strings.TrimLeft(s, " ")) + 2
			}
		}
		t.Fatalf("no such row in\n%s", strings.Join(m.paneLines, "\n"))
		return 0, 0
	}
	click := func(idx, x int) {
		m.viewport.SetYOffset(idx)
		m.clickTranscript(x, headerHeight+idx-m.viewport.YOffset)
	}

	idx, x := find(isPreviewRow)
	click(idx+1, x)
	if len(opened) != 1 || opened[0] != shot {
		t.Fatalf("a click on the picture opened %q", opened)
	}
	idx, _ = find(func(s string) bool { return strings.Contains(s, "Here it is:") })
	line := ansi.Strip(m.paneLines[idx])
	click(idx, strings.Index(line, shot)+3)
	click(idx, strings.Index(line, "https://")+5)
	if len(opened) != 3 || opened[1] != shot || opened[2] != "https://example.com" {
		t.Fatalf("clicks on the reply opened %q", opened)
	}
	// A path the transcript wrapped onto two rows opens from either half.
	dir := filepath.Dir(shot)
	m.paneLines = []string{"  saved at " + dir + "/de", "  sk.png and more"}
	m.clickOpens(0, len("  saved at ")+2)
	m.clickOpens(1, 3)
	if len(opened) != 5 || opened[3] != shot || opened[4] != shot {
		t.Fatalf("a wrapped path opened %q", opened[3:])
	}
	opened = opened[:3]
	m.rebuildCache()
	m.refreshViewport(true)
	idx, _ = find(func(s string) bool { return strings.Contains(s, "Here it is:") })
	line = ansi.Strip(m.paneLines[idx])
	// The pointer over a link underlines it, and only it; off it, nothing.
	m.viewport.SetYOffset(idx)
	y := headerHeight + idx - m.viewport.YOffset
	col := func(sub string) int { return lipgloss.Width(line[:strings.Index(line, sub)]) }
	m.Update(tea.MouseMsg{X: col("https://") + 5, Y: y, Action: tea.MouseActionMotion, Button: tea.MouseButtonNone})
	if !m.hover.on || m.hover.x0 != col("https://") || m.hover.x1 != m.hover.x0+len("https://example.com") {
		t.Fatalf("hover over the link: %+v", m.hover)
	}
	if frame := m.View(); !strings.Contains(frame, "\x1b[4m") {
		t.Error("the link is not underlined")
	}
	m.Update(tea.MouseMsg{X: col("Here") + 1, Y: y, Action: tea.MouseActionMotion, Button: tea.MouseButtonNone})
	if m.hover.on {
		t.Errorf("hover over a word: %+v", m.hover)
	}
	// A path that is not there, or plain words, open nothing.
	click(idx, strings.Index(line, "Here")+1)
	if len(opened) != 3 {
		t.Errorf("a click on a word opened %q", opened[3:])
	}
	os.Remove(shot)
	m.shotCache = nil
	m.rebuildCache()
	m.refreshViewport(true)
	if strings.ContainsAny(strings.Join(m.paneLines, ""), "▀\U0010EEEE") {
		t.Error("a picture of a file that is gone")
	}
}
