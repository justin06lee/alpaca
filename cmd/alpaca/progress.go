package main

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/models"
	"golang.org/x/term"
)

// progressPrinter shows an install's progress.
//
// On a terminal it draws one live line per step: a bar that fills in the
// accent colour while a file downloads, with the percentage, the bytes, the
// rate and the time left, and a spinner with the seconds so far for a step
// of unknown size. A finished step keeps its line, ticked off.
//
// Anywhere else — a pipe, a log, a test — it prints plain lines instead: one
// per step, and for a download one every couple of seconds, so the output
// still shows the install moving without control characters in it.
type progressPrinter struct {
	w io.Writer
	// upToDate records that the install found nothing to do.
	upToDate bool

	lastBytes  int64
	lastStatus string
	lastFile   string
	lastLine   time.Time
	started    time.Time
	startBytes int64

	live *liveLine
}

func newProgressPrinter(w io.Writer) *progressPrinter {
	p := &progressPrinter{w: w}
	if f, ok := w.(*os.File); ok && isTerminal(f) && os.Getenv("TERM") != "dumb" {
		p.live = newLiveLine(f)
	}
	return p
}

const progressEvery = 2 * time.Second

// heartbeat matches the elapsed-seconds updates a long step sends: the same
// step still going, not a new one.
var heartbeat = regexp.MustCompile(`^\d+s$`)

func (p *progressPrinter) report(ev models.Progress) {
	if p.live != nil {
		if ev.Status == "up to date" {
			p.upToDate = true
		}
		p.live.report(ev)
		return
	}
	now := time.Now()
	changed := ev.Status != p.lastStatus || ev.File != p.lastFile
	if changed {
		p.lastStatus, p.lastFile = ev.Status, ev.File
		p.started, p.startBytes = now, ev.Completed
	}
	switch ev.Status {
	case "downloading", "copying":
		done := ev.Total > 0 && ev.Completed >= ev.Total
		if !changed && (ev.Completed == p.lastBytes || (!done && now.Sub(p.lastLine) < progressEvery)) {
			return
		}
		p.lastLine, p.lastBytes = now, ev.Completed
		fmt.Fprintf(p.w, "  %s %s  %s\n", ev.Status, ev.File, transferLine(ev, now.Sub(p.started), ev.Completed-p.startBytes))
	case "installed", "success":
		// The caller prints its own summary.
	case "up to date":
		p.upToDate = true
		fmt.Fprintf(p.w, "  already installed, nothing to do\n")
	default:
		if !changed {
			return
		}
		p.lastLine = now
		if ev.File != "" {
			fmt.Fprintf(p.w, "  %s %s\n", ev.Status, ev.File)
		} else {
			fmt.Fprintf(p.w, "  %s\n", ev.Status)
		}
	}
}

// finish ends the install's output: the live line is ticked off, or marked
// failed when err says it did. Plain output has nothing to end.
func (p *progressPrinter) finish(err error) {
	if p.live != nil {
		p.live.finish(err)
	}
}

// transferLine is "1.2 GB / 8.3 GB  14%  42.0 MB/s  2m50s left".
func transferLine(ev models.Progress, elapsed time.Duration, moved int64) string {
	parts := []string{client.HumanBytes(ev.Completed)}
	if ev.Total > 0 {
		parts[0] += " / " + client.HumanBytes(ev.Total)
		parts = append(parts, fmt.Sprintf("%d%%", ev.Completed*100/ev.Total))
	}
	if rate := rateOf(elapsed, moved); rate > 0 {
		parts = append(parts, client.HumanBytes(int64(rate))+"/s")
		if ev.Total > ev.Completed {
			parts = append(parts, timeLeft(ev.Total-ev.Completed, rate)+" left")
		}
	}
	return strings.Join(parts, "  ")
}

func rateOf(elapsed time.Duration, moved int64) float64 {
	if elapsed <= time.Second || moved <= 0 {
		return 0
	}
	return float64(moved) / elapsed.Seconds()
}

func timeLeft(remaining int64, rate float64) string {
	return (time.Duration(float64(remaining)/rate) * time.Second).Round(time.Second).String()
}

// --- the live line ----------------------------------------------------------

// liveFrame is how often the live line repaints: often enough for the
// spinner to turn smoothly and the clock to tick.
const liveFrame = 100 * time.Millisecond

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// liveLine is the one line an install redraws in place.
type liveLine struct {
	f *os.File

	accent, faint, muted, bad lipgloss.Style

	mu      sync.Mutex
	active  bool
	ev      models.Progress
	started time.Time
	// startBytes is what was already there when the step began — a resumed
	// download's earlier part — so the rate counts only this run's bytes.
	startBytes int64
	frame      int
	stop       chan struct{}
	stopped    chan struct{}
}

func newLiveLine(f *os.File) *liveLine {
	r := lipgloss.NewRenderer(f)
	l := &liveLine{
		f:      f,
		accent: r.NewStyle().Foreground(lipgloss.Color("#E0A177")),
		faint:  r.NewStyle().Foreground(lipgloss.Color("#4A4440")),
		muted:  r.NewStyle().Foreground(lipgloss.Color("#9A928B")),
		bad:    r.NewStyle().Foreground(lipgloss.Color("#E07777")),
	}
	return l
}

