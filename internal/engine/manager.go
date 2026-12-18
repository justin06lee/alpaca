package engine

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/justin06lee/alpaca/internal/gguf"
	"github.com/justin06lee/alpaca/internal/models"
	"github.com/justin06lee/alpaca/internal/settings"
)

// Defaults for running a model.
const (
	// DefaultContext is the context window a model gets unless told
	// otherwise. Models now advertise windows of 128K tokens and more, and
	// reserving all of it costs gigabytes of memory a chat never uses.
	DefaultContext = 8192
	// DefaultKeepAlive is how long a model stays loaded after its last
	// request, as Ollama does.
	DefaultKeepAlive = 5 * time.Minute
	// loadTimeout bounds how long a model may take to load. A first load of
	// a large model reads every byte of it from disk.
	loadTimeout = 10 * time.Minute
	// stopGrace is how long llama-server gets to exit on its own.
	stopGrace = 5 * time.Second
)

// Options configures a Manager.
type Options struct {
	// Binary is the llama-server to run.
	Binary string
	Store  *models.Store
	// Context is the context window in tokens; 0 means DefaultContext,
	// capped at what the model supports.
	Context int
	// KeepAlive is how long an idle model stays loaded; 0 means
	// DefaultKeepAlive and a negative value keeps it loaded until Close.
	KeepAlive time.Duration
	// GPULayers is passed as -ngl when set; empty leaves llama.cpp to fit
	// as many layers as memory allows.
	GPULayers string
	// Logger receives llama-server's output at debug level.
	Logger *slog.Logger
	// UserAgent is used for installs made through the manager.
	UserAgent string
	// Settings holds the llama.cpp settings for every model and for each
	// one; nil means none are set.
	Settings *settings.Store
	// Session overrides settings for as long as this manager runs: --set
	// on the command line, and the ALPACA_* variables. Keys are canonical.
	Session map[string]string
}

// Manager runs llama-server processes on demand, one per loaded model. At
// most one chat model and one embedding model are kept loaded: on a machine
// with one GPU, two chat models would only fight over its memory.
type Manager struct {
	opts Options
	log  *slog.Logger

	mu     sync.Mutex
	procs  map[string]*proc
	closed bool

	versionOnce sync.Once
	version     string
	versionErr  error
}

// New builds a manager. Nothing runs until a model is first used.
func New(opts Options) *Manager {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if opts.KeepAlive == 0 {
		opts.KeepAlive = DefaultKeepAlive
	}
	// The older options are session settings in all but name.
	session := map[string]string{}
	if opts.Context > 0 {
		session["ctx-size"] = strconv.Itoa(opts.Context)
	}
	if opts.GPULayers != "" {
		session["n-gpu-layers"] = opts.GPULayers
	}
	for k, v := range opts.Session {
		session[k] = v
	}
	opts.Session = session
	return &Manager{opts: opts, log: opts.Logger, procs: map[string]*proc{}}
}

// Session is the settings this manager overrides for as long as it runs.
func (m *Manager) Session() map[string]string { return m.opts.Session }

// Store is the model store the manager runs from.
func (m *Manager) Store() *models.Store { return m.opts.Store }

// Binary is the llama-server the manager runs.
func (m *Manager) Binary() string { return m.opts.Binary }

// proc is one running llama-server.
type proc struct {
	model *models.Model
	cmd   *exec.Cmd
	base  string
	key   string

	ready    chan struct{}
	readyErr error
	loadTime time.Duration

	done    chan struct{}
	waitErr error

	tail *tailBuffer

	// fingerprint is the command line it was started with, minus the port:
	// when the settings would start it differently, it is restarted.
	fingerprint string

	// Guarded by Manager.mu.
	active    int
	idle      *time.Timer
	retired   bool
	keepAlive time.Duration
}

