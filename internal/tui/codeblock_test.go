package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/justin06lee/alpaca/internal/client"
)

func TestSplitFencesSeparatesProseAndCode(t *testing.T) {
	text := "Intro prose.\n\n```go\nfunc A() {}\n```\n\nMiddle.\n\n~~~python\nprint(1)\n~~~\n\nOutro."
	segs := splitFences(text)

	var kinds []string
	for _, s := range segs {
		if s.code {
			kinds = append(kinds, "code:"+s.lang)
		} else {
			kinds = append(kinds, "prose")
		}
	}
	want := []string{"prose", "code:go", "prose", "code:python", "prose"}
	if strings.Join(kinds, " ") != strings.Join(want, " ") {
		t.Fatalf("segments = %v, want %v", kinds, want)
	}
	if segs[1].body != "func A() {}" {
		t.Errorf("code body = %q", segs[1].body)
	}
}

// A reply mid-stream has an opened fence and no closer yet; it must render as
// code from the first token rather than as prose that reflows later.
func TestSplitFencesTreatsUnterminatedFenceAsCode(t *testing.T) {
	segs := splitFences("Look:\n```rust\nfn main() {")
	if len(segs) != 2 || !segs[1].code || segs[1].lang != "rust" {
		t.Fatalf("segments = %+v, want prose then open rust code", segs)
	}
	if segs[1].body != "fn main() {" {
		t.Errorf("code body = %q", segs[1].body)
	}
}

// describe flattens segments for comparison: kind, language, and body.
func describe(segs []mdSegment) []string {
	var out []string
	for _, s := range segs {
		if s.code {
			out = append(out, "code:"+s.lang+":"+s.body)
		} else {
			out = append(out, "prose:"+s.body)
		}
	}
	return out
}

// A block ends at the fence that opened it — same character, at least as
// long, nothing after — and at nothing else. Every fence-looking line used to
// toggle, so a block quoting a fence came apart in the middle.
func TestSplitFencesHonoursTheFenceThatWasOpened(t *testing.T) {
	cases := []struct {
		name string
		text string
		want []string
	}{
		{
			"three backticks inside four",
			"Like this:\n````markdown\n```go\nfmt.Println(1)\n```\n````\nDone.",
			[]string{"prose:Like this:", "code:markdown:```go\nfmt.Println(1)\n```", "prose:Done."},
		},
		{
			"tildes inside backticks",
			"```sh\ncat <<EOF\n~~~\nEOF\n```\nDone.",
			[]string{"code:sh:cat <<EOF\n~~~\nEOF", "prose:Done."},
		},
		{
			"backticks inside tildes",
			"~~~md\n```\nx\n```\n~~~",
			[]string{"code:md:```\nx\n```"},
		},
		{
			"a fence with an info string does not close",
			"```go\na()\n```python\nb()\n```",
			[]string{"code:go:a()\n```python\nb()"},
		},
		{
			"a shorter fence does not close",
			"~~~~\n~~~\n~~~~\nafter",
			[]string{"code::~~~", "prose:after"},
		},
		{
			"a longer fence does, trailing spaces and all",
			"```\na\n`````  \nafter",
			[]string{"code::a", "prose:after"},
		},
		{
			"mid-stream, the outer fence still open",
			"````md\n```go\nfunc main() {",
			[]string{"code:md:```go\nfunc main() {"},
		},
		{
			"inline code at the start of a line is prose",
			"```ls -la``` lists everything\nand more",
			[]string{"prose:```ls -la``` lists everything\nand more"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := describe(splitFences(c.text))
			if strings.Join(got, " | ") != strings.Join(c.want, " | ") {
				t.Errorf("segments:\n got %q\nwant %q", got, c.want)
			}
		})
	}
}

