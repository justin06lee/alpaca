// Package catalog is alpaca's list of models worth running: GGUF builds on
// Hugging Face, gathered by cmd/catalog, published with alpaca's website,
// and read here so `alpaca run qwen3-8b` knows where qwen3-8b lives.
//
// The list is fetched only to resolve a name an install was asked for, and
// kept for a day; nothing else about the machine is sent.
package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/justin06lee/alpaca/internal/atomicfile"
	"github.com/justin06lee/alpaca/internal/config"
	"github.com/justin06lee/alpaca/internal/models"
)

// DefaultURL is where the catalogue is published, beside the website.
const DefaultURL = "https://justin06lee.github.io/alpaca/catalog.json"

// maxAge is how long a fetched catalogue is used before it is fetched again.
const maxAge = 24 * time.Hour

// Catalog is the published list.
type Catalog struct {
	Generated time.Time `json:"generated"`
	Models    []Entry   `json:"models"`
}

// Entry is one model.
type Entry struct {
	// Name is what to type: alpaca run <name>.
	Name    string `json:"name"`
	Title   string `json:"title"`
	Family  string `json:"family,omitempty"`
	Summary string `json:"summary,omitempty"`
	// Repo is the Hugging Face repository the weights come from, and Base
	// the model they were quantized from.
	Repo   string `json:"repo"`
	Author string `json:"author"`
	Base   string `json:"base,omitempty"`

	Params       string   `json:"params,omitempty"`
	ParamCount   int64    `json:"param_count,omitempty"`
	Architecture string   `json:"architecture,omitempty"`
	Context      int      `json:"context,omitempty"`
	License      string   `json:"license,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`

	Downloads int64     `json:"downloads"`
	Likes     int64     `json:"likes"`
	Updated   time.Time `json:"updated"`

	Quants []models.QuantGroup `json:"quants"`
	// Default is the quantization `alpaca run <name>` installs.
	Default string `json:"default"`
	// Alternatives are other repositories with builds of the same model.
	Alternatives []Alternative `json:"alternatives,omitempty"`
}

// Alternative is another build of a model.
type Alternative struct {
	Repo      string `json:"repo"`
	Downloads int64  `json:"downloads"`
}

// Find looks a name up: "qwen3-8b", or "qwen3-8b:q8_0" for a quantization
// other than the default. It reports the entry and the tag to install.
func (c *Catalog) Find(ref string) (*Entry, string, bool) {
	name, tag, _ := strings.Cut(strings.ToLower(strings.TrimSpace(ref)), ":")
	for i := range c.Models {
		e := &c.Models[i]
		if strings.ToLower(e.Name) != name {
			continue
		}
		if tag == "" || tag == "latest" {
			return e, e.Default, e.Default != ""
		}
		for _, q := range e.Quants {
			if strings.EqualFold(q.Quant, tag) {
				return e, q.Quant, true
			}
		}
		return nil, "", false
	}
	return nil, "", false
}

// Ref is the install reference for an entry at a quantization.
func (e *Entry) Ref(quant string) string {
	return "hf.co/" + e.Repo + ":" + quant
}

// InstallName is the name a model from the catalogue is installed under:
// the catalogue's, with the quantization only when it is not the default.
func (e *Entry) InstallName(quant string) string {
	if strings.EqualFold(quant, e.Default) {
		return e.Name
	}
	return e.Name + ":" + strings.ToLower(quant)
}

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*(:[a-z0-9._-]+)?$`)

// Candidate reports whether a reference could be a catalogue name: a bare
// name, with no source of its own spelled out.
func Candidate(ref string) bool {
	lower := strings.ToLower(strings.TrimSpace(ref))
	for _, source := range []string{"ollama:", "hf:", "huggingface:", "file:"} {
		if strings.HasPrefix(lower, source) {
			return false
		}
	}
	return namePattern.MatchString(lower)
}

// Resolve turns a catalogue name into an install reference and the name to
// install it under. ok is false for a reference that is not in the
// catalogue, which is then installed as it is.
func Resolve(ctx context.Context, ref, userAgent string) (install, name string, ok bool, err error) {
	if !Candidate(ref) {
		return "", "", false, nil
	}
	c, err := Load(ctx, userAgent)
	if err != nil {
		return "", "", false, err
	}
	e, quant, found := c.Find(ref)
	if !found {
		return "", "", false, nil
	}
	return e.Ref(quant), e.InstallName(quant), true, nil
}

// Load returns the catalogue: the copy fetched within the last day, or a
// fresh one. ALPACA_CATALOG points at another URL or a file. When the fetch
// fails, an older copy is better than none.
func Load(ctx context.Context, userAgent string) (*Catalog, error) {
	src := os.Getenv("ALPACA_CATALOG")
	if src == "" {
		src = DefaultURL
	}
	if !strings.HasPrefix(src, "http://") && !strings.HasPrefix(src, "https://") {
		return readFile(src)
	}
	cache, err := config.Path("catalog.json")
	if err != nil {
		return nil, err
	}
	if info, err := os.Stat(cache); err == nil && time.Since(info.ModTime()) < maxAge {
		if c, err := readFile(cache); err == nil {
			return c, nil
		}
	}
	data, fetchErr := fetch(ctx, src, userAgent)
	if fetchErr == nil {
		var c Catalog
		if err := json.Unmarshal(data, &c); err != nil {
			fetchErr = fmt.Errorf("the catalogue at %s is unreadable: %w", src, err)
		} else {
			_ = atomicfile.Write(cache, data, 0o600)
			return &c, nil
		}
	}
	if c, err := readFile(cache); err == nil {
		return c, nil
	}
	return nil, fetchErr
}

func readFile(path string) (*Catalog, error) {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	var c Catalog
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

// maxSize caps the catalogue download; the real one is a few hundred KB.
const maxSize = 16 << 20

func fetch(ctx context.Context, url, userAgent string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch the model catalogue: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch the model catalogue: %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxSize {
		return nil, errors.New("the model catalogue is implausibly large")
	}
	return data, nil
}

// Search lists the entries whose name, title or family contain every word
// of the query, most downloaded first.
func (c *Catalog) Search(query string) []Entry {
	words := strings.Fields(strings.ToLower(query))
	var out []Entry
	for _, e := range c.Models {
		hay := strings.ToLower(e.Name + " " + e.Title + " " + e.Family + " " + e.Architecture + " " + strings.Join(e.Capabilities, " "))
		match := true
		for _, w := range words {
			if !strings.Contains(hay, w) {
				match = false
				break
			}
		}
		if match {
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Downloads > out[j].Downloads })
	return out
}
