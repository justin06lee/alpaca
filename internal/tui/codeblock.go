package tui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/justin06lee/alpaca/internal/client"
)

// copyMarker is the clickable control on a code block's header line. The
// renderer and the click handler match on this exact text, so it lives in one
// place. copiedMarker replaces it for a moment after a successful copy — the
// button itself is the only place the eye is guaranteed to be right then.
const (
	copyMarker   = "⧉ copy"
	copiedMarker = "✓ copied!"
)

// copiedFlash is how long the control reads "copied!" before reverting.
const copiedFlash = 2 * time.Second

// mdSegment is a run of markdown: either prose, or the inside of one fenced
// code block.
type mdSegment struct {
	code bool
	lang string
	body string
}

// fenceRun reads the code fence a line starts with: which character it is
// made of, how many of them, and whatever follows the run. A line that does
// not start with at least three backticks or tildes reports a count of zero.
func fenceRun(line string) (char byte, count int, rest string) {
	trimmed := strings.TrimLeft(line, " ")
	if trimmed == "" || (trimmed[0] != '`' && trimmed[0] != '~') {
		return 0, 0, ""
	}
	char = trimmed[0]
	for count < len(trimmed) && trimmed[count] == char {
		count++
	}
	if count < 3 {
		return 0, 0, ""
	}
	return char, count, trimmed[count:]
}

// splitFences cuts markdown at its code fences. An unterminated fence — which
// is what a reply looks like mid-stream — is treated as code to the end, so a
// block renders as a block from its first token rather than flashing in as
// prose and reflowing.
//
// A block is closed only by the fence that opened it, by CommonMark's rule:
// the same character, at least as many of them, and nothing after. Treating
// every fence-looking line as a toggle broke exactly the replies that most
// need a block to hold together — a model showing markdown about code fences
// wraps it in four backticks, and the three-backtick line inside flipped the
// rest of the block to prose, shifted the numbering every block after it is
// copied by, and cut the copied text short.
//
// The same rule gives a block its left edge: a fence indented some number of
// spaces — which is how a block sits inside a list item — has up to that many
// leading spaces taken off each line of its content. Kept, the indent
// rendered the block shifted and travelled with every line that was copied.
func splitFences(text string) []mdSegment {
	var segs []mdSegment
	var buf []string
	inCode := false
	lang := ""
	var openChar byte
	openLen, openIndent := 0, 0

	flush := func() {
		body := strings.Join(buf, "\n")
		buf = buf[:0]
		if inCode {
			segs = append(segs, mdSegment{code: true, lang: lang, body: body})
		} else if strings.TrimSpace(body) != "" {
			segs = append(segs, mdSegment{body: body})
		}
	}

	for _, line := range strings.Split(text, "\n") {
		char, count, rest := fenceRun(line)
		switch {
		case inCode:
			if count == 0 || char != openChar || count < openLen || strings.TrimSpace(rest) != "" {
				// Code — any other fence included.
				buf = append(buf, dedent(line, openIndent))
				continue
			}
			flush()
			inCode = false

		case count == 0:
			buf = append(buf, line)

		// A backtick fence cannot have a backtick in its info string; a line
		// like that is inline code that happens to start the line.
		case char == '`' && strings.Contains(rest, "`"):
			buf = append(buf, line)

		default:
			flush()
			inCode, openChar, openLen = true, char, count
			openIndent = len(line) - len(strings.TrimLeft(line, " "))
			// The info string may carry more than the language; the first
			// field is the part chroma understands.
			lang = ""
			if fields := strings.Fields(rest); len(fields) > 0 {
				lang = fields[0]
			}
		}
	}
	flush()
	return segs
}

// dedent removes up to n leading spaces from a line: never more than are
// there, and spaces only, so a line indented less than its fence — or with a
// tab — keeps everything that is not the fence's own indentation.
func dedent(line string, n int) string {
	i := 0
	for i < n && i < len(line) && line[i] == ' ' {
		i++
	}
	return line[i:]
}