// A fence indented under a list item gives up that indentation on every line
// of its content — up to as much as the fence had, spaces only — so the code
// keeps its own shape and loses the list's.
func TestSplitFencesStripsTheFenceIndentFromTheBody(t *testing.T) {
	cases := []struct {
		name string
		text string
		want []string
	}{
		{
			"three spaces, in a numbered list",
			"1. Run:\n   ```sh\n   ls -la\n     | sort\n   ```\n2. Done.",
			[]string{"prose:1. Run:", "code:sh:ls -la\n  | sort", "prose:2. Done."},
		},
		{
			"four spaces, relative indentation kept",
			"- Define it:\n    ```py\n    def f():\n        return 1\n\n    f()\n    ```",
			[]string{"prose:- Define it:", "code:py:def f():\n    return 1\n\nf()"},
		},
		{
			"lines indented less than the fence lose only what they have",
			"   ```\n x\ny\n     z\n   ```",
			[]string{"code::x\ny\n  z"},
		},
		{
			"tabs are not the fence's indentation",
			"  ```make\n  all:\n\tgo build\n  \tgo test\n  ```",
			[]string{"code:make:all:\n\tgo build\n\tgo test"},
		},
		{
			"a nested fence is dedented with the rest",
			"  ````md\n  ```go\n  x := 1\n  ```\n  ````",
			[]string{"code:md:```go\nx := 1\n```"},
		},
		{
			"mid-stream",
			"1. Like so:\n   ```go\n   x := 1\n   if x > 0 {",
			[]string{"prose:1. Like so:", "code:go:x := 1\nif x > 0 {"},
		},
		{
			"an unindented fence leaves its body alone",
			"```yaml\n  key:\n    - value\n```",
			[]string{"code:yaml:  key:\n    - value"},
		},
		{
			"each block by its own fence",
			"  ```\n  a\n  ```\n```\n  b\n```",
			[]string{"code::a", "code::  b"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := describe(splitFences(c.text))
			if strings.Join(got, " | ") != strings.Join(c.want, " | ") {
				t.Errorf("segments:\n got %q\nwant %q", got, c.want)
			}
		})
	}
}

// What that is for: copying a block out of a list item gives the code, not
// the code pushed over by the list.
func TestCopiedBlockFromAListItemIsNotIndented(t *testing.T) {
	var held string
	fakeClipboard(t,
		func(text string) error { held = text; return nil },
		func() (string, error) { return held, nil },
	)

	m := readyModel(t)
	m.sess.Append(client.Message{Role: client.RoleAssistant,
		Content: "1. Create the file:\n\n    ```go\n    func main() {\n        run()\n    }\n    ```\n\n2. Build it."})
	m.rebuildCache()
	m.refreshViewport(true)

	m.copyLastCodeBlock()

	if want := "func main() {\n    run()\n}"; held != want {
		t.Errorf("copied %q, want %q", held, want)
	}
	pane := stripANSI(strings.Join(m.paneLines, "\n"))
	if !strings.Contains(pane, "func main() {") {
		t.Fatalf("code missing from the render:\n%s", pane)
	}
	// The body's left edge is where an unindented block's would be.
	flat := readyModel(t)
	flat.sess.Append(client.Message{Role: client.RoleAssistant, Content: "```go\nfunc main() {\n    run()\n}\n```"})
	flat.rebuildCache()
	flat.refreshViewport(true)
	column := func(m *Model) int {
		for _, line := range m.paneLines {
			if plain := ansi.Strip(line); strings.Contains(plain, "func main() {") {
				return strings.Index(plain, "func main() {")
			}
		}
		return -1
	}
	if got, want := column(m), column(flat); got != want {
		t.Errorf("block from the list item starts at column %d, an unindented one at %d", got, want)
	}
}

// The body goes back inside a fence for the renderer, and that fence must be
// one the body cannot close.
func TestWrapInFenceOutgrowsTheBody(t *testing.T) {
	cases := map[string]string{
		"a := 1":                "```go\na := 1\n```",
		"```\nx\n```":           "````go\n```\nx\n```\n````",
		"`````\nx":              "``````go\n`````\nx\n``````",
		"~~~~\nx\n~~~~":         "```go\n~~~~\nx\n~~~~\n```", // tildes cannot close backticks
		"say ``` in a sentence": "```go\nsay ``` in a sentence\n```",
	}
	for body, want := range cases {
		if got := wrapInFence("go", body); got != want {
			t.Errorf("wrapInFence(%q) = %q, want %q", body, got, want)
		}
	}
	if got := wrapInFence("a`b", "x"); got != "```\nx\n```" {
		t.Errorf("a language no backtick fence can carry was kept: %q", got)
	}
}

