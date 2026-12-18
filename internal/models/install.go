package models

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/justin06lee/alpaca/internal/gguf"
)

// InstallOptions configures an install.
type InstallOptions struct {
	// Name overrides the name the model is installed under.
	Name string
	// Progress receives updates as the install goes. It may be nil.
	Progress func(Progress)
	// UserAgent identifies alpaca to the servers it downloads from. It
	// carries nothing but the program and its version.
	UserAgent string
	// AllowFiles permits installing from a path on this machine. The
	// gateway turns it off for requests from other machines, which have no
	// business reading this one's disk.
	AllowFiles bool
	// Offline restricts the install to what is already on this machine.
	Offline bool

	// Overrides for tests.
	OllamaDir      string
	OllamaRegistry string
	HFBase         string
	HFToken        string
	HTTPClient     *http.Client
}

// fileSpec is one file a model needs.
type fileSpec struct {
	// name is the file's name inside the model directory.
	name string
	// Exactly one of these says where it comes from.
	url      string
	linkFrom string

	size   int64
	sha256 string
}

// plan is everything an install will do, worked out before it does any of it.
type plan struct {
	name      string
	source    string
	digest    string
	files     []fileSpec
	projector *fileSpec
	params    Params
	linked    bool
}

type installer struct {
	store *Store
	opts  InstallOptions
	fetch *fetcher
}

func (in *installer) report(p Progress) {
	if in.opts.Progress != nil {
		in.opts.Progress(p)
	}
}

// Install resolves ref and installs the model it names, returning it. A model
// already installed from the same weights is left alone and returned as it is.
func (s *Store) Install(ctx context.Context, ref string, opts InstallOptions) (*Model, error) {
	r, err := ParseRef(ref)
	if err != nil {
		return nil, err
	}
	if opts.OllamaDir == "" {
		opts.OllamaDir = OllamaDir()
	}
	if opts.UserAgent == "" {
		opts.UserAgent = "alpaca"
	}
	if opts.HFToken == "" {
		opts.HFToken = os.Getenv("HF_TOKEN")
	}
	in := &installer{store: s, opts: opts}
	client := opts.HTTPClient
	if client == nil {
		client = newHTTPClient()
	}
	in.fetch = &fetcher{client: client, userAgent: opts.UserAgent, report: in.report, headers: in.authHeaders}

	var p *plan
	switch r.Kind {
	case SourceOllama:
		p, err = in.ollamaPlan(ctx, r)
	case SourceHF:
		p, err = in.hfPlan(ctx, r)
	case SourceURL:
		p, err = in.urlPlan(r)
	case SourceFile:
		if !opts.AllowFiles {
			return nil, errors.New("installing from a file path only works on the machine that has the file")
		}
		p, err = filePlan(r)
	default:
		err = fmt.Errorf("unknown source %q", r.Kind)
	}
	if err != nil {
		return nil, err
	}
	if opts.Name != "" {
		p.name = opts.Name
	}
	if err := validName(p.name); err != nil {
		return nil, err
	}
	return in.run(ctx, p)
}

// authHeaders sends a Hugging Face token to Hugging Face only. Redirects to
// its CDN go elsewhere, and Go's client drops Authorization on those.
func (in *installer) authHeaders(u *url.URL) http.Header {
	if in.opts.HFToken == "" {
		return nil
	}
	base, err := url.Parse(in.hfBase())
	if err != nil || !strings.EqualFold(u.Host, base.Host) {
		return nil
	}
	return http.Header{"Authorization": {"Bearer " + in.opts.HFToken}}
}

var badNameChars = regexp.MustCompile(`[\s\x00-\x1f\x7f"'\\<>|?*]`)

func validName(name string) error {
	if name == "" || len(name) > 200 || badNameChars.MatchString(name) ||
		strings.HasPrefix(name, ".") || strings.HasPrefix(name, "-") {
		return fmt.Errorf("%q is not a usable model name", name)
	}
	return nil
}

func (in *installer) urlPlan(r Ref) (*plan, error) {
	if in.opts.Offline {
		return nil, errors.New("installing from a URL needs the network")
	}
	u, err := url.Parse(r.URL)
	if err != nil {
		return nil, err
	}
	base := path.Base(u.Path)
	p := &plan{name: stemName(base), source: redact(r.URL)}
	m := splitPart.FindStringSubmatch(base)
	if m == nil {
		p.files = []fileSpec{{name: safeFileName(base, "model.gguf"), url: r.URL}}
		return p, nil
	}
	total, _ := strconv.Atoi(m[3])
	if total < 1 || total > 999 {
		return nil, fmt.Errorf("%s: implausible shard count %d", base, total)
	}
	for i := 1; i <= total; i++ {
		part := fmt.Sprintf("%s-%05d-of-%05d.gguf", m[1], i, total)
		pu := *u
		pu.Path = path.Join(path.Dir(u.Path), part)
		pu.RawPath = ""
		p.files = append(p.files, fileSpec{name: safeFileName(part, "model.gguf"), url: pu.String()})
	}
	return p, nil
}

