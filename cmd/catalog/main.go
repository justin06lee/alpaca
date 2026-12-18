// Command catalog gathers alpaca's model catalogue from Hugging Face: the
// most downloaded GGUF builds from the people who make them well, one entry
// per model, with every quantization an install can pick.
//
//	go run ./cmd/catalog -out site/catalog.json
//
// It runs daily in CI to refresh the website. HF_TOKEN, when set, raises
// Hugging Face's rate limit; nothing else is needed.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/justin06lee/alpaca/internal/catalog"
	"github.com/justin06lee/alpaca/internal/models"
)

// sources are the accounts whose GGUF builds are gathered, best first: when
// two publish the same model, the earlier one is the default and the other
// an alternative. per is how many of each account's most downloaded GGUF
// repositories are looked at.
var sources = []struct {
	author string
	per    int
}{
	{"ggml-org", 60},
	{"Qwen", 30},
	{"google", 30},
	{"microsoft", 20},
	{"mistralai", 20},
	{"openai", 10},
	{"ibm-granite", 20},
	{"nvidia", 20},
	{"deepseek-ai", 10},
	{"HuggingFaceTB", 10},
	{"LiquidAI", 20},
	{"allenai", 10},
	{"unsloth", 80},
	{"bartowski", 80},
	{"lmstudio-community", 60},
}

// pipelines are the kinds of model llama.cpp runs for chat or embeddings.
var pipelines = map[string]string{
	"":                    "",
	"text-generation":     "",
	"image-text-to-text":  "vision",
	"feature-extraction":  "embedding",
	"sentence-similarity": "embedding",
}

const (
	minDownloads = 2000
	maxModels    = 240
	apiBase      = "https://huggingface.co"
)

type hfModel struct {
	ID           string    `json:"id"`
	Downloads    int64     `json:"downloads"`
	Likes        int64     `json:"likes"`
	Pipeline     string    `json:"pipeline_tag"`
	LastModified time.Time `json:"lastModified"`
	Tags         []string  `json:"tags"`
	GGUF         struct {
		Total         int64  `json:"total"`
		Architecture  string `json:"architecture"`
		ContextLength int    `json:"context_length"`
		ChatTemplate  string `json:"chat_template"`
	} `json:"gguf"`
	CardData struct {
		BaseModel any    `json:"base_model"`
		License   string `json:"license"`
	} `json:"cardData"`
	rank int
}

func main() {
	out := flag.String("out", "site/catalog.json", "where to write the catalogue")
	flag.Parse()
	start := time.Now()
	c, err := gather(context.Background())
	if err != nil {
		fmt.Fprintln(os.Stderr, "catalog:", err)
		os.Exit(1)
	}
	data, err := json.Marshal(c)
	if err != nil {
		fmt.Fprintln(os.Stderr, "catalog:", err)
		os.Exit(1)
	}
	if err := os.WriteFile(*out, append(data, '\n'), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "catalog:", err)
		os.Exit(1)
	}
	fmt.Printf("wrote %d models to %s in %s\n", len(c.Models), *out, time.Since(start).Round(time.Second))
}

func gather(ctx context.Context) (*catalog.Catalog, error) {
	// Every account's list first, so models can be grouped before any
	// repository is opened.
	var all []hfModel
	for i, s := range sources {
		list, err := listAuthor(ctx, s.author, s.per)
		if err != nil {
			fmt.Fprintf(os.Stderr, "  [%d/%d] %s: %v (skipped)\n", i+1, len(sources), s.author, err)
			continue
		}
		kept := 0
		for _, m := range list {
			if _, ok := pipelines[m.Pipeline]; !ok || m.Downloads < minDownloads {
				continue
			}
			m.rank = i
			all = append(all, m)
			kept++
		}
		fmt.Printf("  [%d/%d] %s: %d repositories, %d kept\n", i+1, len(sources), s.author, len(list), kept)
	}

	groups := map[string][]hfModel{}
	for _, m := range all {
		name := nameFor(m)
		if name == "" || models.IsSidecarRepo(m.ID) {
			// A draft model is a helper for another one, not a model to run.
			continue
		}
		groups[name] = append(groups[name], m)
	}
	type pick struct {
		name string
		best hfModel
		alts []hfModel
		pop  int64
	}
	var picks []pick
	for name, ms := range groups {
		sort.Slice(ms, func(i, j int) bool {
			if ms[i].rank != ms[j].rank {
				return ms[i].rank < ms[j].rank
			}
			return ms[i].Downloads > ms[j].Downloads
		})
		var pop int64
		for _, m := range ms {
			pop += m.Downloads
		}
		picks = append(picks, pick{name: name, best: ms[0], alts: ms[1:], pop: pop})
	}
	sort.Slice(picks, func(i, j int) bool { return picks[i].pop > picks[j].pop })
	if len(picks) > maxModels {
		picks = picks[:maxModels]
	}
	fmt.Printf("  %d models; reading their files\n", len(picks))

	// Each chosen repository's files, a few at a time.
	entries := make([]*catalog.Entry, len(picks))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 6)
	var mu sync.Mutex
	done := 0
	for i, p := range picks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			e, err := entryFor(ctx, p.name, p.best, p.alts)
			mu.Lock()
			done++
			if err != nil {
				fmt.Fprintf(os.Stderr, "  [%d/%d] %s: %v (skipped)\n", done, len(picks), p.best.ID, err)
			} else if done%20 == 0 || done == len(picks) {
				fmt.Printf("  [%d/%d] read\n", done, len(picks))
			}
			mu.Unlock()
			if err == nil {
				entries[i] = e
			}
		}()
	}
	wg.Wait()

	c := &catalog.Catalog{Generated: time.Now().UTC().Truncate(time.Second)}
	for _, e := range entries {
		if e != nil {
			c.Models = append(c.Models, *e)
		}
	}
	if len(c.Models) < 10 {
		return nil, fmt.Errorf("only %d models gathered; keeping the old catalogue", len(c.Models))
	}
	return c, nil
}