// acquire returns a running, loaded llama-server for the named model,
// starting one if needed. The release function must be called when the
// request is finished with it. loaded reports how long this call waited for
// the model to load, when it had to.
func (m *Manager) acquire(ctx context.Context, name string) (p *proc, release func(), loaded time.Duration, err error) {
	model, err := m.opts.Store.Get(name)
	if err != nil {
		var nf *models.NotFoundError
		if errors.As(err, &nf) {
			return nil, nil, 0, &StatusError{Status: http.StatusNotFound, Message: err.Error()}
		}
		return nil, nil, 0, err
	}
	plan, err := m.plan(model)
	if err != nil {
		return nil, nil, 0, err
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, nil, 0, errors.New("the engine is shutting down")
	}
	p = m.procs[model.Name]
	if p != nil && (p.exited() || !sameInstall(p.model, model) || p.fingerprint != plan.fingerprint) {
		// Crashed, reinstalled, or its settings changed since it was
		// started: start afresh.
		m.retireLocked(p)
		p = nil
	}
	started := false
	if p == nil {
		for _, other := range m.procs {
			if other.model.Kind == model.Kind {
				m.retireLocked(other)
			}
		}
		p, err = m.spawn(model, plan)
		if err != nil {
			m.mu.Unlock()
			return nil, nil, 0, err
		}
		m.procs[model.Name] = p
		started = true
	}
	p.active++
	p.keepAlive = plan.keepAlive
	if p.idle != nil {
		p.idle.Stop()
		p.idle = nil
	}
	m.mu.Unlock()

	var once sync.Once
	release = func() { once.Do(func() { m.release(p) }) }

	start := time.Now()
	select {
	case <-p.ready:
	case <-ctx.Done():
		release()
		return nil, nil, 0, ctx.Err()
	}
	if p.readyErr != nil {
		release()
		m.mu.Lock()
		if m.procs[model.Name] == p {
			delete(m.procs, model.Name)
		}
		m.mu.Unlock()
		return nil, nil, 0, p.readyErr
	}
	if started {
		loaded = p.loadTime
	} else if wait := time.Since(start); wait > 50*time.Millisecond {
		loaded = wait
	}
	return p, release, loaded, nil
}

func sameInstall(a, b *models.Model) bool {
	return a.Dir() == b.Dir() && a.InstalledAt.Equal(b.InstalledAt) && a.Path() == b.Path()
}

func (m *Manager) release(p *proc) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p.active--
	if p.active > 0 {
		return
	}
	if p.retired || m.closed {
		go p.stop()
		return
	}
	if p.keepAlive == 0 {
		// Unload as soon as the reply is done.
		delete(m.procs, p.model.Name)
		go p.stop()
		return
	}
	if p.keepAlive > 0 {
		p.idle = time.AfterFunc(p.keepAlive, func() {
			m.mu.Lock()
			if p.active > 0 || m.procs[p.model.Name] != p {
				m.mu.Unlock()
				return
			}
			delete(m.procs, p.model.Name)
			m.mu.Unlock()
			m.log.Debug("unloading idle model", "model", p.model.Name)
			p.stop()
		})
	}
}

// retireLocked takes p out of service: stopped now if nothing is using it,
// or as soon as the last request using it finishes.
func (m *Manager) retireLocked(p *proc) {
	if m.procs[p.model.Name] == p {
		delete(m.procs, p.model.Name)
	}
	p.retired = true
	if p.idle != nil {
		p.idle.Stop()
		p.idle = nil
	}
	if p.active == 0 {
		go p.stop()
	}
}

// Unload stops the named model's llama-server, if one is running. It is how
// a reinstall or a removal makes sure nothing keeps serving the old weights.
func (m *Manager) Unload(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, p := range m.procs {
		if key == name || strings.EqualFold(key, name) {
			m.retireLocked(p)
		}
	}
}

// Loaded lists the models currently loaded.
func (m *Manager) Loaded() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for name, p := range m.procs {
		if !p.exited() {
			out = append(out, name)
		}
	}
	return out
}

// Close stops every llama-server and waits for them to exit.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	procs := make([]*proc, 0, len(m.procs))
	for _, p := range m.procs {
		if p.idle != nil {
			p.idle.Stop()
		}
		procs = append(procs, p)
	}
	m.procs = map[string]*proc{}
	m.mu.Unlock()

	var wg sync.WaitGroup
	for _, p := range procs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.stop()
		}()
	}
	wg.Wait()
}

// launch is how a model will be started.
type launch struct {
	// args is llama-server's command line, less the port.
	args        []string
	ctx         int
	keepAlive   time.Duration
	fingerprint string
}

// resolve works out a model's settings: this session's, then the model's
// own, then the ones for every model, then what its publisher recommends.
func (m *Manager) resolve(model *models.Model) ([]settings.Value, error) {
	f, err := m.opts.Settings.Load()
	if err != nil {
		return nil, err
	}
	return settings.Resolve(f, model.Name, m.opts.Session, Recommended(model)), nil
}

// Recommended is the sampling the model's publisher suggests, from its GGUF
// header or Modelfile.
func Recommended(model *models.Model) map[string]string {
	out := map[string]string{}
	if t := model.Params.Temperature; t != nil {
		out["temperature"] = strconv.FormatFloat(*t, 'g', -1, 64)
	}
	if p := model.Params.TopP; p != nil {
		out["top-p"] = strconv.FormatFloat(*p, 'g', -1, 64)
	}
	if k := model.Params.TopK; k != nil {
		out["top-k"] = strconv.Itoa(*k)
	}
	return out
}

