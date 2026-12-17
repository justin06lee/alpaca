package catalog

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/justin06lee/alpaca/internal/models"
)

func sample() *Catalog {
	return &Catalog{Models: []Entry{{
		Name: "qwen3-8b", Repo: "unsloth/Qwen3-8B-GGUF", Default: "Q4_K_M",
		Quants: []models.QuantGroup{{Quant: "Q4_K_M", Size: 5}, {Quant: "Q8_0", Size: 9}, {Quant: "UD-Q4_K_XL", Size: 6}},
	}}}
}

func TestFind(t *testing.T) {
	c := sample()
	for ref, want := range map[string]string{
		"qwen3-8b":            "hf.co/unsloth/Qwen3-8B-GGUF:Q4_K_M",
		"Qwen3-8B":            "hf.co/unsloth/Qwen3-8B-GGUF:Q4_K_M",
		"qwen3-8b:latest":     "hf.co/unsloth/Qwen3-8B-GGUF:Q4_K_M",
		"qwen3-8b:q8_0":       "hf.co/unsloth/Qwen3-8B-GGUF:Q8_0",
		"qwen3-8b:ud-q4_k_xl": "hf.co/unsloth/Qwen3-8B-GGUF:UD-Q4_K_XL",
	} {
		e, q, ok := c.Find(ref)
		if !ok || e.Ref(q) != want {
			t.Errorf("Find(%q) = %v %q", ref, ok, q)
		}
	}
	for _, ref := range []string{"qwen3", "qwen3-8b:q2_k", "llama3.2"} {
		if _, _, ok := c.Find(ref); ok {
			t.Errorf("Find(%q) found something", ref)
		}
	}
	e, _, _ := c.Find("qwen3-8b")
	if e.InstallName("Q4_K_M") != "qwen3-8b" || e.InstallName("Q8_0") != "qwen3-8b:q8_0" {
		t.Errorf("install names %q %q", e.InstallName("Q4_K_M"), e.InstallName("Q8_0"))
	}
}

func TestCandidate(t *testing.T) {
	for ref, want := range map[string]bool{
		"qwen3-8b": true, "llama3.2": true, "qwen3-8b:q8_0": true,
		"hf.co/x/y": false, "nanbeige/Nanbeige4.3-3B:bf16": false, "./m.gguf": false,
		"https://x/y.gguf": false, "ollama:qwen3": false,
	} {
		if Candidate(ref) != want {
			t.Errorf("Candidate(%q) = %v", ref, !want)
		}
	}
}

func TestLoadCachesAndFallsBack(t *testing.T) {
	t.Setenv("ALPACA_HOME", t.TempDir())
	hits := 0
	up := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if !up {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		json.NewEncoder(w).Encode(sample())
	}))
	defer srv.Close()
	t.Setenv("ALPACA_CATALOG", srv.URL+"/catalog.json")

	install, name, ok, err := Resolve(context.Background(), "qwen3-8b:q8_0", "test")
	if err != nil || !ok || install != "hf.co/unsloth/Qwen3-8B-GGUF:Q8_0" || name != "qwen3-8b:q8_0" {
		t.Fatalf("Resolve = %q %q %v %v", install, name, ok, err)
	}
	if _, _, _, err := Resolve(context.Background(), "qwen3-8b", "test"); err != nil || hits != 1 {
		t.Errorf("the day-old copy was not used: %d fetches, %v", hits, err)
	}

	// A stale copy is fetched again, and kept when the fetch fails.
	cache := filepath.Join(os.Getenv("ALPACA_HOME"), "catalog.json")
	old := time.Now().Add(-48 * time.Hour)
	os.Chtimes(cache, old, old)
	up = false
	if _, _, ok, err := Resolve(context.Background(), "qwen3-8b", "test"); err != nil || !ok || hits != 2 {
		t.Errorf("stale copy not used when the fetch failed: %d, %v, %v", hits, ok, err)
	}

	// A reference with a source of its own never fetches anything.
	if _, _, ok, _ := Resolve(context.Background(), "hf.co/a/b", "test"); ok || hits != 2 {
		t.Error("a full reference was looked up")
	}
}
