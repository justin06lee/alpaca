package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/atotto/clipboard"
)

// errNoClipImage means the clipboard holds no image — not a failure, just
// nothing for the image path to do; the caller falls back to text.
var errNoClipImage = errors.New("no image on the clipboard")

// errClipTimeout means the clipboard never answered. It is a failure in its
// own right rather than another "no image": falling back to a text paste
// would only ask the same silent clipboard a second question.
var errClipTimeout = errors.New("the clipboard did not respond")

// clipTimeout bounds every trip to the clipboard, images and text alike. They
// are made synchronously inside Update, and a clipboard waits on whichever
// program owns the selection — an unresponsive one (xclip against a hung X
// client is the classic) used to freeze the whole interface with no way out
// but killing the terminal. A healthy clipboard answers in milliseconds. A
// variable so tests can shorten it.
var clipTimeout = 5 * time.Second

// The library calls behind the text clipboard. Variables so tests can stand
// in a clipboard that is slow or broken without touching the real one.
var (
	clipWrite = clipboard.WriteAll
	clipRead  = clipboard.ReadAll
)

// writeClipboard puts text on the OS clipboard, giving up after clipTimeout.
//
// The library shells out — pbcopy, xclip, wl-copy — and offers no way to
// cancel, so the call runs in a goroutine and a timeout simply stops waiting
// for it. The goroutine is abandoned to finish whenever its helper does, or
// never; the result channel is buffered so that it can always deliver and
// exit rather than block on a receiver that has gone.
func writeClipboard(text string) error {
	done := make(chan error, 1)
	write := clipWrite
	go func() { done <- write(text) }()

	timer := time.NewTimer(clipTimeout)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		return errClipTimeout
	}
}

// readClipboard returns the text on the OS clipboard, giving up after
// clipTimeout the same way writeClipboard does.
func readClipboard() (string, error) {
	type result struct {
		text string
		err  error
	}
	done := make(chan result, 1)
	read := clipRead
	go func() {
		text, err := read()
		done <- result{text, err}
	}()

	timer := time.NewTimer(clipTimeout)
	defer timer.Stop()
	select {
	case r := <-done:
		return r.text, r.err
	case <-timer.C:
		return "", errClipTimeout
	}
}

// runClipTool runs a clipboard helper to completion, or until clipTimeout,
// and returns what it printed.
func runClipTool(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), clipTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...)
	// Killing the helper is not always the end of it: a child it left behind
	// can keep the output pipe open, and Output would go on waiting for that.
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, errClipTimeout
	}
	return out, err
}

// clipboardImage reads an image off the OS clipboard into a temporary PNG and
// returns its path. It exists because a terminal paste can never deliver one:
// bracketed paste carries text only, so an image sitting on the clipboard
// reaches the app by asking the OS directly, not by waiting for the terminal.
func clipboardImage() (string, error) {
	f, err := os.CreateTemp("", "alpaca-clipboard-*.png")
	if err != nil {
		return "", err
	}
	f.Close()
	path := f.Name()

	if err := readClipImageInto(path); err != nil {
		os.Remove(path)
		return "", err
	}
	if info, err := os.Stat(path); err != nil || info.Size() == 0 {
		os.Remove(path)
		return "", errNoClipImage
	}
	return path, nil
}

func readClipImageInto(path string) error {
	switch runtime.GOOS {
	case "darwin":
		return darwinClipImage(path)
	case "windows":
		return windowsClipImage(path)
	default:
		return linuxClipImage(path)
	}
}

// darwinClipImage asks AppleScript for the clipboard as PNG data — the class
// screenshots and browser-copied images arrive under. Anything else makes the
// coercion error, which reads as "no image here".
func darwinClipImage(path string) error {
	script := fmt.Sprintf(`set fh to open for access POSIX file %q with write permission
set eof fh to 0
write (the clipboard as «class PNGf») to fh
close access fh`, path)
	if _, err := runClipTool("osascript", "-e", script); err != nil {
		return clipToolFailure(err)
	}
	return nil
}

// clipToolFailure reads a helper's error: a timeout stays a timeout, and
// anything else is the helper's way of saying there is no image to give.
func clipToolFailure(err error) error {
	if errors.Is(err, errClipTimeout) {
		return err
	}
	return errNoClipImage
}

// linuxClipImage reads through wl-paste on Wayland and xclip on X11. Missing
// tools are reported by name: "no image" would send someone hunting a
// clipboard problem when the fix is one package install.
func linuxClipImage(path string) error {
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		if _, err := exec.LookPath("wl-paste"); err != nil {
			return errors.New("image paste needs wl-clipboard (provides wl-paste)")
		}
		return clipBytesToFile(path, "wl-paste", "--type", "image/png")
	}
	if _, err := exec.LookPath("xclip"); err != nil {
		return errors.New("image paste needs xclip")
	}
	return clipBytesToFile(path, "xclip", "-selection", "clipboard", "-t", "image/png", "-o")
}

// clipBytesToFile runs a clipboard reader and keeps its stdout when it is
// actually a PNG — both tools print an error message to stdout when the
// clipboard holds no image of the requested type.
func clipBytesToFile(path, name string, args ...string) error {
	out, err := runClipTool(name, args...)
	if err != nil {
		return clipToolFailure(err)
	}
	if !bytes.HasPrefix(out, []byte("\x89PNG")) {
		return errNoClipImage
	}
	return os.WriteFile(path, out, 0o600)
}

// windowsClipImage goes through PowerShell's clipboard API.
func windowsClipImage(path string) error {
	if _, err := runClipTool("powershell", "-NoProfile", "-Command", windowsClipScript(path)); err != nil {
		return clipToolFailure(err)
	}
	return nil
}

// windowsClipScript is the PowerShell that saves the clipboard image to path.
func windowsClipScript(path string) string {
	return `Add-Type -AssemblyName System.Windows.Forms,System.Drawing; ` +
		`$i=[System.Windows.Forms.Clipboard]::GetImage(); ` +
		`if($i -eq $null){exit 1}; ` +
		`$i.Save(` + psQuote(path) + `,[System.Drawing.Imaging.ImageFormat]::Png)`
}

// psQuote writes s as a PowerShell single-quoted string, the one kind
// PowerShell takes literally: no escape character, no $variable or $(...)
// expansion. The path used to go into a double-quoted string by way of Go's
// %q, which is wrong twice over — %q doubles every backslash, and PowerShell,
// having no backslash escape, kept them all; and a $ or backtick in the path
// (a user name is enough) was expanded.
//
// The only thing that needs care inside single quotes is a single quote,
// written twice — and PowerShell accepts the typographic ones as quotes too.
func psQuote(s string) string {
	var b strings.Builder
	b.WriteByte('\'')
	for _, r := range s {
		switch r {
		case '\'', '‘', '’', '‚', '‛':
			b.WriteRune(r)
		}
		b.WriteRune(r)
	}
	b.WriteByte('\'')
	return b.String()
}

// openInViewer hands a file to the platform's opener — the full-resolution
// counterpart to the half-block preview in the popup.
func openInViewer(path string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", path)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", path)
	default:
		cmd = exec.Command("xdg-open", path)
	}
	return startAndReap(cmd)
}

// startAndReap launches a command that is meant to outlive the call. It is
// not waited on here — an opener may stay up as long as the viewer does — but
// it must be waited on by someone: a child that is never reaped stays in the
// process table as a zombie for the rest of the session, one for every image
// opened.
func startAndReap(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
