// Package searxng installs a private SearXNG — the metasearch engine alpaca's
// web search runs through — and runs it on this machine for the gateway.
//
// SearXNG is a Python program. alpaca does not depend on whatever Python the
// machine has: it fetches a pinned uv, which fetches a Python of its own and
// SearXNG's dependencies into alpaca's config directory. Everything lives in
// one folder there, and removing it removes all of it.
//
// The instance listens on loopback only, on a port picked when it starts,
// with a secret made for that run. It starts on the first search and stops
// with the gateway. Searches leave the machine only from it, to the search
// engines it asks; nothing is sent anywhere until the model searches.
package searxng

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/justin06lee/alpaca/internal/atomicfile"
	"github.com/justin06lee/alpaca/internal/config"
	"github.com/justin06lee/alpaca/internal/engine"
	"github.com/justin06lee/alpaca/internal/models"
	"github.com/justin06lee/alpaca/internal/search"
)

// The pinned SearXNG: a commit of its main branch, and the SHA-256 of
// GitHub's archive of it. Moving to a newer one means updating both from a
// fresh download.
const (
	Commit     = "24d2ed53d4df3d2693700beae5c2db3a610e67e3"
	sourceSize = 7002194
	sourceSHA  = "cdc14424cdec78e624d4e2cd3748d147630c110073f6ad678af0a2435549415a"
	sourceURL  = "https://github.com/searxng/searxng/archive/" + Commit + ".tar.gz"
)

// The pinned uv, which installs the Python and the packages. Checksums are
// the release's own asset digests.
const uvVersion = "0.13.16"

type asset struct {
	name   string
	size   int64
	sha256 string
}

var uvAssets = map[string]asset{
	"darwin/arm64":  {"uv-aarch64-apple-darwin.tar.gz", 15120799, "6705a3fdf9d789910aeb02bcd0b5aa865c62e7a524c5ef997599f263d98ec94c"},
	"darwin/amd64":  {"uv-x86_64-apple-darwin.tar.gz", 18082272, "e76e05d64074f93886ea529d35cbadea6e416761c901912ccf2e921529b51ef2"},
	"linux/amd64":   {"uv-x86_64-unknown-linux-musl.tar.gz", 19444407, "c8fea3319e17287db480499fc84d24047001f5d556415e119101efefa16b1121"},
	"linux/arm64":   {"uv-aarch64-unknown-linux-musl.tar.gz", 17802455, "c77507dc9736990c165d85d770dd71429145adbca18e26e08a0576d095521511"},
	"windows/amd64": {"uv-x86_64-pc-windows-msvc.zip", 16127513, "340717c4fb84fe07e4ffe8fa44c2108626992f7a0c8607dfe780ff7cb915c351"},
	"windows/arm64": {"uv-aarch64-pc-windows-msvc.zip", 16354280, "9d09bd370f43ddaeca5cafab8e4df35388ddd4997a93313c2e7bcb567f7af2c6"},
}

const uvBase = "https://github.com/astral-sh/uv/releases/download/" + uvVersion + "/"

// pythonVersion is the Python SearXNG runs on: one its release supports,
// fetched by uv whatever the machine already has.
const pythonVersion = "3.13"

// settings is SearXNG's configuration: its defaults, plus JSON output —
// which is how alpaca reads results — and none of the protections a public
// instance needs. Port, bind address and secret come from the environment
// at each start.
const settings = `# Written by alpaca. Replaced when web search is reinstalled.
use_default_settings: true
general:
  instance_name: alpaca
server:
  limiter: false
  image_proxy: false
  public_instance: false
search:
  formats: [html, json]
`

// Dir is where everything lives.
func Dir() (string, error) { return config.Subdir("search") }

// python is the virtual environment's interpreter.
func python(dir string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(dir, "venv", "Scripts", "python.exe")
	}
	return filepath.Join(dir, "venv", "bin", "python")
}

