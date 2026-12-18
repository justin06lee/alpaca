// Package computer is the model's own computer: bangboo, started as an MCP
// server, driving desks on the user's hollow hosts. alpaca finds bangboo,
// starts it the first time the model reaches for a desk, keeps it for the
// chat, and saves the screenshots it sends back.
//
// The three programs are the user's: hollow runs the VMs, bangboo is what an
// agent talks to, and phaethon installs both and tells harnesses — alpaca
// among them, through `alpaca computer set` — where bangboo is.
package computer

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/justin06lee/alpaca/internal/agent"
	"github.com/justin06lee/alpaca/internal/atomicfile"
	"github.com/justin06lee/alpaca/internal/config"
	"github.com/justin06lee/alpaca/internal/mcp"
)

// fileName is where `alpaca computer set` keeps bangboo's place.
const fileName = "computer.json"

// keepScreens is how many screenshots stay on disk.
const keepScreens = 60

// callLimit bounds one call: a desk boots in about twenty seconds and a
// command may run for ten minutes.
const callLimit = 11 * time.Minute

// Setup is how to start bangboo: the same shape harnesses keep MCP servers in.
type Setup struct {
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
}

// ErrNotSetUp means no bangboo was found.
var ErrNotSetUp = errors.New("no computer: bangboo is not installed")

// Find works out where bangboo is: the place `alpaca computer set` saved,
// then BANGBOO on the PATH, then where phaethon and bangboo's own make
// install it. where says which.
func Find() (s Setup, where string, err error) {
	if saved, err := Saved(); err == nil {
		if _, statErr := os.Stat(saved.Command); statErr != nil {
			return saved, "saved", fmt.Errorf("the saved bangboo, %s, is gone: reinstall it, or alpaca computer forget", saved.Command)
		}
		return saved, "saved", nil
	}
	if path, err := exec.LookPath("bangboo"); err == nil {
		return Setup{Command: path, Args: []string{"mcp"}}, "PATH", nil
	}
	var places []string
	if home, err := os.UserHomeDir(); err == nil {
		places = append(places, filepath.Join(home, ".local", "bin", "bangboo"))
	}
	places = append(places, "/usr/local/bin/bangboo", "/opt/homebrew/bin/bangboo")
	for _, p := range places {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return Setup{Command: p, Args: []string{"mcp"}}, p, nil
		}
	}
	return Setup{}, "", ErrNotSetUp
}

// Saved is the setup `alpaca computer set` stored.
func Saved() (Setup, error) {
	dir, err := config.Dir()
	if err != nil {
		return Setup{}, err
	}
	data, err := os.ReadFile(filepath.Join(dir, fileName))
	if err != nil {
		return Setup{}, err
	}
	var s Setup
	if err := json.Unmarshal(data, &s); err != nil {
		return Setup{}, fmt.Errorf("%s: %v", fileName, err)
	}
	if s.Command == "" {
		return Setup{}, fmt.Errorf("%s names no command", fileName)
	}
	if len(s.Args) == 0 {
		s.Args = []string{"mcp"}
	}
	return s, nil
}

// Save stores where bangboo is.
func Save(s Setup) error {
	dir, err := config.Dir()
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(dir, fileName), append(data, '\n'), 0o600)
}

