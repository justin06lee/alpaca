// Package computer is the model's own computer: desks, small Linux VMs on
// the user's hollow hosts, driven through bangboo's desks library, which is
// compiled into alpaca. Nothing else needs installing on this machine: alpaca
// keeps its own list of hosts, starts a desk the first time the model
// reaches for one, closes it when the chat ends, and saves the screenshots
// the desk sends back.
package computer

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/justin06lee/alpaca/internal/agent"
	"github.com/justin06lee/alpaca/internal/config"
	"github.com/justin06lee/bangboo/desks"
)

// keepScreens is how many screenshots stay on disk.
const keepScreens = 60

// callLimit bounds one call: a desk boots in about twenty seconds and a
// command may run for ten minutes.
const callLimit = 11 * time.Minute

// HollowPort is the port a hollow host listens on unless told otherwise.
const HollowPort = 7070

// ErrNoHosts means alpaca knows no hollow host to start a desk on.
var ErrNoHosts = errors.New("no computer yet: alpaca knows no hollow host — add one with alpaca computer add <connect code>")

// Dir is where the computer's state lives: the hosts and their tokens.
func Dir() (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "computer"), nil
}

// OpenHosts opens alpaca's list of hollow hosts.
func OpenHosts() (*desks.Hosts, error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	return desks.OpenHosts(dir)
}

// session is the part of a desks session a computer uses.
type session interface {
	Call(ctx context.Context, name string, args json.RawMessage) desks.Result
	Current() string
}

// Computer is one chat's computer.
type Computer struct {
	name  string // the desk this chat starts when the model names none
	shots string // where screenshots go

	mu      sync.Mutex
	hosts   *desks.Hosts
	sess    session
	started string    // the VM desk this chat started, closed when it ends
	looked  time.Time // when the hosts file was last read again

	// The host on this machine, when this process started it (hollow.go).
	// localMu guards these and is held while the host starts, which takes
	// seconds; mu never is, since every frame the chat draws takes it.
	localMu   sync.Mutex
	child     *exec.Cmd
	childIn   io.WriteCloser
	childDone chan struct{}
}

// New makes a chat's computer. deskName is the desk the chat gets when the
// model does not name one, so every desk_new in a chat lands on the same desk.
func New(deskName string) (*Computer, error) {
	hosts, err := OpenHosts()
	if err != nil {
		return nil, err
	}
	dir, err := config.Dir()
	if err != nil {
		return nil, err
	}
	return &Computer{name: deskName, shots: filepath.Join(dir, "screens"), hosts: hosts, sess: desks.NewSession(hosts)}, nil
}

// DeskName is the desk a chat in dir gets: alpaca- and the folder's name,
// kept to the letters a desk name may hold.
func DeskName(dir string) string {
	base := strings.ToLower(filepath.Base(dir))
	var b strings.Builder
	for _, r := range base {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
	}
	name := strings.Trim(b.String(), "-")
	if len(name) > 24 {
		name = strings.Trim(name[:24], "-")
	}
	if name == "" || dir == "" || dir == "/" {
		return "alpaca"
	}
	return "alpaca-" + name
}

// Ready reports whether there is a host to start a desk on. A host added
// from another terminal since the chat began is picked up here.
func (c *Computer) Ready() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.hosts.List()) > 0 {
		return true
	}
	// Asked on every frame the chat draws: the file is read again at most
	// every couple of seconds.
	if time.Since(c.looked) < 2*time.Second {
		return false
	}
	c.looked = time.Now()
	if hosts, err := desks.OpenHosts(c.hosts.Dir()); err == nil && len(hosts.List()) > 0 {
		c.hosts, c.sess = hosts, desks.NewSession(hosts)
		return true
	}
	return false
}

// AddHost adds a hollow host from its connect code and reports its name.
func (c *Computer) AddHost(code string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	h, err := c.hosts.Add(strings.TrimSpace(code), "")
	if err != nil {
		return "", err
	}
	return h.Name, nil
}

// Hosts are the names of the hosts alpaca has.
func (c *Computer) Hosts() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var names []string
	for _, h := range c.hosts.List() {
		names = append(names, h.Name)
	}
	return names
}

// OnOwnDesktop reports that the model is on the user's own desktop.
func (c *Computer) OnOwnDesktop() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return isOwnDesktop(c.sess.Current())
}

func isOwnDesktop(handle string) bool { return strings.HasPrefix(handle, "local/") }

// Call runs one of bangboo's tools.
func (c *Computer) Call(ctx context.Context, tool string, args map[string]any) (agent.DeskAnswer, error) {
	if !c.Ready() {
		return agent.DeskAnswer{}, ErrNoHosts
	}
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	if args == nil {
		args = map[string]any{}
	}
	if tool == "desk_new" {
		if name, _ := args["name"].(string); strings.TrimSpace(name) == "" && !isLocal(args) {
			args["name"] = c.name
		}
		// The host the user picked, unless the model named one.
		if host, _ := args["host"].(string); strings.TrimSpace(host) == "" {
			if chosen := c.Chosen(); chosen != "" {
				args["host"] = chosen
			}
		}
		// This machine's host runs only while a chat needs it.
		if host, _ := args["host"].(string); host != "" {
			if err := c.ensureLocal(ctx, host); err != nil {
				return agent.DeskAnswer{}, err
			}
		}
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return agent.DeskAnswer{}, err
	}
	c.mu.Lock()
	sess := c.sess
	c.mu.Unlock()
	res := sess.Call(ctx, tool, raw)
	if err := ctx.Err(); err != nil {
		return agent.DeskAnswer{}, err
	}
	ans := agent.DeskAnswer{Failed: res.IsError}
	var text []string
	for _, part := range res.Content {
		switch {
		case part.Type == "text" && part.Text != "":
			text = append(text, part.Text)
		case part.Type == "image" && part.Data != "":
			if path, err := c.saveScreen(part); err == nil {
				ans.Screens = append(ans.Screens, path)
			}
		}
	}
	ans.Text = strings.Join(text, "\n")
	if !res.IsError {
		c.track(tool, sess.Current())
		if tool == "desk_new" && !isOwnDesktop(sess.Current()) {
			c.openBrowser(ctx, sess, &ans)
		}
	}
	return ans, nil
}