// End to end: a reply that shows a fenced block inside a fenced block is one
// block — one header, one entry to copy, whole — and the block after it keeps
// its number.
func TestNestedFenceIsOneBlockToRenderAndCopy(t *testing.T) {
	m := readyModel(t)
	inner := "```go\nfmt.Println(1)\n```"
	m.sess.Append(client.Message{Role: client.RoleAssistant,
		Content: "Write it like this:\n````markdown\n" + inner + "\n````\nThen run:\n```sh\ngo run .\n```"})
	m.rebuildCache()
	m.refreshViewport(true)

	blocks := m.collectCodeBlocks()
	if len(blocks) != 2 || countCodeBlocks(m.sess.Messages) != 2 {
		t.Fatalf("blocks = %d (counted %d), want 2", len(blocks), countCodeBlocks(m.sess.Messages))
	}
	if blocks[0].body != inner {
		t.Errorf("copy text of the nested block = %q, want %q", blocks[0].body, inner)
	}
	if blocks[1].body != "go run ." {
		t.Errorf("the block after it = %q, want %q", blocks[1].body, "go run .")
	}

	headers := 0
	for _, line := range m.paneLines {
		if isCodeHeader(ansi.Strip(line)) {
			headers++
		}
	}
	if headers != 2 {
		t.Errorf("rendered %d code headers, want 2 — click indexes would not match the blocks", headers)
	}

	pane := stripANSI(strings.Join(m.paneLines, "\n"))
	if !strings.Contains(pane, "```go") || !strings.Contains(pane, "fmt.Println(1)") {
		t.Errorf("the inner fence is not shown as code:\n%s", pane)
	}
	if strings.Contains(pane, "````") {
		t.Errorf("the wrapper fence leaked into the render:\n%s", pane)
	}
}

func TestCodeBlocksRenderWithACopyHeader(t *testing.T) {
	m := readyModel(t)
	out := stripANSI(m.renderRichText("Here:\n\n```go\nfmt.Println(1)\n```\n\nDone."))

	if !strings.Contains(out, copyMarker) {
		t.Errorf("no copy control in the rendered block:\n%s", out)
	}
	if !strings.Contains(out, "─ go ") {
		t.Errorf("header does not name the language:\n%s", out)
	}
	if strings.Contains(out, "```") {
		t.Errorf("raw fences leaked into the render:\n%s", out)
	}
	if !strings.Contains(out, "fmt.Println") {
		t.Errorf("code body missing:\n%s", out)
	}
}

// The click handler indexes blocks by counting header lines; the registry and
// the rendered transcript must therefore agree on how many blocks there are.
func TestCodeHeadersMatchTheCollectedBlocks(t *testing.T) {
	m := readyModel(t)
	m.sess.Append(client.Message{Role: client.RoleUser, Content: "two snippets please — and a decoy ⧉ copy"})
	m.sess.Append(client.Message{Role: client.RoleAssistant,
		Content: "First:\n```go\na := 1\n```\nSecond:\n```sh\nls -la\n```"})
	m.rebuildCache()
	m.refreshViewport(true)

	headers := 0
	for _, line := range m.paneLines {
		if isCodeHeader(ansi.Strip(line)) {
			headers++
		}
	}
	blocks := m.collectCodeBlocks()

	if headers != 2 || len(blocks) != 2 {
		t.Fatalf("headers = %d, registry = %d, want 2 and 2", headers, len(blocks))
	}
	if blocks[0].body != "a := 1" || blocks[1].body != "ls -la" {
		t.Errorf("registry out of order: %+v", blocks)
	}
}

// Clicks land only on the control, not the rest of the rule.
func TestClickTranscriptHitsOnlyTheCopyControl(t *testing.T) {
	m := readyModel(t)
	m.sess.Append(client.Message{Role: client.RoleAssistant, Content: "```go\na := 1\n```"})
	m.rebuildCache()
	m.refreshViewport(true)
	m.viewport.GotoTop()

	headerIdx := -1
	var headerLine string
	for i, line := range m.paneLines {
		if isCodeHeader(ansi.Strip(line)) {
			headerIdx = i
			headerLine = ansi.Strip(line)
			break
		}
	}
	if headerIdx < 0 {
		t.Fatalf("no code header in the pane:\n%s", strings.Join(m.paneLines, "\n"))
	}
	if headerIdx >= m.viewport.Height {
		t.Fatalf("header at line %d is off the first screen (pane %d rows)", headerIdx, m.viewport.Height)
	}

	y := headerHeight + headerIdx
	// The far left of the rule is not the control.
	if cmd := m.clickTranscript(0, y); cmd != nil {
		t.Error("a click on the rule, away from the control, copied something")
	}
	// A row that is not a header is inert wherever it is clicked.
	if cmd := m.clickTranscript(0, y+1); cmd != nil {
		t.Error("a click on a non-header line copied something")
	}
	// Dead on the control copies.
	col := ansi.StringWidth(headerLine[:strings.Index(headerLine, copyMarker)])
	if cmd := m.clickTranscript(col+1, y); cmd == nil {
		t.Error("a click on the copy control did nothing")
	} else {
		cmd()
	}
	if !strings.Contains(m.status, "copied code block") {
		t.Errorf("status = %q, want a copy confirmation", m.status)
	}
	if got := testClip.last(); got != "a := 1" {
		t.Errorf("clipboard holds %q, want the block's code", got)
	}
}

