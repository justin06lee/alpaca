package computer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	"github.com/justin06lee/alpaca/internal/models"
	"github.com/justin06lee/bangboo/desks"
)

// hollow is the program that runs desks. alpaca fetches it the way it
// fetches llama.cpp: one pinned release, each file checked against a SHA-256
// compiled in here, kept in alpaca's own folder. It is run as a child of the
// chat for desks on this machine, and sent over ssh to a machine picked from
// the tailnet.

// HollowVersion is the hollow release alpaca installs.
const HollowVersion = "v0.4.0"

const hollowBase = "https://github.com/justin06lee/hollow/releases/download/" + HollowVersion + "/"

type hollowAsset struct {
	name   string
	size   int64
	sha256 string
}

// hollowAssets maps GOOS/GOARCH to the host binary for it. A Mac host needs
// Apple silicon and macOS 13; a Linux host needs x86_64 and KVM.
var hollowAssets = map[string]hollowAsset{
	"darwin/arm64": {"hollow-darwin-arm64", 17043648, "19aee92b4a493ecab8ba8558643706da9768de1d665358905954cf5ed8720936"},
	"linux/amd64":  {"hollow-linux-amd64", 17965216, "30577cec739be893c1111568e647456909eca542ddcdb45c7314f6186502db24"},
}

// localPort is where this machine's host listens, on loopback, when the
// port is free.
const localPort = 7170

// Step is how far a setup has got: what it is doing, and how much of that
// is done from 0 to 1, or -1 when there is no telling.
type Step struct {
	Text string
	Frac float64
}

// UserAgent is what alpaca's downloads say they are; main sets it.
var UserAgent = "alpaca"

