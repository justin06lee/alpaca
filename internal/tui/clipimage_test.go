package tui

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/justin06lee/alpaca/internal/client"
)

// stageClipImage stages path as a clipboard-style image chip, the way
// attachClipboard does once clipboardImage has produced a file.
func stageClipImage(t *testing.T, m *Model, path string) {
	t.Helper()
	att, err := newImageAttachment(path)
	if err != nil {
		t.Fatal(err)
	}
	att.temp = true
	att.name = "clipboard 8×8"
	m.attachments = append(m.attachments, att)
}

// A clipboard image lives in a temp file this app made, so removing its chip
// must remove the file; a dropped file is the user's own and must survive.
func TestClipboardTempFileFollowsItsChip(t *testing.T) {
	m := readyModel(t)
	temp := writeTestPNG(t, t.TempDir())
	stageClipImage(t, m, temp)

	m.Update(tea.KeyMsg{Type: tea.KeyUp})
	m.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	if _, err := os.Stat(temp); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("temp file survived its chip's deletion: %v", err)
	}

	dropped := writeTestPNG(t, t.TempDir())
	att, err := newImageAttachment(dropped)
	if err != nil {
		t.Fatal(err)
	}
	m.attachments = append(m.attachments, att)
	m.Update(tea.KeyMsg{Type: tea.KeyUp})
	m.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	if _, err := os.Stat(dropped); err != nil {
		t.Errorf("dropped file was deleted with its chip: %v", err)
	}
}

// Sending folds the image in as a note and cleans the temp file up.
func TestSendCleansUpClipboardTempFiles(t *testing.T) {
	m := readyModel(t)
	temp := writeTestPNG(t, t.TempDir())
	stageClipImage(t, m, temp)

	out := m.composeOutgoing("look at this")
	if !strings.Contains(out, "clipboard 8×8") {
		t.Errorf("outgoing message does not name the image:\n%s", out)
	}
	if len(m.attachments) != 0 {
		t.Errorf("%d attachments left after send, want 0", len(m.attachments))
	}
	if _, err := os.Stat(temp); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("temp file survived the send: %v", err)
	}
}

// The image popup offers o — the full-resolution escape hatch.
func TestImagePopupOffersOpen(t *testing.T) {
	m := readyModel(t)
	stageClipImage(t, m, writeTestPNG(t, t.TempDir()))

	m.Update(tea.KeyMsg{Type: tea.KeyUp})
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	view := stripANSI(m.View())
	if !strings.Contains(view, "o open full-res") {
		t.Errorf("image popup footer does not offer o:\n%s", view)
	}
	if !strings.Contains(view, "clipboard 8×8") {
		t.Errorf("image popup title does not name the image:\n%s", view)
	}
}

// clipBytesToFile must keep only real PNG bytes: both Linux clipboard tools
// print a human-readable error to stdout when the clipboard has no image.
func TestClipBytesToFileRejectsNonPNG(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.png")
	if err := clipBytesToFile(path, "echo", "no image available"); !errors.Is(err, errNoClipImage) {
		t.Errorf("error text accepted as an image: %v", err)
	}

	src := writeTestPNG(t, t.TempDir())
	if err := clipBytesToFile(path, "cat", src); err != nil {
		t.Errorf("real PNG rejected: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("PNG not written: %v", err)
	}
}

// A clipboard helper that never answers must not take the interface down
// with it: these run inside Update, so a hang there is a frozen terminal.
func TestClipboardHelperIsAbandonedAfterTheTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a sleep command")
	}
	old := clipTimeout
	clipTimeout = 100 * time.Millisecond
	defer func() { clipTimeout = old }()

	path := filepath.Join(t.TempDir(), "out.png")
	start := time.Now()
	err := clipBytesToFile(path, "sleep", "30")
	elapsed := time.Since(start)

	// Its own error, not "no image": the caller reports it instead of going
	// on to ask the same silent clipboard for text.
	if !errors.Is(err, errClipTimeout) {
		t.Errorf("err = %v, want the timeout", err)
	}
	if errors.Is(err, errNoClipImage) {
		t.Error("a timeout reads as an empty clipboard")
	}
	if elapsed > 10*time.Second {
		t.Errorf("gave up after %s, want it bounded by the timeout", elapsed)
	}
	if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("a file was written for a helper that never answered: %v", statErr)
	}

	// A helper that merely fails is still just "no image".
	if err := clipBytesToFile(path, "false"); !errors.Is(err, errNoClipImage) {
		t.Errorf("err = %v for a failing helper, want errNoClipImage", err)
	}
}