func entryFor(ctx context.Context, name string, m hfModel, alts []hfModel) (*catalog.Entry, error) {
	files, err := listFiles(ctx, m.ID)
	if err != nil {
		return nil, err
	}
	// Hugging Face counts parameters from one file, which for a model
	// split with its vision encoder can be that encoder alone; the size in
	// the name is believed when it is the larger.
	params := m.GGUF.Total
	if n := nameParams(name); n > params {
		params = n
	}
	all, vision := models.GroupQuants(files)
	// A file far too small for the model at its quantization is not the
	// model, whatever its name says: listed, it would install a fragment.
	var quants []models.QuantGroup
	for _, q := range all {
		if models.PlausibleSize(q.Quant, q.Size, params) {
			quants = append(quants, q)
		}
	}
	if len(quants) == 0 {
		return nil, errors.New("no GGUF files an install can pick")
	}
	def := models.PreferredQuant(quants)
	if def == "" {
		def = middleQuant(quants)
	}
	e := &catalog.Entry{
		Name:         name,
		Title:        titleFor(m),
		Family:       familyOf(name),
		Repo:         m.ID,
		Author:       strings.SplitN(m.ID, "/", 2)[0],
		Base:         baseOf(m),
		ParamCount:   params,
		Params:       paramsFor(name, m.GGUF.Total),
		Architecture: m.GGUF.Architecture,
		Context:      m.GGUF.ContextLength,
		License:      m.CardData.License,
		Downloads:    m.Downloads,
		Likes:        m.Likes,
		Updated:      m.LastModified,
		Quants:       quants,
		Default:      def,
	}
	caps := map[string]bool{}
	if c := pipelines[m.Pipeline]; c != "" {
		caps[c] = true
	}
	if vision {
		caps["vision"] = true
	}
	tmpl := m.GGUF.ChatTemplate
	if strings.Contains(tmpl, "tools") || strings.Contains(tmpl, "tool_call") {
		caps["tools"] = true
	}
	if strings.Contains(tmpl, "<think>") || strings.Contains(tmpl, "enable_thinking") || strings.Contains(tmpl, "reasoning_content") {
		caps["thinking"] = true
	}
	for _, c := range []string{"tools", "thinking", "vision", "embedding"} {
		if caps[c] {
			e.Capabilities = append(e.Capabilities, c)
		}
	}
	for _, a := range alts {
		e.Alternatives = append(e.Alternatives, catalog.Alternative{Repo: a.ID, Downloads: a.Downloads})
		if len(e.Alternatives) == 4 {
			break
		}
	}
	return e, nil
}

// middleQuant picks a quantization for a repository that has none of the
// usual ones: the 4-bit one if there is one, else the middle size.
func middleQuant(qs []models.QuantGroup) string {
	for _, q := range qs {
		if strings.Contains(strings.ToUpper(q.Quant), "Q4") {
			return q.Quant
		}
	}
	return qs[len(qs)/2].Quant
}

// --- names --------------------------------------------------------------------

func baseOf(m hfModel) string {
	switch b := m.CardData.BaseModel.(type) {
	case string:
		return b
	case []any:
		if len(b) > 0 {
			if s, ok := b[0].(string); ok {
				return s
			}
		}
	}
	return ""
}

