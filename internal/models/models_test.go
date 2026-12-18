package models

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/justin06lee/alpaca/internal/gguf/gguftest"
)

func TestParseRef(t *testing.T) {
	cases := []struct {
		in   string
		kind SourceKind
		want string
	}{
		{"llama3.2", SourceOllama, "llama3.2:latest"},
		{"llama3.2:3b", SourceOllama, "llama3.2:3b"},
		{"ollama:qwen3", SourceOllama, "qwen3:latest"},
		{"nanbeige/Nanbeige4.3-3B:bf16", SourceOllama, "nanbeige/Nanbeige4.3-3B:bf16"},
		{"registry.ollama.ai/library/llama3.2:latest", SourceOllama, "llama3.2:latest"},
		{"ollama.com/library/llama3.2", SourceOllama, "llama3.2:latest"},
		{"hf:bartowski/Qwen3-8B-GGUF", SourceHF, "bartowski/Qwen3-8B-GGUF"},
		{"hf.co/bartowski/Qwen3-8B-GGUF:Q4_K_M", SourceHF, "bartowski/Qwen3-8B-GGUF:Q4_K_M"},
		{"huggingface.co/owner/repo", SourceHF, "owner/repo"},
		{"https://huggingface.co/owner/repo", SourceHF, "owner/repo"},
		{"https://huggingface.co/owner/repo/resolve/main/sub/m-Q8_0.gguf", SourceHF, "owner/repo/sub/m-Q8_0.gguf"},
		{"https://huggingface.co/owner/repo/blob/main/m.gguf", SourceHF, "owner/repo/m.gguf"},
		{"https://example.com/files/m.gguf", SourceURL, "https://example.com/files/m.gguf"},
		{"./m.gguf", SourceFile, ""},
		{"/abs/m.gguf", SourceFile, ""},
		{"m.gguf", SourceFile, ""},
	}
	for _, c := range cases {
		r, err := ParseRef(c.in)
		if err != nil {
			t.Errorf("%s: %v", c.in, err)
			continue
		}
		if r.Kind != c.kind {
			t.Errorf("%s: kind %s, want %s", c.in, r.Kind, c.kind)
			continue
		}
		var got string
		switch r.Kind {
		case SourceOllama:
			got = r.OllamaName()
		case SourceHF:
			got = r.Repo
			if r.File != "" {
				got += "/" + r.File
			}
			if r.Quant != "" {
				got += ":" + r.Quant
			}
		case SourceURL:
			got = r.URL
		case SourceFile:
			if !filepath.IsAbs(r.Path) {
				t.Errorf("%s: path %q is not absolute", c.in, r.Path)
			}
			continue
		}
		if got != c.want {
			t.Errorf("%s: got %q, want %q", c.in, got, c.want)
		}
	}

	for _, bad := range []string{"", "a/b/c/d", "hf:onlyowner", "hf:o/r/../../etc/passwd.gguf", "ftp://x/m.gguf",
		"https://user:pw@example.com/m.gguf", "llama 3"} {
		if _, err := ParseRef(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestQuantOf(t *testing.T) {
	cases := map[string]string{
		"Qwen3-8B-Q4_K_M.gguf":                     "Q4_K_M",
		"qwen3-8b-q4_k_m.gguf":                     "Q4_K_M",
		"model.Q8_0.gguf":                          "Q8_0",
		"Llama-3.3-70B-Q4_K_M-00001-of-00002.gguf": "Q4_K_M",
		"gemma-3-4b-it-IQ4_XS.gguf":                "IQ4_XS",
		"Qwen3-30B-A3B-UD-Q4_K_XL.gguf":            "UD-Q4_K_XL",
		"model-bf16.gguf":                          "BF16",
		"plain.gguf":                               "",
	}
	for in, want := range cases {
		if got := QuantOf(in); got != want {
			t.Errorf("QuantOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// fakeOllama lays out an Ollama store with one model, in the given layout.
func fakeOllama(t *testing.T, v2 bool, ns, model, tag string, weights []byte) (dir, blob string) {
	t.Helper()
	dir = t.TempDir()
	blobs := filepath.Join(dir, "blobs")
	os.MkdirAll(blobs, 0o755)
	put := func(data []byte) string {
		sum := sha256.Sum256(data)
		h := hex.EncodeToString(sum[:])
		gguftest.WriteFile(t, filepath.Join(blobs, "sha256-"+h), data)
		return "sha256:" + h
	}
	weightsDigest := put(weights)
	paramsDigest := put([]byte(`{"stop":["<|im_end|>"],"temperature":0.6,"top_k":20}`))
	man := map[string]any{
		"schemaVersion": 2,
		"layers": []map[string]any{
			{"mediaType": mediaModel, "digest": weightsDigest, "size": len(weights)},
			{"mediaType": mediaParams, "digest": paramsDigest, "size": 50},
			{"mediaType": "application/vnd.ollama.image.license", "digest": paramsDigest, "size": 1},
		},
	}
	data, _ := json.Marshal(man)
	var mpath string
	if v2 {
		mpath = filepath.Join(dir, "manifests-v2", "ollama.com", ns, model, tag)
	} else {
		mpath = filepath.Join(dir, "manifests", "registry.ollama.ai", ns, model, tag)
	}
	os.MkdirAll(filepath.Dir(mpath), 0o755)
	gguftest.WriteFile(t, mpath, data)
	h, _ := digestHex(weightsDigest)
	return dir, filepath.Join(blobs, "sha256-"+h)
}

func openStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestInstallFromLocalOllamaLinks(t *testing.T) {
	for _, v2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("v2=%v", v2), func(t *testing.T) {
			dir, blob := fakeOllama(t, v2, "nanbeige", "Nanbeige4.3-3B", "bf16", gguftest.Chat("nanbeige"))
			s := openStore(t)
			var statuses []string
			m, err := s.Install(context.Background(), "nanbeige/Nanbeige4.3-3B:bf16", InstallOptions{
				OllamaDir: dir, Offline: true,
				Progress: func(p Progress) { statuses = append(statuses, p.Status) },
			})
			if err != nil {
				t.Fatal(err)
			}
			if m.Name != "nanbeige/Nanbeige4.3-3B:bf16" || m.Kind != KindChat || !m.Tools || !m.Linked {
				t.Fatalf("model = %+v", m)
			}
			if m.Quantization != "Q4_K_M" || m.ContextLength != 32768 || m.Architecture != "nanbeige" {
				t.Errorf("metadata = %+v", m)
			}
			if m.Params.Temperature == nil || *m.Params.Temperature != 0.6 || len(m.Params.Stop) != 1 {
				t.Errorf("params = %+v", m.Params)
			}
			a, _ := os.Stat(blob)
			b, _ := os.Stat(m.Path())
			if !os.SameFile(a, b) {
				t.Error("weights were copied, not linked")
			}
			if statuses[len(statuses)-1] != "installed" {
				t.Errorf("last status = %q", statuses[len(statuses)-1])
			}

			// A second install of the same weights does nothing.
			statuses = nil
			if _, err := s.Install(context.Background(), "nanbeige/Nanbeige4.3-3B:bf16", InstallOptions{
				OllamaDir: dir, Offline: true,
				Progress: func(p Progress) { statuses = append(statuses, p.Status) },
			}); err != nil {
				t.Fatal(err)
			}
			if len(statuses) != 1 || statuses[0] != "up to date" {
				t.Errorf("reinstall statuses = %v", statuses)
			}

			// Removing alpaca's copy leaves Ollama's alone.
			if _, err := s.Remove("nanbeige/Nanbeige4.3-3B:bf16"); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(blob); err != nil {
				t.Fatalf("Ollama's blob went with it: %v", err)
			}
			if _, err := s.Get("nanbeige/Nanbeige4.3-3B:bf16"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("still installed: %v", err)
			}
		})
	}
}

func TestListOllama(t *testing.T) {
	dir, _ := fakeOllama(t, true, "library", "llama3.2", "latest", gguftest.Chat("llama"))
	found, err := ListOllama(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0].Name != "llama3.2:latest" || !found[0].Supported {
		t.Fatalf("found = %+v", found)
	}
	if none, err := ListOllama(filepath.Join(dir, "missing")); err != nil || len(none) != 0 {
		t.Fatalf("missing store: %v %v", none, err)
	}
}

func TestGetResolvesLatestAndCase(t *testing.T) {
	dir, _ := fakeOllama(t, false, "library", "llama3.2", "latest", gguftest.Chat("llama"))
	s := openStore(t)
	if _, err := s.Install(context.Background(), "llama3.2", InstallOptions{OllamaDir: dir, Offline: true}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"llama3.2", "llama3.2:latest", "LLAMA3.2"} {
		if m, err := s.Get(name); err != nil || m.Name != "llama3.2:latest" {
			t.Errorf("Get(%q) = %v, %v", name, m, err)
		}
	}
	_, err := s.Get("qwen3")
	var nf *NotFoundError
	if !errors.As(err, &nf) || !strings.Contains(err.Error(), "alpaca install qwen3") {
		t.Fatalf("missing model err = %v", err)
	}
}

// registry serves an Ollama-style registry for one model.
func registry(t *testing.T, weights []byte, corrupt bool) *httptest.Server {
	t.Helper()
	sum := sha256.Sum256(weights)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	man, _ := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"layers":        []map[string]any{{"mediaType": mediaModel, "digest": digest, "size": len(weights)}},
	})
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ua := r.Header.Get("User-Agent"); ua != "alpaca/test" {
			t.Errorf("user agent = %q", ua)
		}
		switch r.URL.Path {
		case "/v2/library/tiny/manifests/latest":
			if r.Header.Get("Accept") != manifestAccept {
				t.Errorf("manifest accept = %q", r.Header.Get("Accept"))
			}
			w.Write(man)
		case "/v2/library/tiny/blobs/" + digest:
			body := weights
			if corrupt {
				body = append([]byte{}, weights...)
				body[len(body)-1] ^= 0xff
			}
			http.ServeContent(w, r, "blob", fixedTime, strings.NewReader(string(body)))
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestInstallFromRegistry(t *testing.T) {
	weights := gguftest.Chat("llama")
	srv := registry(t, weights, false)
	defer srv.Close()

	s := openStore(t)
	m, err := s.Install(context.Background(), "tiny", InstallOptions{
		OllamaDir: t.TempDir(), OllamaRegistry: srv.URL, UserAgent: "alpaca/test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "tiny:latest" || m.Linked {
		t.Fatalf("model = %+v", m)
	}
	got, _ := os.ReadFile(m.Path())
	if string(got) != string(weights) {
		t.Fatal("weights differ")
	}

	if _, err := s.Install(context.Background(), "missing", InstallOptions{
		OllamaDir: t.TempDir(), OllamaRegistry: srv.URL, UserAgent: "alpaca/test",
	}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing model err = %v", err)
	}
}

func TestInstallRejectsCorruptDownload(t *testing.T) {
	srv := registry(t, gguftest.Chat("llama"), true)
	defer srv.Close()
	s := openStore(t)
	_, err := s.Install(context.Background(), "tiny", InstallOptions{
		OllamaDir: t.TempDir(), OllamaRegistry: srv.URL, UserAgent: "alpaca/test",
	})
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("err = %v", err)
	}
	if list, _ := s.List(); len(list) != 0 {
		t.Fatalf("a corrupt model was installed: %+v", list)
	}
}

// hfServer serves a Hugging Face-style repository.
type hfServer struct {
	*httptest.Server
	files    map[string][]byte
	sawToken map[string]string
	mu       sync.Mutex
}

func newHF(t *testing.T, files map[string][]byte) *hfServer {
	h := &hfServer{files: files, sawToken: map[string]string{}}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.sawToken[r.URL.Path] = r.Header.Get("Authorization")
		h.mu.Unlock()
		const listing = "/api/models/owner/repo-GGUF/tree/main"
		if r.URL.Path == listing {
			var out []map[string]any
			for name, data := range files {
				sum := sha256.Sum256(data)
				out = append(out, map[string]any{
					"type": "file", "path": name, "size": len(data),
					"lfs": map[string]any{"oid": hex.EncodeToString(sum[:]), "size": len(data)},
				})
			}
			out = append(out, map[string]any{"type": "file", "path": "README.md", "size": 10})
			json.NewEncoder(w).Encode(out)
			return
		}
		if name, ok := strings.CutPrefix(r.URL.Path, "/owner/repo-GGUF/resolve/main/"); ok {
			if data, ok := files[name]; ok {
				http.ServeContent(w, r, name, fixedTime, strings.NewReader(string(data)))
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(h.Close)
	return h
}

func TestInstallFromHuggingFace(t *testing.T) {
	hf := newHF(t, map[string][]byte{
		"Model-Q8_0.gguf":       gguftest.Chat("qwen3"),
		"Model-Q4_K_M.gguf":     gguftest.Chat("qwen3"),
		"mmproj-Model-f16.gguf": gguftest.New().String("general.architecture", "clip").String("general.type", "mmproj").Bytes(),
	})
	s := openStore(t)
	m, err := s.Install(context.Background(), "hf:owner/repo-GGUF", InstallOptions{HFBase: hf.URL, HFToken: "hf_secret"})
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "hf.co/owner/repo-GGUF:Q4_K_M" || m.Files[0] != "Model-Q4_K_M.gguf" {
		t.Fatalf("picked %+v", m)
	}
	if m.Projector != "projector-mmproj-Model-f16.gguf" || !fileExists(m.ProjectorPath()) {
		t.Fatalf("projector = %q", m.Projector)
	}
	if got := hf.sawToken["/api/models/owner/repo-GGUF/tree/main"]; got != "Bearer hf_secret" {
		t.Errorf("token not sent to Hugging Face: %q", got)
	}

	m, err = s.Install(context.Background(), "hf.co/owner/repo-GGUF:q8_0", InstallOptions{HFBase: hf.URL})
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "hf.co/owner/repo-GGUF:Q8_0" {
		t.Fatalf("name = %q", m.Name)
	}

	_, err = s.Install(context.Background(), "hf:owner/repo-GGUF:Q2_K", InstallOptions{HFBase: hf.URL})
	if err == nil || !strings.Contains(err.Error(), "Q4_K_M, Q8_0") {
		t.Fatalf("missing quant err = %v", err)
	}
}

func TestHFTokenStaysOnHuggingFace(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("Hugging Face token sent to another host")
		}
		w.Write(gguftest.Chat("llama"))
	}))
	defer other.Close()
	s := openStore(t)
	if _, err := s.Install(context.Background(), other.URL+"/m.gguf", InstallOptions{
		HFBase: "https://huggingface.example", HFToken: "hf_secret",
	}); err != nil {
		t.Fatal(err)
	}
}

func TestGroupSplitFiles(t *testing.T) {
	entries := []hfEntry{
		{Type: "file", Path: "Big-Q4_K_M-00002-of-00002.gguf", Size: 5},
		{Type: "file", Path: "Big-Q4_K_M-00001-of-00002.gguf", Size: 5},
		{Type: "file", Path: "Big-Q8_0.gguf", Size: 9},
	}
	groups, _ := groupGGUF(entries)
	g, err := pickGroup("o/r", groups, "Q4_K_M", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(g.files) != 2 || g.first() != "Big-Q4_K_M-00001-of-00002.gguf" || g.size() != 10 {
		t.Fatalf("group = %+v", g)
	}
}

func TestInstallFromURLRejectsNonGGUF(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("<html>this is a login page</html>"))
	}))
	defer srv.Close()
	s := openStore(t)
	_, err := s.Install(context.Background(), srv.URL+"/model.gguf", InstallOptions{})
	if err == nil || !strings.Contains(err.Error(), "not a GGUF") {
		t.Fatalf("err = %v", err)
	}
}