func (l *liveLine) report(ev models.Progress) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if heartbeat.MatchString(ev.File) {
		// A long step's own clock; the line keeps one already.
		ev.File = ""
		if l.active && ev.Status == l.ev.Status {
			ev.File = l.ev.File
		}
	}
	same := l.active && ev.Status == l.ev.Status && ev.File == l.ev.File
	switch ev.Status {
	case "installed", "success":
		l.endLocked("✓")
		return
	case "up to date":
		l.endLocked("✓")
		fmt.Fprintf(l.f, "  %s already installed, nothing to do\n", l.accent.Render("✓"))
		return
	}
	if !same {
		l.endLocked("✓")
		l.active = true
		l.started = time.Now()
		l.startBytes = ev.Completed
		l.ensureTickerLocked()
	}
	l.ev = ev
	l.drawLocked()
}

// ensureTickerLocked starts the repaint loop, once.
func (l *liveLine) ensureTickerLocked() {
	if l.stop != nil {
		return
	}
	l.stop, l.stopped = make(chan struct{}), make(chan struct{})
	go func(stop, stopped chan struct{}) {
		defer close(stopped)
		t := time.NewTicker(liveFrame)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				l.mu.Lock()
				if l.active {
					l.frame++
					l.drawLocked()
				}
				l.mu.Unlock()
			}
		}
	}(l.stop, l.stopped)
}

func (l *liveLine) finish(err error) {
	l.mu.Lock()
	mark := "✓"
	if err != nil {
		mark = "✗"
	}
	l.endLocked(mark)
	stop, stopped := l.stop, l.stopped
	l.stop, l.stopped = nil, nil
	l.mu.Unlock()
	if stop != nil {
		close(stop)
		<-stopped
	}
}

// endLocked turns the live line into a finished one and moves below it.
func (l *liveLine) endLocked(mark string) {
	if !l.active {
		return
	}
	l.active = false
	style := l.accent
	if mark != "✓" {
		style = l.bad
	}
	elapsed := time.Since(l.started)
	var line string
	if isTransfer(l.ev) {
		size := l.ev.Total
		if mark == "✓" || size <= 0 {
			size = maxInt64(size, l.ev.Completed)
		}
		detail := client.HumanBytes(size)
		if mark != "✓" {
			detail = bytesOrZero(l.ev.Completed) + " of " + client.HumanBytes(l.ev.Total)
		}
		if elapsed >= time.Second {
			detail += "  in " + elapsed.Round(time.Second).String()
		}
		line = "  " + style.Render(mark) + " " + stepLabel(l.ev) + "  " + l.muted.Render(detail)
	} else {
		line = "  " + style.Render(mark) + " " + stepLabel(l.ev)
		if elapsed >= time.Second {
			line += "  " + l.muted.Render(elapsed.Round(time.Second).String())
		}
	}
	fmt.Fprint(l.f, "\r"+ansi.Truncate(line, l.width(), "…")+"\x1b[K\n")
}

func (l *liveLine) width() int {
	w, _, err := term.GetSize(int(l.f.Fd()))
	if err != nil || w <= 0 {
		return 80
	}
	return w
}

func isTransfer(ev models.Progress) bool {
	return ev.Total > 0 && (ev.Status == "downloading" || ev.Status == "copying" || ev.Status == "linking")
}

// stepLabel names a step: the file for a transfer, the phrase and its
// subject otherwise.
func stepLabel(ev models.Progress) string {
	if isTransfer(ev) && ev.File != "" {
		return ev.File
	}
	if ev.File != "" {
		return ev.Status + " " + ev.File
	}
	return ev.Status
}

// drawLocked paints the current step over the line.
func (l *liveLine) drawLocked() {
	width := l.width()
	elapsed := time.Since(l.started)
	var line string
	if isTransfer(l.ev) {
		line = l.barLine(width, elapsed)
	} else {
		spin := l.accent.Render(spinnerFrames[l.frame%len(spinnerFrames)])
		line = "  " + spin + " " + stepLabel(l.ev)
		if elapsed >= time.Second {
			line += "  " + l.muted.Render(elapsed.Round(time.Second).String())
		}
	}
	fmt.Fprint(l.f, "\r"+ansi.Truncate(line, width-1, "…")+"\x1b[K")
}

// barLine is "  model.gguf  ━━━━━━━━──────  58%  11.2 GB / 19.3 GB  41 MB/s  3m12s left".
func (l *liveLine) barLine(width int, elapsed time.Duration) string {
	ev := l.ev
	frac := float64(ev.Completed) / float64(ev.Total)
	if frac > 1 {
		frac = 1
	}
	stats := []string{fmt.Sprintf("%3d%%", int(frac*100)),
		bytesOrZero(ev.Completed) + " / " + client.HumanBytes(ev.Total)}
	if rate := rateOf(elapsed, ev.Completed-l.startBytes); rate > 0 {
		stats = append(stats, client.HumanBytes(int64(rate))+"/s")
		if ev.Total > ev.Completed {
			stats = append(stats, timeLeft(ev.Total-ev.Completed, rate)+" left")
		}
	}
	tail := strings.Join(stats, "  ")
	name := stepLabel(ev)
	if n := []rune(name); len(n) > 36 {
		name = string(n[:35]) + "…"
	}
	room := width - 1 - 2 - lipgloss.Width(name) - 2 - 2 - lipgloss.Width(tail)
	if room < 8 {
		// Too narrow for a bar: the numbers alone.
		return "  " + name + "  " + l.muted.Render(tail)
	}
	bar := room
	if bar > 40 {
		bar = 40
	}
	filled := int(frac*float64(bar) + 0.5)
	return "  " + name + "  " +
		l.accent.Render(strings.Repeat("━", filled)) +
		l.faint.Render(strings.Repeat("─", bar-filled)) +
		"  " + l.muted.Render(tail)
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// bytesOrZero is HumanBytes, but says "0 B" rather than "-" for nothing yet.
func bytesOrZero(n int64) string {
	if n <= 0 {
		return "0 B"
	}
	return client.HumanBytes(n)
}