// plan builds the command line a model starts with. alpaca's own arguments
// come first and the settings after them, since llama-server keeps the last
// value it is given; the ones that keep the engine private come last of
// all, where nothing can undo them.
func (m *Manager) plan(model *models.Model) (*launch, error) {
	vals, err := m.resolve(model)
	if err != nil {
		return nil, err
	}
	l := &launch{keepAlive: m.opts.KeepAlive}

	l.ctx = DefaultContext
	if model.ContextLength > 0 && model.ContextLength < l.ctx {
		l.ctx = model.ContextLength
	}
	if v, ok := settings.Get(vals, "ctx-size"); ok {
		l.ctx, _ = strconv.Atoi(v.Value)
	}
	if v, ok := settings.Get(vals, "keep-alive"); ok {
		if d, err := settings.ParseKeepAlive(v.Value); err == nil {
			l.keepAlive = d
		}
	}

	args := []string{
		"--model", model.Path(),
		"--ctx-size", strconv.Itoa(l.ctx),
		// One conversation at a time gets the whole window. More slots
		// would split it, and a single GPU runs them no faster.
		"--parallel", "1",
	}
	if model.Kind == models.KindEmbedding {
		// An input must fit one physical batch to be embedded at all.
		batch := l.ctx
		if batch <= 0 {
			batch = DefaultContext
		}
		args = append(args, "--embeddings",
			"--batch-size", strconv.Itoa(batch), "--ubatch-size", strconv.Itoa(batch))
	} else {
		args = append(args, "--jinja", "--reasoning-format", "deepseek")
		if proj := model.ProjectorPath(); proj != "" {
			args = append(args, "--mmproj", proj)
		}
	}
	args = append(args, settings.LoadArgs(vals)...)
	if v, ok := settings.Get(vals, "draft-model"); ok && model.Kind != models.KindEmbedding {
		draft, err := m.opts.Store.Get(v.Value)
		if err != nil {
			return nil, fmt.Errorf("the draft model for %s: %w", model.Name, err)
		}
		args = append(args, "--spec-draft-model", draft.Path())
	}
	if v, ok := settings.Get(vals, "extra-args"); ok {
		extra, err := settings.ExtraArgs(v.Value)
		if err != nil {
			return nil, err
		}
		args = append(args, extra...)
	}
	args = append(args,
		"--alias", model.Name,
		"--host", "127.0.0.1",
		// Never reach the network, never serve a web page.
		"--offline",
		"--no-webui",
		"--log-colors", "off",
	)
	l.args = args
	l.fingerprint = strings.Join(args, "\x00")
	return l, nil
}

// spawn starts llama-server for a model. It returns at once; p.ready closes
// when the model has loaded or failed to.
func (m *Manager) spawn(model *models.Model, l *launch) (*proc, error) {
	// A sidecar installed before alpaca knew to refuse one: llama.cpp would
	// only crash on it, without a word about why.
	if info, err := gguf.ReadFile(model.Path()); err == nil && info.IsPartial() {
		return nil, &StatusError{Status: http.StatusUnprocessableEntity, Message: fmt.Sprintf(
			"%s is not a whole model: its file holds %d of the model's %d layers, a speculative-decoding sidecar. "+
				"Remove it (alpaca remove %s) and install the repository's main weights", model.Name, info.BlocksPresent, info.BlockCount, model.Name)}
	}
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	key, err := randomKey()
	if err != nil {
		return nil, err
	}
	args := append(append([]string(nil), l.args...), "--port", strconv.Itoa(port))

	cmd := exec.Command(m.opts.Binary, args...)
	cmd.Env = childEnv(key)
	cmd.Stdin = nil
	setProcAttrs(cmd)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout = cmd.Stderr

	p := &proc{
		model:       model,
		fingerprint: l.fingerprint,
		keepAlive:   l.keepAlive,
		cmd:         cmd,
		base:        "http://127.0.0.1:" + strconv.Itoa(port),
		key:         key,
		ready:       make(chan struct{}),
		done:        make(chan struct{}),
		tail:        &tailBuffer{max: 40},
	}
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start llama-server: %w", err)
	}
	m.log.Debug("starting model", "model", model.Name, "pid", cmd.Process.Pid, "port", port, "ctx", l.ctx)

	logDone := make(chan struct{})
	go func() {
		defer close(logDone)
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			p.tail.add(line)
			m.log.Debug("llama-server", "model", model.Name, "line", line)
		}
	}()
	go func() {
		// Wait must not run until the output is drained, or the pipe is
		// closed under the reader.
		<-logDone
		p.waitErr = cmd.Wait()
		close(p.done)
	}()
	go func() {
		p.readyErr = p.waitReady()
		p.loadTime = time.Since(start)
		if p.readyErr != nil {
			p.stop()
		}
		close(p.ready)
	}()
	return p, nil
}