// startPage is what a new desk's browser opens on.
const startPage = "chrome://newtab"

// openBrowser puts Chromium on a new desk's screen, so the desk looks like a
// computer rather than an empty desktop, and answers with that screen. A
// desk the model reattached to keeps whatever it had open.
func (c *Computer) openBrowser(ctx context.Context, sess session, ans *agent.DeskAnswer) {
	if strings.Contains(ans.Text, "already running") {
		return
	}
	res := sess.Call(ctx, "browser_open", json.RawMessage(`{"url":"`+startPage+`"}`))
	if res.IsError {
		return
	}
	shot := sess.Call(ctx, "computer", json.RawMessage(`{"action":"screenshot"}`))
	var screens []string
	for _, part := range shot.Content {
		if part.Type == "image" && part.Data != "" {
			if path, err := c.saveScreen(part); err == nil {
				screens = append(screens, path)
			}
		}
	}
	if len(screens) > 0 {
		for _, old := range ans.Screens {
			_ = os.Remove(old)
		}
		ans.Screens = screens
	}
	ans.Text += "\nChromium is open on a new tab."
}

// track remembers the VM desk this chat started, to close it at the end.
func (c *Computer) track(tool, current string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch tool {
	case "desk_new":
		if current != "" && !isOwnDesktop(current) {
			c.started = current
		}
	case "desk_close":
		if current == "" || current != c.started {
			c.started = ""
		}
	}
}

func isLocal(args map[string]any) bool {
	host, _ := args["host"].(string)
	return strings.EqualFold(strings.TrimSpace(host), "local")
}

// Finish closes the desk this chat started: the desk lasts as long as the
// chat, since a model that says it closed its desk may not have. It reports
// the desk it closed, or "".
func (c *Computer) Finish(ctx context.Context) (string, error) {
	c.mu.Lock()
	desk := c.started
	c.mu.Unlock()
	if desk == "" {
		return "", nil
	}
	res, err := c.Call(ctx, "desk_close", map[string]any{"desk": desk})
	if err != nil {
		return "", err
	}
	if res.Failed {
		return "", errors.New(strings.TrimSpace(res.Text))
	}
	c.mu.Lock()
	c.started = ""
	c.mu.Unlock()
	return desk, nil
}

// Status asks every host how it is and what desks it runs, for
// `alpaca computer`.
func (c *Computer) Status(ctx context.Context) (hosts, desksText string, err error) {
	h, err := c.Call(ctx, "hosts", nil)
	if err != nil {
		return "", "", err
	}
	// This machine's host is down between chats, which is how it is meant
	// to be, not a fault.
	if l, ok := c.readLocal(); ok {
		lines := strings.Split(h.Text, "\n")
		for i, line := range lines {
			if strings.HasPrefix(line, l.Name+" ") && strings.Contains(line, "unreachable") {
				lines[i] = l.Name + " — this machine: its host runs while a chat is using it"
			}
		}
		h.Text = strings.Join(lines, "\n")
	}
	d, err := c.Call(ctx, "desk_list", nil)
	if err != nil {
		return h.Text, "", err
	}
	if l, ok := c.readLocal(); ok {
		var keep []string
		for _, line := range strings.Split(d.Text, "\n") {
			if !strings.HasPrefix(line, "! "+l.Name+":") {
				keep = append(keep, line)
			}
		}
		d.Text = strings.Join(keep, "\n")
	}
	return h.Text, d.Text, nil
}

// saveScreen writes a screenshot to the screens folder, keeping only the
// newest few.
func (c *Computer) saveScreen(part desks.Content) (string, error) {
	data, err := base64.StdEncoding.DecodeString(part.Data)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(c.shots, 0o700); err != nil {
		return "", err
	}
	ext := ".png"
	if strings.Contains(part.MIMEType, "jpeg") {
		ext = ".jpg"
	}
	name := c.name
	if name == "" {
		name = "desk"
	}
	stamp := time.Now().Format("20060102-150405.000")
	path := filepath.Join(c.shots, fmt.Sprintf("%s-%s%s", name, stamp, ext))
	for n := 2; ; n++ {
		if _, err := os.Stat(path); err != nil {
			break
		}
		path = filepath.Join(c.shots, fmt.Sprintf("%s-%s-%d%s", name, stamp, n, ext))
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return "", err
	}
	prune(c.shots, keepScreens)
	return path, nil
}

func prune(dir string, keep int) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) <= keep {
		return
	}
	type file struct {
		path string
		mod  time.Time
	}
	var files []file
	for _, e := range entries {
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
			files = append(files, file{filepath.Join(dir, e.Name()), info.ModTime()})
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.After(files[j].mod) })
	for _, f := range files[min(keep, len(files)):] {
		_ = os.Remove(f.path)
	}
}