// Installed reports whether the pinned SearXNG is installed and complete.
func Installed() bool {
	dir, err := Dir()
	if err != nil {
		return false
	}
	current, err := os.ReadFile(filepath.Join(dir, "current"))
	if err != nil || strings.TrimSpace(string(current)) != Commit {
		return false
	}
	_, err = os.Stat(python(dir))
	return err == nil
}

// Install fetches uv, a Python, SearXNG and its dependencies, and checks the
// result starts. Running it again over a finished install does nothing.
func Install(ctx context.Context, userAgent string, progress func(models.Progress)) error {
	if progress == nil {
		progress = func(models.Progress) {}
	}
	dir, err := Dir()
	if err != nil {
		return err
	}
	unlock, err := config.LockFile(filepath.Join(dir, ".install.lock"))
	if err != nil {
		return err
	}
	defer unlock()
	if Installed() {
		progress(models.Progress{Status: "up to date", File: "SearXNG"})
		return nil
	}

	incoming := filepath.Join(dir, ".incoming")
	if err := os.MkdirAll(incoming, 0o700); err != nil {
		return err
	}
	uv, err := fetchUV(ctx, dir, incoming, userAgent, progress)
	if err != nil {
		return err
	}

	archive := filepath.Join(incoming, "searxng-"+Commit[:12]+".tar.gz")
	progress(models.Progress{Status: "downloading", File: "SearXNG"})
	if err := models.DownloadFile(ctx, sourceURL, archive, sourceSize, sourceSHA, userAgent, progress); err != nil {
		return fmt.Errorf("download SearXNG: %w", err)
	}
	src := filepath.Join(incoming, "src")
	os.RemoveAll(src)
	if err := engine.Unpack(archive, src); err != nil {
		return fmt.Errorf("unpack SearXNG: %w", err)
	}
	src = soleDir(src)

	// The old environment goes first: it is rebuilt from scratch.
	os.Remove(filepath.Join(dir, "current"))
	venv := filepath.Join(dir, "venv")
	os.RemoveAll(venv)
	env := uvEnv(dir, incoming)
	steps := []struct {
		status string
		args   []string
	}{
		{"fetching Python " + pythonVersion, []string{"venv", "--python", pythonVersion, "--python-preference", "only-managed", "--relocatable", venv}},
		{"installing SearXNG's packages", []string{"pip", "install", "--python", python(dir), "-r", filepath.Join(src, "requirements.txt"), "setuptools", "wheel"}},
		{"installing SearXNG", []string{"pip", "install", "--python", python(dir), "--no-build-isolation", src}},
	}
	for _, step := range steps {
		progress(models.Progress{Status: step.status})
		// These steps download and say nothing for minutes on a slow line;
		// a heartbeat says they are still going.
		stop := heartbeat(step.status, progress)
		err := runUV(ctx, uv, env, step.args...)
		stop()
		if err != nil {
			return fmt.Errorf("%s: %w", step.status, err)
		}
	}
	if err := atomicfile.Write(filepath.Join(dir, "settings.yml"), []byte(settings), 0o600); err != nil {
		return err
	}

	progress(models.Progress{Status: "starting it once to check"})
	inst := Start(dir)
	defer inst.Stop()
	waitCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if err := inst.wait(waitCtx); err != nil {
		return fmt.Errorf("SearXNG installed but does not start: %w", err)
	}

	if err := atomicfile.Write(filepath.Join(dir, "current"), []byte(Commit+"\n"), 0o600); err != nil {
		return err
	}
	// The download cache and the source are only needed to install.
	os.RemoveAll(incoming)
	progress(models.Progress{Status: "installed", File: "SearXNG"})
	return nil
}