// hollowBinary is the hollow for a platform, fetched if alpaca does not
// have it. ALPACA_HOLLOW_FILES names a folder to copy the release files
// from instead of downloading them; they are checked all the same.
func hollowBinary(ctx context.Context, platform string, progress func(Step)) (string, error) {
	a, ok := hollowAssets[platform]
	if !ok {
		return "", fmt.Errorf("hollow has no host for %s: it runs desks on Apple silicon Macs and on x86_64 Linux with KVM", platform)
	}
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	dst := filepath.Join(dir, "hollow-"+HollowVersion, a.name)
	if sum, err := fileSHA256(dst); err == nil && sum == a.sha256 {
		return dst, nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return "", err
	}
	if from := os.Getenv("ALPACA_HOLLOW_FILES"); from != "" {
		src := filepath.Join(from, a.name)
		sum, err := fileSHA256(src)
		if err != nil {
			return "", err
		}
		if sum != a.sha256 {
			return "", fmt.Errorf("%s is not hollow %s: its SHA-256 is %s", src, HollowVersion, sum)
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return "", err
		}
		if err := atomicfile.Write(dst, data, 0o700); err != nil {
			return "", err
		}
		return dst, os.Chmod(dst, 0o700)
	}
	err = models.DownloadFile(ctx, hollowBase+a.name, dst, a.size, a.sha256, UserAgent, func(p models.Progress) {
		step := Step{Text: "downloading hollow " + HollowVersion, Frac: -1}
		if p.Total > 0 {
			step.Frac = float64(p.Completed) / float64(p.Total)
		}
		progress(step)
	})
	if err != nil {
		return "", fmt.Errorf("downloading hollow %s: %w", HollowVersion, err)
	}
	return dst, os.Chmod(dst, 0o700)
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// --- this machine -----------------------------------------------------------

// local is what alpaca remembers of the host on this machine.
type local struct {
	Name string `json:"name"`
	Port int    `json:"port"`
}

const localFile = "local.json"

// registry is the hosts as they are now.
func (c *Computer) registry() *desks.Hosts {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hosts
}

func (c *Computer) localPath() string { return filepath.Join(c.registry().Dir(), localFile) }

func (c *Computer) readLocal() (local, bool) {
	var l local
	data, err := os.ReadFile(c.localPath())
	if err != nil || json.Unmarshal(data, &l) != nil || l.Name == "" || l.Port == 0 {
		return local{}, false
	}
	return l, true
}

// CanHostHere reports whether this machine can run desks, and why not.
func CanHostHere() error {
	platform := runtime.GOOS + "/" + runtime.GOARCH
	if _, ok := hollowAssets[platform]; !ok {
		return fmt.Errorf("this machine cannot run desks: hollow needs an Apple silicon Mac or x86_64 Linux with KVM, and this is %s", platform)
	}
	if runtime.GOOS == "linux" {
		if _, err := os.Stat("/dev/kvm"); err != nil {
			return errors.New("this machine cannot run desks: there is no /dev/kvm; turn on virtualization (VT-x or AMD-V) in its firmware")
		}
	}
	return nil
}

// SetUpHere makes this machine a host: it fetches hollow, starts it for
// this chat, and builds the desk image if there is none, which is the long
// part. It reports the host's name.
func (c *Computer) SetUpHere(ctx context.Context, progress func(Step)) (string, error) {
	if err := CanHostHere(); err != nil {
		return "", err
	}
	if _, err := hollowBinary(ctx, runtime.GOOS+"/"+runtime.GOARCH, progress); err != nil {
		return "", err
	}
	progress(Step{Text: "starting hollow on this machine", Frac: -1})
	l, err := c.startLocal(ctx)
	if err != nil {
		return "", err
	}
	if err := c.buildImage(ctx, l.Name, progress); err != nil {
		return "", err
	}
	return l.Name, nil
}

// startLocal makes sure this machine's host is up, starting it as a child
// of this process when nothing answers, and files it with the hosts. Another
// alpaca's host on the same folder is used as it is: hollow keeps two from
// sharing one.
func (c *Computer) startLocal(ctx context.Context) (local, error) {
	c.localMu.Lock()
	defer c.localMu.Unlock()
	hosts := c.registry()
	dir := hosts.Dir()
	state := filepath.Join(dir, "hollow")
	l, known := c.readLocal()
	if known && c.childRunning() && helloAt(ctx, l.Port) {
		return l, nil
	}
	if known && tokenAnswers(ctx, state, l.Port) {
		return l, nil // another chat's
	}
	bin, err := hollowBinary(ctx, runtime.GOOS+"/"+runtime.GOARCH, func(Step) {})
	if err != nil {
		return local{}, err
	}
	port := localPort
	if known {
		port = l.Port
	}
	if !portFree(port) {
		if port, err = freePort(); err != nil {
			return local{}, err
		}
	}
	if err := os.MkdirAll(state, 0o700); err != nil {
		return local{}, err
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	cmd := exec.Command(bin, "serve", "--addr", addr, "--state", state, "--quiet", "--with-stdin", "--idle", "30m")
	// Its stdin is a pipe this process holds open: when alpaca goes, however
	// it goes, the pipe closes and the host stops, with its desks.
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return local{}, err
	}
	logs := &tailBuffer{max: 4 << 10}
	cmd.Stderr = logs
	if err := cmd.Start(); err != nil {
		return local{}, fmt.Errorf("starting hollow: %w", err)
	}
	done := make(chan struct{})
	c.child, c.childIn, c.childDone = cmd, stdin, done
	go func() {
		_ = cmd.Wait()
		close(done)
	}()

	out, errText, err := run(ctx, nil, bin, "connect", "--state", state, "--port", strconv.Itoa(port), "--wait", "30s", "--json")
	var info struct {
		Code string `json:"code"`
	}
	if err != nil || json.Unmarshal([]byte(out), &info) != nil || info.Code == "" {
		c.stopChild()
		why := lastLine(logs.String()+"\n"+errText, err)
		return local{}, fmt.Errorf("hollow did not start on this machine: %s", why)
	}
	h, err := hosts.Add(info.Code, "")
	if err != nil {
		c.stopChild()
		return local{}, err
	}
	l = local{Name: h.Name, Port: port}
	data, _ := json.Marshal(l)
	if err := atomicfile.Write(c.localPath(), append(data, '\n'), 0o600); err != nil {
		c.stopChild()
		return local{}, err
	}
	return l, nil
}

// ensureLocal starts this machine's host when a desk is about to start on
// it and it is not up: every chat after the one that set it up.
func (c *Computer) ensureLocal(ctx context.Context, host string) error {
	l, known := c.readLocal()
	if !known || l.Name != host {
		return nil
	}
	_, err := c.startLocal(ctx)
	return err
}

// stopChild stops the host this process started; c.localMu is held.
func (c *Computer) stopChild() {
	if c.child == nil {
		return
	}
	_ = c.childIn.Close()
	select {
	case <-c.childDone:
	case <-time.After(12 * time.Second):
		_ = c.child.Process.Kill()
		<-c.childDone
	}
	c.child, c.childIn, c.childDone = nil, nil, nil
}

// childRunning reports whether the host this process started is still up;
// c.localMu is held.
func (c *Computer) childRunning() bool {
	if c.child == nil {
		return false
	}
	select {
	case <-c.childDone:
		return false
	default:
		return true
	}
}

// Close stops this machine's host if this chat started it. Its desks go
// with it.
func (c *Computer) Close() {
	c.localMu.Lock()
	defer c.localMu.Unlock()
	c.stopChild()
}

func portFree(port int) bool {
	l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return false
	}
	l.Close()
	return true
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func helloAt(ctx context.Context, port int) bool {
	_, ok := knock(ctx, "http://"+net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	return ok
}

// tokenAnswers reports a host on port that takes the token in state: the
// one that belongs to this folder, not some other hollow on the port.
func tokenAnswers(ctx context.Context, state string, port int) bool {
	token, err := os.ReadFile(filepath.Join(state, "token"))
	if err != nil {
		return false
	}
	base := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	var status map[string]any
	return hollowGet(ctx, base, strings.TrimSpace(string(token)), "/v1/status", &status) == nil
}

// --- the desk image ---------------------------------------------------------

// image is a host's answer about its Linux image.
type image struct {
	State    string  `json:"state"` // missing, pulling, provisioning, ready, failed
	Progress string  `json:"progress"`
	Percent  float64 `json:"percent"`
	Error    string  `json:"error"`
}

// imageWait bounds a build: the download is small, but the image's first
// boot installs a few hundred packages over the host's own link.
const imageWait = 50 * time.Minute

// buildImage has a host build its desk image if it has none, and waits.
func (c *Computer) buildImage(ctx context.Context, host string, progress func(Step)) error {
	c.mu.Lock()
	h, ok := c.hosts.Get(host)
	hosts := c.hosts
	c.mu.Unlock()
	if !ok {
		return ErrNoSuchHost(host)
	}
	base, err := hosts.Reach(ctx, host)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, imageWait)
	defer cancel()
	asked, failed := false, 0
	for {
		var img image
		if err := hollowGet(ctx, base, h.Token, "/v1/images/linux", &img); err != nil {
			return fmt.Errorf("asking %s about its desk image: %w", host, err)
		}
		switch img.State {
		case "ready":
			return nil
		case "failed":
			// Asked to try again, a host may still show the last try's
			// failure for a moment.
			if failed++; asked && failed > 3 {
				return fmt.Errorf("%s could not build its desk image: %s", host, img.Error)
			}
			if asked {
				break
			}
			fallthrough // a failure from an earlier try: try again
		case "missing", "":
			if asked {
				break
			}
			if err := hollowPost(ctx, base, h.Token, "/v1/images/linux/pull"); err != nil {
				return fmt.Errorf("asking %s to build its desk image: %w", host, err)
			}
		}
		asked = true
		step := Step{Text: "building the desk image on " + host, Frac: img.Percent / 100}
		if img.Progress != "" {
			step.Text += " · " + img.Progress
		}
		if img.Percent <= 0 {
			step.Frac = -1
		}
		progress(step)
		select {
		case <-ctx.Done():
			return fmt.Errorf("building the desk image on %s: %w", host, ctx.Err())
		case <-time.After(2 * time.Second):
		}
	}
}

var hollowHTTP = &http.Client{Timeout: 20 * time.Second}

func hollowGet(ctx context.Context, base, token, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+path, nil)
	if err != nil {
		return err
	}
	return hollowDo(req, token, out)
}

func hollowPost(ctx context.Context, base, token, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+path, nil)
	if err != nil {
		return err
	}
	return hollowDo(req, token, nil)
}

func hollowDo(req *http.Request, token string, out any) error {
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", UserAgent)
	resp, err := hollowHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	// A build already under way is what was asked for.
	if resp.StatusCode == http.StatusConflict && req.Method == http.MethodPost {
		return nil
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &e) == nil && e.Error != "" {
			return errors.New(e.Error)
		}
		return fmt.Errorf("%s answered %s", req.URL.Host, resp.Status)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(body, out)
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf.Write(p)
	if over := t.buf.Len() - t.max; over > 0 {
		t.buf.Next(over)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.buf.String()
}