// Forget removes the stored place; Find goes back to looking for bangboo.
func Forget() error {
	dir, err := config.Dir()
	if err != nil {
		return err
	}
	err = os.Remove(filepath.Join(dir, fileName))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// Computer is one chat's computer. It is safe for one caller at a time,
// which is how the chat runs its tools.
type Computer struct {
	setup Setup
	name  string // the desk this chat starts when the model names none
	shots string // where screenshots go

	mu      sync.Mutex
	client  *mcp.Client
	current string // the desk the model is on, to find it again after a restart
	local   bool
}

// New makes a computer that starts bangboo when it is first used. deskName
// is the desk the chat gets when the model does not name one, so every
// desk_new in a chat lands on the same desk.
func New(s Setup, deskName string) *Computer {
	dir, _ := config.Dir()
	return &Computer{setup: s, name: deskName, shots: filepath.Join(dir, "screens")}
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

// Where is the bangboo this computer runs.
func (c *Computer) Where() string { return c.setup.Command }

// OnOwnDesktop reports that the model is on the user's own desktop.
func (c *Computer) OnOwnDesktop() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.local
}

// Call runs one of bangboo's tools.
func (c *Computer) Call(ctx context.Context, tool string, args map[string]any) (agent.DeskAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	cl, err := c.connect(ctx)
	if err != nil {
		return agent.DeskAnswer{}, err
	}
	if args == nil {
		args = map[string]any{}
	}
	if tool == "desk_new" {
		if name, _ := args["name"].(string); strings.TrimSpace(name) == "" && !isLocal(args) {
			args["name"] = c.name
		}
	}
	res, err := cl.Call(ctx, tool, args)
	if err != nil {
		return agent.DeskAnswer{}, err
	}
	ans := agent.DeskAnswer{Text: res.Text(), Failed: res.IsError}
	for _, part := range res.Content {
		if part.Type != "image" || part.Data == "" {
			continue
		}
		if path, err := c.saveScreen(part); err == nil {
			ans.Screens = append(ans.Screens, path)
		}
	}
	if !res.IsError {
		c.track(tool, args)
	}
	return ans, nil
}

// track follows which desk the model is on.
func (c *Computer) track(tool string, args map[string]any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch tool {
	case "desk_new":
		c.local = isLocal(args)
		if c.local {
			c.current = "local/desktop"
		} else if name, _ := args["name"].(string); name != "" {
			c.current = name
		}
	case "desk_close":
		closed, _ := args["desk"].(string)
		if closed == "" || closed == c.current {
			c.current, c.local = "", false
		}
	}
}

func isLocal(args map[string]any) bool {
	host, _ := args["host"].(string)
	return strings.EqualFold(strings.TrimSpace(host), "local")
}

// connect starts bangboo, or starts it again if it stopped, and puts the
// model back on its desk.
func (c *Computer) connect(ctx context.Context) (*mcp.Client, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.client != nil && c.client.Alive() {
		return c.client, nil
	}
	if c.client != nil {
		c.client.Close()
		c.client = nil
	}
	if c.setup.Command == "" {
		return nil, ErrNotSetUp
	}
	cl, err := mcp.Start(ctx, c.setup.Command, c.setup.Args, nil)
	if err != nil {
		return nil, err
	}
	tools, err := cl.Tools(ctx)
	if err != nil {
		cl.Close()
		return nil, err
	}
	have := map[string]bool{}
	for _, t := range tools {
		have[t.Name] = true
	}
	var missing []string
	for _, b := range agent.DeskBangbooTools() {
		if !have[b] {
			missing = append(missing, b)
		}
	}
	if len(missing) > 0 {
		cl.Close()
		sort.Strings(missing)
		return nil, fmt.Errorf("%s is too old: it has no %s tool; update it (phaethon sync)", c.setup.Command, strings.Join(missing, ", "))
	}
	c.client = cl
	if c.current != "" {
		_, _ = cl.Call(ctx, "desk_use", map[string]any{"desk": c.current})
	}
	return cl, nil
}

// Finish closes the desk the model is on, if it is a VM: the desk lasts as
// long as the chat, since a model that says it closed its desk may not have.
// It reports the desk it closed, or "".
func (c *Computer) Finish(ctx context.Context) (string, error) {
	c.mu.Lock()
	desk, local, running := c.current, c.local, c.client != nil
	c.mu.Unlock()
	if desk == "" || local || !running {
		return "", nil
	}
	res, err := c.Call(ctx, "desk_close", map[string]any{"desk": desk})
	if err != nil {
		return "", err
	}
	if res.Failed {
		return "", errors.New(strings.TrimSpace(res.Text))
	}
	return desk, nil
}

// Close stops bangboo. Desks keep running on their hosts: Finish closes the
// chat's own first.
func (c *Computer) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.client != nil {
		c.client.Close()
		c.client = nil
	}
}

// Status asks bangboo about the hosts and desks it knows, for
// `alpaca computer`.
func (c *Computer) Status(ctx context.Context) (hosts, desks string, err error) {
	cl, err := c.connect(ctx)
	if err != nil {
		return "", "", err
	}
	h, err := cl.Call(ctx, "hosts", nil)
	if err != nil {
		return "", "", err
	}
	d, err := cl.Call(ctx, "desk_list", nil)
	if err != nil {
		return h.Text(), "", err
	}
	return h.Text(), d.Text(), nil
}

// saveScreen writes a screenshot to the screens folder, keeping only the
// newest few.
func (c *Computer) saveScreen(part mcp.Content) (string, error) {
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
	path := filepath.Join(c.shots, fmt.Sprintf("%s-%s%s", name, time.Now().Format("20060102-150405.000"), ext))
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