// wrapInFence puts a code block's body back inside a backtick fence for the
// markdown renderer, choosing one the body cannot close: longer than any run
// of backticks that starts a line of it.
func wrapInFence(lang, body string) string {
	width := 3
	for _, line := range strings.Split(body, "\n") {
		if char, count, _ := fenceRun(line); char == '`' && count >= width {
			width = count + 1
		}
	}
	// A tilde fence's info string may hold a backtick; a backtick fence's may
	// not, and the renderer would stop seeing a fence at all.
	if strings.Contains(lang, "`") {
		lang = ""
	}
	fence := strings.Repeat("`", width)
	return fence + lang + "\n" + body + "\n" + fence
}

// renderRichText renders a model-side message, framing every fenced code
// block with a header that carries the copy control. Prose still goes through
// the markdown renderer exactly as before.
func (m *Model) renderRichText(text string) string {
	segs := splitFences(text)
	if len(segs) == 0 {
		return m.renderMarkdown(text)
	}

	parts := make([]string, 0, len(segs))
	for _, seg := range segs {
		if seg.code {
			parts = append(parts, m.renderCodeBlock(seg))
		} else {
			parts = append(parts, m.renderMarkdown(seg.body))
		}
	}
	return strings.Join(parts, "\n\n")
}

// renderCodeBlock frames one block: a rule naming the language and offering
// the copy control, the highlighted code, and a closing rule.
//
//	─ go ─────────────────────────────── ⧉ copy ──
//
// Blocks are numbered as they render via m.blockSeq, which is how the one
// whose control was just clicked knows to read "copied!" for a moment.
func (m *Model) renderCodeBlock(seg mdSegment) string {
	idx := m.blockSeq
	m.blockSeq++

	width := m.contentWidth()

	lang := seg.lang
	if lang == "" {
		lang = "code"
	}
	label := " " + lang + " "

	tail, tailStyle := " "+copyMarker+" ", styleStatusKey
	if idx == m.copiedBlock {
		tail, tailStyle = " "+copiedMarker+" ", styleWarn
	}

	header := styleFaint.Render(strings.Repeat("─", maxInt(1, width)))
	if rule := width - 3 - lipgloss.Width(label) - lipgloss.Width(tail); rule >= 1 {
		header = styleFaint.Render("─") + styleMuted.Render(label) +
			styleFaint.Render(strings.Repeat("─", rule)) +
			tailStyle.Render(tail) + styleFaint.Render("──")
	}

	// The fence goes back around the body so glamour applies its syntax
	// highlighting; the frame drawn here is only the furniture around it.
	body := m.renderMarkdown(wrapInFence(seg.lang, seg.body))
	footer := styleFaint.Render(strings.Repeat("─", maxInt(1, width)))

	// Glamour leaves a padded blank line under the header; the extra newline
	// gives the footer the same breathing room so the frame reads symmetric.
	return header + "\n" + body + "\n\n" + footer
}

// collectCodeBlocks lists every fenced block the transcript shows, in the
// order their headers appear — messages first, then the streaming reply. The
// click handler counts header lines to index into this list, so the walk here
// must mirror what conversation() renders.
func (m *Model) collectCodeBlocks() []mdSegment {
	var out []mdSegment
	appendFrom := func(text string) {
		for _, seg := range splitFences(text) {
			if seg.code {
				out = append(out, seg)
			}
		}
	}
	for _, msg := range m.sess.Messages {
		if msg.Role == client.RoleAssistant || msg.Role == client.RoleSystem {
			appendFrom(msg.Content)
		}
	}
	if m.streaming && m.streamBuf != "" {
		appendFrom(m.streamBuf)
	}
	return out
}

// countCodeBlocks is how many fenced blocks the model-side messages carry —
// the render sequence base for anything drawn after them.
func countCodeBlocks(msgs []client.Message) int {
	n := 0
	for _, msg := range msgs {
		if msg.Role != client.RoleAssistant && msg.Role != client.RoleSystem {
			continue
		}
		for _, seg := range splitFences(msg.Content) {
			if seg.code {
				n++
			}
		}
	}
	return n
}