// waitReady polls /health until the model is loaded, the process dies, or
// loading takes too long.
func (p *proc) waitReady() error {
	client := &http.Client{Timeout: 2 * time.Second}
	deadline := time.NewTimer(loadTimeout)
	defer deadline.Stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-p.done:
			what := "llama-server exited while loading " + p.model.Name
			var exit *exec.ExitError
			if errors.As(p.waitErr, &exit) && exit.ExitCode() == -1 {
				// Killed by a signal: a crash, which llama.cpp does not
				// explain in its log.
				what = fmt.Sprintf("llama-server crashed (%s) while loading %s; this llama.cpp build (%s) may not support it", exit.ProcessState.String(), p.model.Name, Build)
			}
			return p.failure(what)
		case <-deadline.C:
			return p.failure(fmt.Sprintf("%s did not finish loading within %s", p.model.Name, loadTimeout))
		case <-tick.C:
		}
		resp, err := client.Get(p.base + "/health")
		if err != nil {
			continue
		}
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			return nil
		}
	}
}

// failure describes a llama-server that did not come up, with the last
// things it said: that is where "unknown model architecture" or "out of
// memory" will be.
func (p *proc) failure(what string) error {
	lines := p.tail.lines()
	var useful []string
	for _, l := range lines {
		lower := strings.ToLower(l)
		if strings.Contains(lower, "error") || strings.Contains(lower, "failed") ||
			strings.Contains(lower, "unknown") || strings.Contains(lower, "unsupported") ||
			strings.Contains(lower, "out of memory") {
			useful = append(useful, stripLogPrefix(l))
		}
	}
	if len(useful) == 0 && len(lines) > 0 {
		start := len(lines) - 5
		if start < 0 {
			start = 0
		}
		for _, l := range lines[start:] {
			useful = append(useful, stripLogPrefix(l))
		}
	}
	if len(useful) > 6 {
		useful = useful[len(useful)-6:]
	}
	msg := what
	if len(useful) > 0 {
		msg += ":\n  " + strings.Join(useful, "\n  ")
	}
	return errors.New(msg)
}

var logPrefix = regexp.MustCompile(`^[\d.]+ [A-Z] [a-z]+ +[a-z_]*: ?`)

func stripLogPrefix(line string) string {
	return strings.TrimSpace(logPrefix.ReplaceAllString(line, ""))
}

func (p *proc) exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// stop asks llama-server to exit, and kills it if it will not.
func (p *proc) stop() {
	if p.exited() {
		return
	}
	terminate(p.cmd.Process)
	select {
	case <-p.done:
	case <-time.After(stopGrace):
		_ = p.cmd.Process.Kill()
		<-p.done
	}
}

// childEnv is the environment llama-server runs with: alpaca's own, minus
// every LLAMA_* and Hugging Face variable. llama-server reads its options
// from LLAMA_ARG_* variables, and one left in a shell profile could switch on
// its shell tools, its web UI or a download; none of that may leak in. The
// key travels in the environment because a command line is readable by
// every user on the machine.
func childEnv(key string) []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		upper := strings.ToUpper(name)
		if strings.HasPrefix(upper, "LLAMA_") || strings.HasPrefix(upper, "HF_") ||
			strings.HasPrefix(upper, "HUGGING_FACE") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "LLAMA_API_KEY="+key)
}

func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("find a free port: %w", err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

func randomKey() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// tailBuffer keeps the last lines a process printed.
type tailBuffer struct {
	mu  sync.Mutex
	max int
	buf []string
}

func (t *tailBuffer) add(line string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, line)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
}

func (t *tailBuffer) lines() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.buf...)
}

// Version reports the engine's version, asking llama-server once.
func (m *Manager) Version(ctx context.Context) (string, error) {
	m.versionOnce.Do(func() {
		m.version, m.versionErr = BinaryVersion(m.opts.Binary)
	})
	return m.version, m.versionErr
}

var versionLine = regexp.MustCompile(`version: (\S+) \(build (\d+)`)

// BinaryVersion runs llama-server --version and returns "b<build>" or the
// version it printed.
func BinaryVersion(binary string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "--version")
	cmd.Env = childEnv("unused")
	out, err := cmd.CombinedOutput()
	if m := versionLine.FindSubmatch(out); m != nil {
		return "b" + string(m[2]), nil
	}
	if err != nil {
		return "", fmt.Errorf("run %s --version: %w", binary, err)
	}
	return "unknown", nil
}

// StatusError is a failure with the HTTP status the gateway should report.
type StatusError struct {
	Status  int
	Message string
}

func (e *StatusError) Error() string { return e.Message }

// StatusCode is the HTTP status for the failure.
func (e *StatusError) StatusCode() int { return e.Status }

// ClientMessage is what a client is told.
func (e *StatusError) ClientMessage() string { return e.Message }
