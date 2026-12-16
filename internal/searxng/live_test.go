package searxng

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/justin06lee/alpaca/internal/models"
)

// TestLiveInstallAndSearch installs SearXNG for real into a throwaway home,
// searches through it, and stops it. It downloads a few hundred megabytes,
// so it only runs with ALPACA_LIVE_SEARCH=1.
func TestLiveInstallAndSearch(t *testing.T) {
	if os.Getenv("ALPACA_LIVE_SEARCH") == "" {
		t.Skip("set ALPACA_LIVE_SEARCH=1 to install SearXNG for real")
	}
	t.Setenv("ALPACA_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	start := time.Now()
	last := ""
	err := Install(ctx, "alpaca/test", func(p models.Progress) {
		if p.Status != last {
			t.Logf("%5.1fs  %s %s", time.Since(start).Seconds(), p.Status, p.File)
			last = p.Status
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if !Installed() {
		t.Fatal("Install returned but Installed says no")
	}
	p, err := NewProvider()
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	results, err := p.Search(ctx, "go programming language", 5)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d results after %.1fs, first: %+v", len(results), time.Since(start).Seconds(), results[0])
	if len(results) == 0 {
		t.Fatal("no results")
	}
	if err := Install(ctx, "alpaca/test", nil); err != nil {
		t.Errorf("a second install: %v", err)
	}
}
