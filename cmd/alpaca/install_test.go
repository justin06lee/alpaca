package main

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/justin06lee/alpaca/internal/models"
)

func TestProgressPrinterPrintsPlainLinesOnce(t *testing.T) {
	var out strings.Builder
	p := newProgressPrinter(&out)
	p.report(models.Progress{Status: "resolving", File: "llama3.2:latest"})
	p.report(models.Progress{Status: "resolving", File: "llama3.2:latest"})
	p.report(models.Progress{Status: "downloading", File: "model.gguf", Completed: 10, Total: 100})
	p.report(models.Progress{Status: "downloading", File: "model.gguf", Completed: 20, Total: 100})
	p.report(models.Progress{Status: "downloading", File: "model.gguf", Completed: 100, Total: 100})
	p.report(models.Progress{Status: "downloading", File: "model.gguf", Completed: 100, Total: 100})
	p.report(models.Progress{Status: "verifying", File: "model.gguf"})
	p.report(models.Progress{Status: "installed", File: "llama3.2:latest"})

	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	want := []string{
		"  resolving llama3.2:latest",
		"  downloading model.gguf  10 B / 100 B  10%",
		"  downloading model.gguf  100 B / 100 B  100%",
		"  verifying model.gguf",
	}
	if len(lines) != len(want) {
		t.Fatalf("lines =\n%s", out.String())
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Errorf("line %d = %q, want %q", i, lines[i], want[i])
		}
	}
	if p.upToDate {
		t.Error("a real install reported as up to date")
	}

	p = newProgressPrinter(&out)
	p.report(models.Progress{Status: "up to date", File: "x"})
	if !p.upToDate {
		t.Error("up to date not noticed")
	}
}

// On a terminal each step is one line redrawn in place: a bar while a file
// downloads, ticked off when the next step starts.
func TestLiveLineDrawsABarAndTicksStepsOff(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	l := newLiveLine(w)
	l.report(models.Progress{Status: "resolving", File: "hf.co/x/y"})
	l.report(models.Progress{Status: "downloading", File: "model.gguf", Completed: 0, Total: 1000})
	l.report(models.Progress{Status: "downloading", File: "model.gguf", Completed: 500, Total: 1000})
	l.report(models.Progress{Status: "downloading", File: "model.gguf", Completed: 1000, Total: 1000})
	l.report(models.Progress{Status: "verifying", File: "model.gguf"})
	l.report(models.Progress{Status: "verifying", File: "3s"})
	l.finish(nil)
	w.Close()
	raw, _ := io.ReadAll(r)
	out := ansi.Strip(string(raw))

	if !strings.Contains(out, "━") || !strings.Contains(out, " 50%") {
		t.Errorf("no half-full bar drawn:\n%q", out)
	}
	// Every redraw starts at the line's beginning; finished steps end it.
	finished := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(finished) != 3 {
		t.Fatalf("want 3 finished steps, got %d:\n%q", len(finished), out)
	}
	for i, want := range []string{"✓ resolving hf.co/x/y", "✓ model.gguf  1.0 kB", "✓ verifying model.gguf"} {
		last := finished[i][strings.LastIndex(finished[i], "\r")+1:]
		if !strings.Contains(last, want) {
			t.Errorf("step %d ends as %q, want %q in it", i, last, want)
		}
	}
}

func TestLiveLineMarksAFailedStep(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	l := newLiveLine(w)
	l.report(models.Progress{Status: "downloading", File: "model.gguf", Completed: 300, Total: 1000})
	l.finish(errors.New("connection reset"))
	w.Close()
	raw, _ := io.ReadAll(r)
	out := ansi.Strip(string(raw))
	if !strings.Contains(out, "✗ model.gguf  300 B of 1.0 kB") {
		t.Errorf("failed download not marked:\n%q", out)
	}
}