var (
	ggufSuffix = regexp.MustCompile(`(?i)[-_.]?gguf$`)
	badName    = regexp.MustCompile(`[^a-z0-9._-]+`)
	sizeToken  = regexp.MustCompile(`-?\d+(\.\d+)?[bm](-a\d+(\.\d+)?b)?\b`)
)

// nameFor is what a model is run by: the model it was quantized from, in
// lower case — qwen3-8b for Qwen/Qwen3-8B.
func nameFor(m hfModel) string {
	src := baseOf(m)
	if src == "" {
		src = m.ID
	}
	n := strings.ToLower(path.Base(src))
	n = ggufSuffix.ReplaceAllString(n, "")
	n = badName.ReplaceAllString(n, "-")
	n = strings.Trim(n, "-._")
	if n == "" || len(n) > 64 {
		return ""
	}
	return n
}

func titleFor(m hfModel) string {
	src := baseOf(m)
	if src == "" {
		src = m.ID
	}
	return ggufSuffix.ReplaceAllString(path.Base(src), "")
}

func familyOf(name string) string {
	f := strings.Trim(sizeToken.ReplaceAllString(name, ""), "-._")
	if f == "" {
		return name
	}
	return f
}

// nameSize finds the size a model's name gives, like 35b-a3b: Hugging Face's
// own count is read from one file and can be off, so the name is believed
// first.
var nameSize = regexp.MustCompile(`(?:^|[-_.])(\d+(?:\.\d+)?)([bm])(?:-a(\d+(?:\.\d+)?)b)?(?:$|[-_.])`)

// nameParams is the parameter count a name gives, or 0.
func nameParams(name string) int64 {
	m := nameSize.FindStringSubmatch(name)
	if m == nil {
		return 0
	}
	f, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0
	}
	if strings.EqualFold(m[2], "b") {
		return int64(f * 1e9)
	}
	return int64(f * 1e6)
}

func paramsFor(name string, total int64) string {
	if m := nameSize.FindStringSubmatch(name); m != nil {
		label := strings.ToUpper(m[1] + m[2])
		if m[3] != "" {
			label += " · " + strings.ToUpper(m[3]) + "B active"
		}
		return label
	}
	return paramLabel(total)
}

func paramLabel(n int64) string {
	switch {
	case n <= 0:
		return ""
	case n >= 999_500_000:
		return strconv.FormatFloat(float64(n)/1e9, 'f', 1, 64) + "B"
	default:
		return strconv.FormatFloat(float64(n)/1e6, 'f', 0, 64) + "M"
	}
}

// --- Hugging Face ---------------------------------------------------------------

var httpClient = &http.Client{Timeout: 90 * time.Second}

func get(ctx context.Context, u string) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "alpaca-catalog (+https://github.com/justin06lee/alpaca)")
		if tok := os.Getenv("HF_TOKEN"); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := httpClient.Do(req)
		if err == nil && resp.StatusCode == http.StatusOK {
			return resp, nil
		}
		if err == nil {
			resp.Body.Close()
			err = fmt.Errorf("%s: %s", u, resp.Status)
			if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode < 500 {
				return nil, err
			}
		}
		if attempt == 3 {
			return nil, err
		}
		time.Sleep(time.Duration(attempt+1) * 5 * time.Second)
	}
}

func listAuthor(ctx context.Context, author string, limit int) ([]hfModel, error) {
	q := url.Values{}
	q.Set("author", author)
	q.Set("filter", "gguf")
	q.Set("sort", "downloads")
	q.Set("direction", "-1")
	q.Set("limit", strconv.Itoa(limit))
	for _, e := range []string{"downloads", "likes", "gguf", "cardData", "lastModified", "pipeline_tag", "tags"} {
		q.Add("expand[]", e)
	}
	resp, err := get(ctx, apiBase+"/api/models?"+q.Encode())
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out []hfModel
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256<<20)).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

var linkNext = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

func listFiles(ctx context.Context, repo string) ([]models.HFFile, error) {
	u := apiBase + "/api/models/" + repo + "/tree/main?recursive=true"
	var files []models.HFFile
	for page := 0; u != "" && page < 20; page++ {
		resp, err := get(ctx, u)
		if err != nil {
			return nil, err
		}
		var entries []struct {
			Type string `json:"type"`
			Path string `json:"path"`
			Size int64  `json:"size"`
			LFS  *struct {
				Size int64 `json:"size"`
			} `json:"lfs"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&entries)
		link := resp.Header.Get("Link")
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.Type != "file" {
				continue
			}
			size := e.Size
			if e.LFS != nil && e.LFS.Size > 0 {
				size = e.LFS.Size
			}
			files = append(files, models.HFFile{Path: e.Path, Size: size})
		}
		u = ""
		if m := linkNext.FindStringSubmatch(link); m != nil {
			u = m[1]
		}
	}
	return files, nil
}