func TestDownloadResumes(t *testing.T) {
	weights := gguftest.Chat("llama")
	var ranges []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ranges = append(ranges, r.Header.Get("Range"))
		http.ServeContent(w, r, "m.gguf", fixedTime, strings.NewReader(string(weights)))
	}))
	defer srv.Close()

	s := openStore(t)
	stage := filepath.Join(s.Dir(), incomingDir, slug("m"))
	os.MkdirAll(stage, 0o700)
	half := len(weights) / 2
	gguftest.WriteFile(t, filepath.Join(stage, "m.gguf.part"), weights[:half])

	m, err := s.Install(context.Background(), srv.URL+"/m.gguf", InstallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(ranges) != 1 || ranges[0] != "bytes="+strconv.Itoa(half)+"-" {
		t.Fatalf("ranges = %v", ranges)
	}
	got, _ := os.ReadFile(m.Path())
	if string(got) != string(weights) {
		t.Fatal("resumed file differs")
	}
}

func TestInstallFilePathNeedsPermission(t *testing.T) {
	path := filepath.Join(t.TempDir(), "local-model-Q4_K_M.gguf")
	gguftest.WriteFile(t, path, gguftest.Embedding())
	s := openStore(t)
	if _, err := s.Install(context.Background(), path, InstallOptions{}); err == nil {
		t.Fatal("a file path was installed without AllowFiles")
	}
	m, err := s.Install(context.Background(), path, InstallOptions{AllowFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "local-model-q4_k_m" || m.Kind != KindEmbedding {
		t.Fatalf("model = %+v", m)
	}
}

func TestReadMetaRefusesEscapingFiles(t *testing.T) {
	dir := t.TempDir()
	gguftest.WriteFile(t, filepath.Join(dir, metaFile), []byte(`{"name":"x","files":["../../etc/passwd"]}`))
	if _, err := readMeta(dir); err == nil {
		t.Fatal("model.json pointing outside its directory was accepted")
	}
}

func TestSlugIsUniqueAndSafe(t *testing.T) {
	a, b := slug("a/b:c"), slug("a_b_c")
	if a == b {
		t.Fatal("distinct names share a directory")
	}
	for _, s := range []string{a, b, slug("../../x"), slug("..")} {
		if strings.ContainsAny(s, `/\:`) || strings.HasPrefix(s, ".") {
			t.Errorf("unsafe slug %q", s)
		}
	}
}

var fixedTime = mustTime("2026-01-01T00:00:00Z")

func mustTime(s string) (t time.Time) {
	t, _ = time.Parse(time.RFC3339, s)
	return t
}

// Speculative-decoding sidecars sit beside a model with its name and a
// quantization in theirs; they are never offered or picked as the model.
func TestSidecarsAreNotModels(t *testing.T) {
	files := []HFFile{
		{Path: "Qwen3.8-Flash-Next-Q2_K-00001-of-00002.gguf", Size: 10 << 20},
		{Path: "Qwen3.8-Flash-Next-Q2_K-00002-of-00002.gguf", Size: 83 << 30},
		{Path: "mtp-Qwen3.8-Flash-Next-Q4_0.gguf", Size: 2 << 30},
		{Path: "dflash-Qwen3.8-Flash-Next-Q8_0.gguf", Size: 650 << 20},
		{Path: "mmproj-Qwen3.8-Flash-Next-Q8_0.gguf", Size: 600 << 20},
	}
	groups, vision := GroupQuants(files)
	if len(groups) != 1 || groups[0].Quant != "Q2_K" || !vision {
		t.Fatalf("groups = %+v, vision %v; want only Q2_K, with vision", groups, vision)
	}
	if q := PreferredQuant(groups); q != "Q2_K" {
		t.Errorf("picked %s", q)
	}
	for _, name := range []string{"mtp-x-Q4_0.gguf", "dflash2-x.gguf", "draft-x.gguf", "sub/eagle3_x.gguf"} {
		if !IsSidecarFile(name) {
			t.Errorf("%s not taken for a sidecar", name)
		}
	}
	for _, name := range []string{"Qwen3-8B-Q4_K_M.gguf", "mtproto-7b.gguf", "drafter-7b-Q4_0.gguf"} {
		if IsSidecarFile(name) {
			t.Errorf("%s taken for a sidecar", name)
		}
	}
}

func TestQuantAndSidecarNames(t *testing.T) {
	for file, want := range map[string]string{
		"GLM-5.3-Flash-BF16-IQ1_M/GLM-5.3-Flash-BF16-IQ1_M-00001-of-00003.gguf": "IQ1_M",
		"GLM-5.3-Flash-BF16-Q4_K_M-00001-of-00009.gguf":                         "Q4_K_M",
		"Qwen3-8B-Q4_K_M.gguf":  "Q4_K_M",
		"model-UD-Q4_K_XL.gguf": "UD-Q4_K_XL",
		"model.gguf":            "",
	} {
		if got := QuantOf(file); got != want {
			t.Errorf("QuantOf(%q) = %q, want %q", file, got, want)
		}
	}
	for name, want := range map[string]bool{
		"dspark-DeepSeek-V4.1-Flash-1214-Q8_0.gguf":         true,
		"dspark/dspark-DeepSeek-V4.1-Flash-1214-BF16.gguf":  true,
		"mtp-Qwen3.8-Flash-Next-Q4_0.gguf":                  true,
		"GLM-5.3-Flash-BF16-imatrix.gguf":                   true,
		"DFlash/model-Q8_0.gguf":                            true,
		"Q8_0/DeepSeek-V4.1-Flash-Q8_0-00001-of-00009.gguf": false,
		"Draftsman-7B-Q4_K_M.gguf":                          false,
	} {
		if IsSidecarFile(name) != want {
			t.Errorf("IsSidecarFile(%q) = %v", name, !want)
		}
	}
	if !IsSidecarRepo("nvidia/NVIDIA-Nemotron-3.5-Bolt-E4B-4GB-DFlash") || IsSidecarRepo("unsloth/Qwen3-8B-GGUF") {
		t.Error("sidecar repositories misjudged")
	}
}

func TestPlausibleSize(t *testing.T) {
	const b = 1_000_000_000
	for _, tc := range []struct {
		quant        string
		size, params int64
		want         bool
	}{
		{"Q4_0", 2200 * 1_000_000, 177 * b, false}, // the qwen3.8-flash-next draft head
		{"Q8_0", 8 * b, 748 * b, false},
		{"BF16", 510 * 1_000_000, 320 * b, false},
		{"Q2_K", 83 * b, 177 * b, true},
		{"Q4_K_M", 5 * b, 8 * b, true},
		{"UD-IQ1_S", 233 * b, 748 * b, true},
		{"BF16", 16 * b, 8 * b, true},
		{"Q4_K_M", 5 * b, 0, true}, // unknown size passes
	} {
		if got := PlausibleSize(tc.quant, tc.size, tc.params); got != tc.want {
			t.Errorf("PlausibleSize(%s, %d, %d) = %v", tc.quant, tc.size, tc.params, got)
		}
	}
}