// Remove deletes the install, Python and all.
func Remove() error {
	dir, err := Dir()
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// fetchUV downloads the pinned uv once and returns its path.
func fetchUV(ctx context.Context, dir, incoming, userAgent string, progress func(models.Progress)) (string, error) {
	name := "uv"
	if runtime.GOOS == "windows" {
		name = "uv.exe"
	}
	bin := filepath.Join(dir, "uv-"+uvVersion, name)
	if _, err := os.Stat(bin); err == nil {
		return bin, nil
	}
	key := runtime.GOOS + "/" + runtime.GOARCH
	a, ok := uvAssets[key]
	if !ok {
		return "", fmt.Errorf("alpaca cannot install web search on %s; run a SearXNG yourself and start alpaca serve with --search searxng --search-url", key)
	}
	archive := filepath.Join(incoming, a.name)
	if err := models.DownloadFile(ctx, uvBase+a.name, archive, a.size, a.sha256, userAgent, progress); err != nil {
		return "", fmt.Errorf("download uv: %w", err)
	}
	tmp := filepath.Join(incoming, "uv")
	os.RemoveAll(tmp)
	if err := engine.Unpack(archive, tmp); err != nil {
		return "", fmt.Errorf("unpack uv: %w", err)
	}
	if _, err := os.Stat(filepath.Join(tmp, name)); err != nil {
		return "", fmt.Errorf("%s has no %s in it", a.name, name)
	}
	os.RemoveAll(filepath.Dir(bin))
	if err := os.Rename(tmp, filepath.Dir(bin)); err != nil {
		return "", err
	}
	return bin, nil
}

// uvEnv keeps uv's Python, cache and settings inside alpaca's folder, away
// from any uv setup the user has.
func uvEnv(dir, incoming string) []string {
	env := make([]string, 0, len(os.Environ())+4)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "UV_") && !strings.HasPrefix(kv, "VIRTUAL_ENV=") && !strings.HasPrefix(kv, "PYTHON") {
			env = append(env, kv)
		}
	}
	return append(env,
		"UV_PYTHON_INSTALL_DIR="+filepath.Join(dir, "python"),
		"UV_CACHE_DIR="+filepath.Join(incoming, "cache"),
		"UV_NO_CONFIG=1",
		"UV_NO_PROGRESS=1",
	)
}

// heartbeat reports a long step's elapsed time every few seconds until
// stopped.
func heartbeat(status string, progress func(models.Progress)) (stop func()) {
	done := make(chan struct{})
	start := time.Now()
	go func() {
		tick := time.NewTicker(3 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				progress(models.Progress{Status: status, File: fmt.Sprintf("%ds", int(time.Since(start).Seconds()))})
			}
		}
	}()
	return func() { close(done) }
}

// runUV runs one uv step, returning the tail of its output if it fails.
func runUV(ctx context.Context, uv string, env []string, args ...string) error {
	cmd := exec.CommandContext(ctx, uv, args...)
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		text := strings.TrimSpace(out.String())
		if len(text) > 1500 {
			text = "…" + text[len(text)-1500:]
		}
		return fmt.Errorf("%v\n%s", err, text)
	}
	return nil
}

// --- running it ---------------------------------------------------------------

// Instance is a SearXNG this process started.
type Instance struct {
	dir string

	mu    sync.Mutex
	cmd   *exec.Cmd
	url   string
	done  chan struct{} // closed when the process exits
	err   error         // why it could not start or stopped
	ready bool
}

// Start launches SearXNG from the install in dir, without waiting for it.
func Start(dir string) *Instance {
	i := &Instance{dir: dir, done: make(chan struct{})}
	port, err := freePort()
	if err != nil {
		i.err = err
		close(i.done)
		return i
	}
	secret := make([]byte, 24)
	_, _ = rand.Read(secret)
	i.url = "http://127.0.0.1:" + strconv.Itoa(port)

	cmd := exec.Command(python(dir), "-m", "searx.webapp")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"SEARXNG_SETTINGS_PATH="+filepath.Join(dir, "settings.yml"),
		"SEARXNG_BIND_ADDRESS=127.0.0.1",
		"SEARXNG_PORT="+strconv.Itoa(port),
		"SEARXNG_SECRET="+hex.EncodeToString(secret),
	)
	logFile, err := os.Create(filepath.Join(dir, "searxng.log"))
	if err == nil {
		cmd.Stdout, cmd.Stderr = logFile, logFile
	}
	setProcAttrs(cmd)
	if err := cmd.Start(); err != nil {
		if logFile != nil {
			logFile.Close()
		}
		i.err = err
		close(i.done)
		return i
	}
	i.cmd = cmd
	go func() {
		err := cmd.Wait()
		if logFile != nil {
			logFile.Close()
		}
		i.mu.Lock()
		if i.err == nil {
			i.err = fmt.Errorf("SearXNG stopped: %v (see %s)", err, filepath.Join(dir, "searxng.log"))
		}
		i.mu.Unlock()
		close(i.done)
	}()
	return i
}

