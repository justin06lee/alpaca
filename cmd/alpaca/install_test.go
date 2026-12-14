package main

import (
	"strings"
	"testing"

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