// copyCodeBlock puts the idx-th block on the clipboard and flips its header
// control to "copied!" until the flash expires.
func (m *Model) copyCodeBlock(idx int) tea.Cmd {
	blocks := m.collectCodeBlocks()
	if idx < 0 || idx >= len(blocks) {
		return m.setStatus("no code block there", true)
	}
	body := blocks[idx].body
	if err := writeClipboard(body); err != nil {
		return m.setStatus("clipboard unavailable: "+err.Error(), true)
	}

	m.copiedBlock = idx
	m.copiedSeq++
	seq := m.copiedSeq
	// The header text lives inside cached message renders, so the cache has
	// to be rebuilt for the flash to show — and again when it reverts. Two
	// rebuilds per deliberate click is nothing; per-token would be the sin.
	m.rebuildCache()
	m.refreshViewport(true)

	lines := strings.Count(body, "\n") + 1
	return tea.Batch(
		m.setStatus(fmt.Sprintf("copied code block %d of %d · %d lines", idx+1, len(blocks), lines), false),
		tea.Tick(copiedFlash, func(time.Time) tea.Msg { return copiedExpiredMsg(seq) }),
	)
}

// copyLastCodeBlock is the keyboard path: the newest block is almost always
// the one just generated, which is the one worth a shortcut.
func (m *Model) copyLastCodeBlock() tea.Cmd {
	blocks := m.collectCodeBlocks()
	if len(blocks) == 0 {
		return m.setStatus("no code blocks yet", false)
	}
	return m.copyCodeBlock(len(blocks) - 1)
}

// clickTranscript maps a left click to the transcript line under it: a code
// header's copy control copies its block, and a click inside one of the
// user's own bubbles opens the full prompt in a popup.
func (m *Model) clickTranscript(x, y int) tea.Cmd {
	row := y - headerHeight
	if row < 0 || row >= m.viewport.Height {
		return nil
	}
	idx := m.viewport.YOffset + row
	if idx < 0 || idx >= len(m.paneLines) {
		return nil
	}

	line := ansi.Strip(m.paneLines[idx])
	if isCodeHeader(line) {
		return m.clickCodeHeader(line, idx, x)
	}
	if cmd, ok := m.clickOpens(idx, x); ok {
		return cmd
	}
	return m.clickBubble(idx, x)
}

func (m *Model) clickCodeHeader(line string, idx, x int) tea.Cmd {
	// Only the control itself is clickable, with a cell of slack either side;
	// a click on the rest of the rule is someone selecting text. A header
	// mid-flash says "copied!" instead — that one has nothing left to do.
	at := strings.Index(line, copyMarker)
	if at < 0 {
		return nil
	}
	col := lipgloss.Width(line[:at])
	if x < col-1 || x > col+lipgloss.Width(copyMarker)+1 {
		return nil
	}

	which := 0
	for i := 0; i < idx; i++ {
		if isCodeHeader(ansi.Strip(m.paneLines[i])) {
			which++
		}
	}
	return m.copyCodeBlock(which)
}

// clickBubble opens the popup when the click lands inside a user bubble — on
// its text or its border, not the empty space the right-aligned block pads
// itself with.
func (m *Model) clickBubble(idx, x int) tea.Cmd {
	msgIdx, ok := m.messageAt(idx)
	if !ok || m.sess.Messages[msgIdx].Role != client.RoleUser {
		return nil
	}

	line := ansi.Strip(m.paneLines[idx])
	left := lipgloss.Width(line) - lipgloss.Width(strings.TrimLeft(line, " "))
	right := lipgloss.Width(strings.TrimRight(line, " "))
	if x < left || x >= right {
		return nil
	}

	m.viewMsg = msgIdx
	m.attachScroll = 0
	return nil
}

// isCodeHeader recognises a rendered code block header, whichever label the
// control is showing. Requiring the rule at exactly the pane padding keeps a
// literal "⧉ copy" inside someone's message from miscounting the blocks:
// transcript text always sits deeper than the pane's own left edge.
func isCodeHeader(stripped string) bool {
	if !strings.HasPrefix(stripped, strings.Repeat(" ", uiPadX)+"─") {
		return false
	}
	return strings.Contains(stripped, copyMarker) || strings.Contains(stripped, copiedMarker)
}