// wait blocks until the instance answers its health check.
func (i *Instance) wait(ctx context.Context) error {
	i.mu.Lock()
	ready := i.ready
	i.mu.Unlock()
	if ready {
		return nil
	}
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	client := &http.Client{Timeout: 2 * time.Second}
	for {
		select {
		case <-i.done:
			i.mu.Lock()
			defer i.mu.Unlock()
			return i.err
		case <-ctx.Done():
			return fmt.Errorf("SearXNG did not start in time: %w", ctx.Err())
		case <-tick.C:
		}
		resp, err := client.Get(i.url + "/healthz")
		if err != nil {
			continue
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			i.mu.Lock()
			i.ready = true
			i.mu.Unlock()
			return nil
		}
	}
}

// Stop ends the instance.
func (i *Instance) Stop() {
	i.mu.Lock()
	cmd := i.cmd
	if i.err == nil {
		i.err = errors.New("SearXNG was stopped")
	}
	i.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		stopProcess(cmd)
		select {
		case <-i.done:
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
		}
	}
}

// soleDir descends into a folder's only subfolder: GitHub's archives carry
// a metadata entry beside their top folder, so it is not stripped.
func soleDir(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return dir
	}
	var only string
	for _, e := range entries {
		switch {
		case e.IsDir() && only == "":
			only = e.Name()
		case e.IsDir():
			return dir
		}
	}
	if only == "" {
		return dir
	}
	if _, err := os.Stat(filepath.Join(dir, "requirements.txt")); err == nil {
		return dir
	}
	return filepath.Join(dir, only)
}

func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// --- the search provider ----------------------------------------------------------

// Provider is web search through the installed SearXNG, started on the first
// search and kept running until Close.
type Provider struct {
	dir string

	mu     sync.Mutex
	inst   *Instance
	client search.Provider
}

// NewProvider uses the install in alpaca's config directory.
func NewProvider() (*Provider, error) {
	if !Installed() {
		return nil, errors.New("web search is not installed: run `alpaca install search`")
	}
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	return &Provider{dir: dir}, nil
}

// Name names the provider for /api/info and the logs.
func (p *Provider) Name() string { return "searxng (alpaca's own)" }

// Search starts the instance if it is not running, then searches it.
func (p *Provider) Search(ctx context.Context, query string, limit int) ([]search.Result, error) {
	c, err := p.running(ctx)
	if err != nil {
		return nil, err
	}
	return c.Search(ctx, query, limit)
}

// running returns a client for a live instance, starting one if the last
// has not started yet or has died.
func (p *Provider) running(ctx context.Context) (search.Provider, error) {
	p.mu.Lock()
	if p.inst != nil {
		select {
		case <-p.inst.done:
			p.inst, p.client = nil, nil // it died; start another
		default:
		}
	}
	if p.inst == nil {
		p.inst = Start(p.dir)
		if p.inst.url == "" {
			err := p.inst.err
			p.inst = nil
			p.mu.Unlock()
			return nil, err
		}
		c, err := search.NewSearXNG(p.inst.url)
		if err != nil {
			p.mu.Unlock()
			return nil, err
		}
		p.client = c
	}
	inst, c := p.inst, p.client
	p.mu.Unlock()

	// A cold start imports SearXNG and its engines: a few seconds.
	waitCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if err := inst.wait(waitCtx); err != nil {
		return nil, err
	}
	return c, nil
}

// Close stops the instance, if one is running.
func (p *Provider) Close() {
	p.mu.Lock()
	inst := p.inst
	p.inst, p.client = nil, nil
	p.mu.Unlock()
	if inst != nil {
		inst.Stop()
	}
}