func filePlan(r Ref) (*plan, error) {
	st, err := os.Stat(r.Path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a file", r.Path)
	}
	base := filepath.Base(r.Path)
	p := &plan{name: stemName(base), source: "file:" + r.Path, linked: true}
	m := splitPart.FindStringSubmatch(base)
	if m == nil {
		p.files = []fileSpec{{name: safeFileName(base, "model.gguf"), linkFrom: r.Path, size: st.Size()}}
		return p, nil
	}
	total, _ := strconv.Atoi(m[3])
	for i := 1; i <= total; i++ {
		part := fmt.Sprintf("%s-%05d-of-%05d.gguf", m[1], i, total)
		full := filepath.Join(filepath.Dir(r.Path), part)
		pst, err := os.Stat(full)
		if err != nil {
			return nil, fmt.Errorf("shard %d of %d is missing: %w", i, total, err)
		}
		p.files = append(p.files, fileSpec{name: safeFileName(part, "model.gguf"), linkFrom: full, size: pst.Size()})
	}
	return p, nil
}

// safeFileName keeps a downloaded file's name when it is harmless, and falls
// back otherwise.
func safeFileName(name, fallback string) string {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\:`) ||
		badNameChars.MatchString(name) || name == metaFile || strings.HasPrefix(name, ".") {
		return fallback
	}
	return name
}

// run carries out a plan: stage every file, check the weights really are a
// model, write model.json, and swap the result into place.
func (in *installer) run(ctx context.Context, p *plan) (*Model, error) {
	unlock, err := in.store.lock(p.name)
	if err != nil {
		return nil, err
	}
	defer unlock()

	if existing, err := in.store.Get(p.name); err == nil && existing.Name == p.name && in.upToDate(existing, p) {
		in.report(Progress{Status: "up to date", File: p.name})
		return existing, nil
	}

	stage := filepath.Join(in.store.dir, incomingDir, slug(p.name))
	if err := os.MkdirAll(stage, dirPerm); err != nil {
		return nil, err
	}

	all := append([]fileSpec{}, p.files...)
	if p.projector != nil {
		all = append(all, *p.projector)
	}
	linked := false
	for i, f := range all {
		dst := filepath.Join(stage, f.name)
		label := f.name
		if len(all) > 1 {
			label = fmt.Sprintf("%s (%d/%d)", f.name, i+1, len(all))
		}
		if f.linkFrom != "" {
			how, err := in.place(f.linkFrom, dst, label, f.size)
			if err != nil {
				return nil, err
			}
			if how != "copied" {
				linked = true
			}
			continue
		}
		// A finished file in the stage was verified before it got its name,
		// so an interrupted install picks up where it stopped.
		if fileExists(dst) && (f.size <= 0 || sizeOf(dst) == f.size) {
			continue
		}
		if err := in.fetch.download(ctx, f.url, dst, label, f.size, f.sha256); err != nil {
			return nil, err
		}
	}

	if err := pruneStage(stage, all); err != nil {
		return nil, err
	}

	info, err := gguf.ReadFile(filepath.Join(stage, p.files[0].name))
	if err != nil {
		if errors.Is(err, gguf.ErrNotGGUF) {
			os.RemoveAll(stage)
			return nil, fmt.Errorf("%s is not a GGUF model file; alpaca runs GGUF weights only", p.source)
		}
		return nil, err
	}
	if info.IsProjector() {
		os.RemoveAll(stage)
		return nil, fmt.Errorf("%s is a vision projector, not a model; install the model it belongs to", p.source)
	}
	if info.IsPartial() {
		os.RemoveAll(stage)
		return nil, fmt.Errorf("%s holds %d of the model's %d layers: it is a speculative-decoding sidecar "+
			"(a multi-token-prediction head or a draft), not a model; install the repository's main weights", p.source, info.BlocksPresent, info.BlockCount)
	}

	m := &Model{
		Name:          p.name,
		Source:        p.source,
		Digest:        p.digest,
		Architecture:  info.Architecture,
		ParameterSize: info.ParameterSize(),
		Quantization:  info.Quantization(),
		ContextLength: info.ContextLength,
		Tools:         info.SupportsTools(),
		Params:        p.params,
		Linked:        linked || p.linked,
		InstalledAt:   time.Now().UTC(),
		Kind:          KindChat,
	}
	if info.IsEmbedding() {
		m.Kind = KindEmbedding
	}
	if m.Params.Temperature == nil {
		m.Params.Temperature = info.Temperature
	}
	if m.Params.TopK == nil {
		m.Params.TopK = info.TopK
	}
	if m.Params.TopP == nil {
		m.Params.TopP = info.TopP
	}
	for _, f := range p.files {
		m.Files = append(m.Files, f.name)
		m.Size += sizeOf(filepath.Join(stage, f.name))
	}
	if p.projector != nil {
		m.Projector = p.projector.name
		m.Size += sizeOf(filepath.Join(stage, p.projector.name))
	}
	if err := writeMeta(stage, m); err != nil {
		return nil, err
	}

	final := filepath.Join(in.store.dir, slug(p.name))
	if _, err := os.Stat(final); err == nil {
		trash := filepath.Join(in.store.dir, trashDir)
		if err := os.MkdirAll(trash, dirPerm); err != nil {
			return nil, err
		}
		aside := filepath.Join(trash, fmt.Sprintf("%s-%d", slug(p.name), time.Now().UnixNano()))
		if err := os.Rename(final, aside); err != nil {
			return nil, fmt.Errorf("replace the installed %s: %w", p.name, err)
		}
		defer os.RemoveAll(aside)
	}
	if err := os.Rename(stage, final); err != nil {
		return nil, fmt.Errorf("install %s: %w", p.name, err)
	}
	m.dir = final
	in.report(Progress{Status: "installed", File: p.name, Completed: m.Size, Total: m.Size})
	return m, nil
}

// upToDate reports an installed model that already has the plan's weights.
func (in *installer) upToDate(m *Model, p *plan) bool {
	if p.digest != "" {
		return m.Digest == p.digest
	}
	if len(p.files) > 0 && p.files[0].linkFrom != "" {
		// The same file on disk: the link still points at it, or a copy of
		// the same size is there.
		a, errA := os.Stat(p.files[0].linkFrom)
		b, errB := os.Stat(m.Path())
		return errA == nil && errB == nil && (os.SameFile(a, b) || a.Size() == b.Size())
	}
	return m.Source == p.source
}

// place puts a file that is already on this machine into the stage, cheapest
// way first: a hard link costs no space and survives the original's deletion;
// a symbolic link costs no space but does not; a copy always works.
func (in *installer) place(src, dst, label string, size int64) (string, error) {
	in.report(Progress{Status: "linking", File: label, Completed: 0, Total: size})
	if st, err := os.Stat(dst); err == nil {
		if sst, err := os.Stat(src); err == nil && os.SameFile(st, sst) {
			return "linked", nil
		}
		os.Remove(dst)
	}
	if _, err := os.Stat(src); err != nil {
		return "", fmt.Errorf("%s: %w", label, err)
	}
	if err := os.Link(src, dst); err == nil {
		in.report(Progress{Status: "linking", File: label, Completed: size, Total: size})
		return "linked", nil
	}
	if err := os.Symlink(src, dst); err == nil {
		in.report(Progress{Status: "linking", File: label, Completed: size, Total: size})
		return "symlinked", nil
	}
	if err := in.copyFile(src, dst, label, size); err != nil {
		return "", err
	}
	return "copied", nil
}

func (in *installer) copyFile(src, dst, label string, size int64) error {
	from, err := os.Open(src)
	if err != nil {
		return err
	}
	defer from.Close()
	part := dst + ".part"
	to, err := os.OpenFile(part, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer to.Close()
	var done int64
	buf := make([]byte, 4<<20)
	last := time.Time{}
	for {
		n, rerr := from.Read(buf)
		if n > 0 {
			if _, err := to.Write(buf[:n]); err != nil {
				os.Remove(part)
				return err
			}
			done += int64(n)
			if now := time.Now(); now.Sub(last) > 200*time.Millisecond {
				last = now
				in.report(Progress{Status: "copying", File: label, Completed: done, Total: size})
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			os.Remove(part)
			return rerr
		}
	}
	if err := to.Close(); err != nil {
		return err
	}
	return os.Rename(part, dst)
}

// pruneStage deletes anything in the stage the plan did not put there: the
// leftovers of an earlier, different attempt at the same name.
func pruneStage(stage string, keep []fileSpec) error {
	want := map[string]bool{}
	for _, f := range keep {
		want[f.name] = true
	}
	entries, err := os.ReadDir(stage)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !want[e.Name()] {
			if err := os.RemoveAll(filepath.Join(stage, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func sizeOf(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return st.Size()
}
