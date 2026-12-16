package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	defaultTimeout = 2 * time.Minute
	maxTimeout     = 10 * time.Minute
	// outputHead and outputTail are how much of a command's output the
	// model sees: the start, which says what ran, and the end, which says
	// how it went.
	outputHead = 4 << 10
	outputTail = 12 << 10
	// detailLines is how much of the output the transcript shows.
	detailLines = 6
)

func (w *Workspace) planRun(p *Plan) {
	command, ok := p.str("command")
	if !ok || strings.TrimSpace(command) == "" {
		p.Err = errors.New("`command` is required")
		return
	}
	p.Ask = true
	p.Title = "run " + firstLine(command)
	p.Preview = "$ " + command
}

func (w *Workspace) runCommand(ctx context.Context, p Plan) Result {
	command, _ := p.str("command")
	timeout := time.Duration(p.num("timeout_seconds", int(defaultTimeout.Seconds()))) * time.Second
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	if timeout > maxTimeout {
		timeout = maxTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := shell(command)
	cmd.Dir = w.Root
	// Nothing should wait on a terminal nobody is looking at.
	cmd.Env = append(os.Environ(), "PAGER=cat", "GIT_PAGER=cat", "GIT_TERMINAL_PROMPT=0")
	out := &capped{}
	cmd.Stdout, cmd.Stderr = out, out
	ownGroup(cmd)
	cmd.WaitDelay = 2 * time.Second

	start := time.Now()
	if err := cmd.Start(); err != nil {
		return failure(err)
	}
	// Stop the whole group when the context ends.
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			stop(cmd)
		case <-done:
		}
	}()
	err := cmd.Wait()
	close(done)
	took := time.Since(start).Round(100 * time.Millisecond)

	code := 0
	var exit *exec.ExitError
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		code = -1
	case ctx.Err() != nil:
		return Result{Output: "Error: stopped by the user.", Summary: "stopped", Failed: true, Detail: tail(out.String(), detailLines)}
	case errors.As(err, &exit):
		code = exit.ExitCode()
	case err != nil:
		return failure(err)
	}

	text := out.String()
	var b strings.Builder
	b.WriteString(text)
	if text != "" && !strings.HasSuffix(text, "\n") {
		b.WriteString("\n")
	}
	summary := fmt.Sprintf("exit %d", code)
	if code == -1 {
		fmt.Fprintf(&b, "[timed out after %s]", timeout)
		summary = "timed out"
	} else {
		fmt.Fprintf(&b, "[exit code %d]", code)
	}
	if took >= time.Second {
		summary += " · " + took.String()
	}
	return Result{Output: b.String(), Summary: summary, Detail: tail(text, detailLines), Failed: code != 0}
}

// capped keeps the head and the tail of what is written to it.
type capped struct {
	mu      sync.Mutex
	head    []byte
	tail    []byte
	dropped int
}

func (c *capped) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(p)
	if room := outputHead - len(c.head); room > 0 {
		take := minInt(room, len(p))
		c.head = append(c.head, p[:take]...)
		p = p[take:]
	}
	c.tail = append(c.tail, p...)
	if over := len(c.tail) - outputTail; over > 0 {
		c.dropped += over
		c.tail = append(c.tail[:0], c.tail[over:]...)
	}
	return n, nil
}

func (c *capped) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dropped == 0 {
		return string(c.head) + string(c.tail)
	}
	return string(c.head) + fmt.Sprintf("\n[… %d bytes of output cut …]\n", c.dropped) + string(c.tail)
}

// tail is the last n non-empty lines of s.
func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n")
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i] + " …"
	}
	return s
}