// The temp path goes into the PowerShell script as a single-quoted string:
// taken literally, backslashes and dollar signs included.
func TestPSQuoteIsLiteral(t *testing.T) {
	cases := map[string]string{
		`C:\Users\me\AppData\Local\Temp\alpaca-clipboard-1.png`: `'C:\Users\me\AppData\Local\Temp\alpaca-clipboard-1.png'`,
		`C:\Users\$env:USERNAME\x.png`:                          `'C:\Users\$env:USERNAME\x.png'`,
		"C:\\Users\\a`b\\x.png":                                 "'C:\\Users\\a`b\\x.png'",
		`C:\Users\O'Brien\x.png`:                                `'C:\Users\O''Brien\x.png'`,
		`C:\Users\O’Brien\x.png`:                                `'C:\Users\O’’Brien\x.png'`,
		`it's "quoted"`:                                         `'it''s "quoted"'`,
		``:                                                      `''`,
	}
	for in, want := range cases {
		if got := psQuote(in); got != want {
			t.Errorf("psQuote(%q) = %s, want %s", in, got, want)
		}
	}

	// In the script: one pair of single quotes around the path, backslashes
	// as written — %q used to double them — and no double-quoted string for
	// PowerShell to expand.
	path := `C:\Users\me\Temp\clip.png`
	script := windowsClipScript(path)
	if !strings.Contains(script, `$i.Save('`+path+`',`) {
		t.Errorf("script does not carry the path literally:\n%s", script)
	}
	if strings.Contains(script, `"`) {
		t.Errorf("script still has a double-quoted string:\n%s", script)
	}
}

// fakeClipboard stands a pretend clipboard in for the real one for the length
// of a test, with a short timeout. It returns what was last written.
func fakeClipboard(t *testing.T, write func(string) error, read func() (string, error)) {
	t.Helper()
	oldWrite, oldRead, oldTimeout := clipWrite, clipRead, clipTimeout
	clipWrite, clipRead, clipTimeout = write, read, 100*time.Millisecond
	t.Cleanup(func() { clipWrite, clipRead, clipTimeout = oldWrite, oldRead, oldTimeout })
}

// Every copy in the interface goes through the text clipboard, synchronously,
// inside Update — and the library behind it shells out with no timeout. A
// clipboard that never answers must cost a status line, not the terminal.
func TestTextClipboardIsAbandonedAfterTheTimeout(t *testing.T) {
	// Released at the end so the abandoned goroutines can finish.
	hung := make(chan struct{})
	t.Cleanup(func() { close(hung) })
	fakeClipboard(t,
		func(string) error { <-hung; return nil },
		func() (string, error) { <-hung; return "too late", nil },
	)

	start := time.Now()
	if err := writeClipboard("text"); !errors.Is(err, errClipTimeout) {
		t.Errorf("hung write returned %v, want the timeout", err)
	}
	text, err := readClipboard()
	if !errors.Is(err, errClipTimeout) || text != "" {
		t.Errorf("hung read returned %q, %v; want nothing and the timeout", text, err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("two hung calls took %s, want each bounded by the timeout", elapsed)
	}

	// What the user sees: an error on the status bar, and the interface back.
	m := readyModel(t)
	m.sess.Append(client.Message{Role: client.RoleAssistant, Content: "a reply"})
	m.copyLastReply()
	if !m.statusErr || m.status != "clipboard unavailable: "+errClipTimeout.Error() {
		t.Errorf("status = %q (err=%v), want the timeout reported", m.status, m.statusErr)
	}
}

// A clipboard that answers is passed straight through, results and ordinary
// errors alike.
func TestTextClipboardPassesThrough(t *testing.T) {
	var held string
	fakeClipboard(t,
		func(text string) error { held = text; return nil },
		func() (string, error) { return held, nil },
	)

	if err := writeClipboard("hello"); err != nil {
		t.Fatalf("writeClipboard: %v", err)
	}
	if text, err := readClipboard(); err != nil || text != "hello" {
		t.Errorf("readClipboard = %q, %v; want what was written", text, err)
	}

	// Each way of copying lands on the clipboard through the same door.
	m := readyModel(t)
	m.sess.Append(client.Message{Role: client.RoleAssistant, Content: "Here:\n```go\na := 1\n```"})
	m.rebuildCache()
	m.refreshViewport(true)

	m.copyLastReply()
	if held != "Here:\n```go\na := 1\n```" || m.statusErr {
		t.Errorf("ctrl+y put %q on the clipboard (status %q)", held, m.status)
	}
	m.copyLastCodeBlock()
	if held != "a := 1" || m.statusErr {
		t.Errorf("ctrl+g put %q on the clipboard (status %q)", held, m.status)
	}
	m.attachments = []attachment{{kind: attachText, content: "pasted\ntext", lines: 2}}
	m.viewAttach = 0
	m.handlePopupKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
	if held != "pasted\ntext" || m.statusErr {
		t.Errorf("y in the popup put %q on the clipboard (status %q)", held, m.status)
	}

	broken := errors.New("no clipboard utilities available")
	fakeClipboard(t,
		func(string) error { return broken },
		func() (string, error) { return "", broken },
	)
	if err := writeClipboard("x"); !errors.Is(err, broken) {
		t.Errorf("write error = %v, want the library's own", err)
	}
	if _, err := readClipboard(); !errors.Is(err, broken) {
		t.Errorf("read error = %v, want the library's own", err)
	}
	m.copyLastReply()
	if !m.statusErr || m.status != "clipboard unavailable: no clipboard utilities available" {
		t.Errorf("status = %q, want the ordinary failure worded as before", m.status)
	}
}