// findHeader returns the pane line index of the first code header.
func findHeader(t *testing.T, m *Model) (int, string) {
	t.Helper()
	for i, line := range m.paneLines {
		if s := ansi.Strip(line); isCodeHeader(s) {
			return i, s
		}
	}
	t.Fatalf("no code header in the pane:\n%s", strings.Join(m.paneLines, "\n"))
	return 0, ""
}

// After a copy the control reads "copied!", stays countable as a header so
// click indexes elsewhere keep working, and reverts when the flash expires.
func TestCopyControlFlashesCopied(t *testing.T) {
	m := readyModel(t)
	m.sess.Append(client.Message{Role: client.RoleAssistant, Content: "```go\na := 1\n```"})
	m.rebuildCache()
	m.refreshViewport(true)
	m.viewport.GotoTop()

	idx, header := findHeader(t, m)
	col := ansi.StringWidth(header[:strings.Index(header, copyMarker)])
	m.clickTranscript(col+1, headerHeight+idx)

	_, flashed := findHeader(t, m)
	if !strings.Contains(flashed, copiedMarker) {
		t.Fatalf("control did not flash after the copy: %q", flashed)
	}
	if !isCodeHeader(flashed) {
		t.Error("a flashed header no longer counts as a header — click indexes would shift")
	}
	// Clicking the flashed control does nothing rather than re-copying.
	if cmd := m.clickTranscript(col+1, headerHeight+idx); cmd != nil {
		t.Error("a click on the flashed control did something")
	}

	// The expiry for this copy reverts it; a stale one must not.
	m.Update(copiedExpiredMsg(m.copiedSeq - 1))
	if _, h := findHeader(t, m); !strings.Contains(h, copiedMarker) {
		t.Error("a stale expiry timer reverted the flash")
	}
	m.Update(copiedExpiredMsg(m.copiedSeq))
	if _, h := findHeader(t, m); !strings.Contains(h, copyMarker) {
		t.Errorf("control did not revert after the flash: %q", h)
	}
}

// Clicking a sent bubble opens the full message in a popup; clicking the
// model's side, or the padding beside a bubble, does not.
func TestClickBubbleOpensTheFullMessage(t *testing.T) {
	m := readyModel(t)
	m.sess.System = "be brief" // the system note shifts every line down two
	long := strings.Repeat("row\n", 30) + "tail-needle"
	m.sess.Append(client.Message{Role: client.RoleUser, Content: long})
	m.sess.Append(client.Message{Role: client.RoleAssistant, Content: "a reply"})
	m.rebuildCache()
	m.refreshViewport(true)
	m.viewport.GotoTop()

	bubbleRow := -1
	var bubbleLine string
	for i, line := range m.paneLines {
		if s := ansi.Strip(line); strings.Contains(s, "╭") {
			bubbleRow, bubbleLine = i, s
			break
		}
	}
	if bubbleRow < 0 {
		t.Fatalf("no bubble in the pane:\n%s", strings.Join(m.paneLines, "\n"))
	}

	// The empty space left of the right-aligned bubble is not the bubble.
	m.clickTranscript(0, headerHeight+bubbleRow)
	if m.viewMsg != -1 {
		t.Fatal("a click beside the bubble opened the popup")
	}

	left := len(bubbleLine) - len(strings.TrimLeft(bubbleLine, " "))
	m.clickTranscript(left+2, headerHeight+bubbleRow)
	if m.viewMsg != 0 {
		t.Fatalf("viewMsg = %d after clicking the bubble, want 0", m.viewMsg)
	}

	view := stripANSI(m.View())
	if !strings.Contains(view, "your message") || !strings.Contains(view, "of 31") {
		t.Errorf("popup title wrong:\n%s", view)
	}
	// The folded tail is reachable by scrolling.
	m.Update(tea.KeyMsg{Type: tea.KeyPgDown})
	m.Update(tea.KeyMsg{Type: tea.KeyPgDown})
	if !strings.Contains(stripANSI(m.View()), "tail-needle") {
		t.Error("scrolling never reached the folded tail")
	}

	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.viewMsg != -1 {
		t.Error("esc did not close the popup")
	}

	// The assistant's side is inert.
	for i, line := range m.paneLines {
		if strings.Contains(ansi.Strip(line), "a reply") {
			if i < m.viewport.Height {
				m.clickTranscript(2, headerHeight+i)
			}
			break
		}
	}
	if m.viewMsg != -1 {
		t.Error("clicking the reply opened a popup")
	}
}
