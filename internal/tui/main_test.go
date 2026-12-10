package tui

import (
	"os"
	"sync"
	"testing"
)

// memClipboard is the clipboard the whole test run uses instead of the
// operating system's. Copying is all over this package's tests, and through
// the real thing every `go test` replaced whatever the person at the keyboard
// had copied — and failed outright on a machine with no clipboard utility, a
// CI runner or a bare container, for reasons that had nothing to do with the
// code under test.
type memClipboard struct {
	mu   sync.Mutex
	text string
}

func (c *memClipboard) write(text string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.text = text
	return nil
}

func (c *memClipboard) read() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.text, nil
}

// last is what was most recently copied, for tests that care what landed on
// the clipboard and not only what the status bar said about it.
func (c *memClipboard) last() string {
	text, _ := c.read()
	return text
}

var testClip = &memClipboard{}

func TestMain(m *testing.M) {
	clipWrite, clipRead = testClip.write, testClip.read
	os.Exit(m.Run())
}

// The guard on the guard: if the swap in TestMain ever stops happening, this
// is the test that says so, rather than somebody's clipboard.
func TestSuiteUsesTheInMemoryClipboard(t *testing.T) {
	const sentinel = "written by TestSuiteUsesTheInMemoryClipboard"
	if err := writeClipboard(sentinel); err != nil {
		t.Fatalf("writeClipboard: %v", err)
	}
	if got := testClip.last(); got != sentinel {
		t.Fatalf("a copy did not land on the test clipboard (it holds %q): the suite is writing to the real one", got)
	}
	if got, err := readClipboard(); err != nil || got != sentinel {
		t.Errorf("readClipboard = %q, %v; want it read from the test clipboard", got, err)
	}
}
