package computer

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/justin06lee/bangboo/desks"
	"github.com/justin06lee/hollow/client"
)

// Device is a machine a desk could run on: one on the user's tailnet, this
// machine, or a host alpaca already has.
type Device struct {
	// Name is the short name the tailnet knows it by ("tenet"), or the
	// host's name for one that is not on the tailnet.
	Name string
	// OS is linux or macOS; other kinds of device cannot run desks and are
	// left out.
	OS string
	// Addr is its tailnet address, for ssh and for reaching hollow.
	Addr string
	// Self marks the machine alpaca is running on.
	Self bool
	// Online is false for a tailnet device that is switched off or away.
	Online bool
	// Hollow is the version of the hollow answering there, or "".
	Hollow string
	// URL is where that hollow answered.
	URL string
	// Host is the name alpaca has it under, or "" when it is not added.
	Host string
}

// Running reports a device with a hollow answering.
func (d Device) Running() bool { return d.Hollow != "" }

// Devices lists where desks could run: every host alpaca has, and every
// Linux machine and Mac on the tailnet, with which of them run hollow. It
// asks the network, so it takes a few seconds.
func (c *Computer) Devices(ctx context.Context) []Device {
	c.mu.Lock()
	hosts := c.hosts
	c.mu.Unlock()
	devices := withFound(tailnet(ctx), hosts.Scan(ctx, HollowPort))
	knockAgain(ctx, devices)
	return withHosts(devices, hosts.List())
}

// deviceAt finds the device a URL leads to.
func deviceAt(devices []Device, raw string) *Device {
	host := hostOfURL(raw)
	for i := range devices {
		d := &devices[i]
		if host == d.Addr || (d.Self && isLoopback(host)) || strings.EqualFold(host, d.Name) ||
			strings.HasPrefix(strings.ToLower(host), strings.ToLower(d.Name)+".") {
			return d
		}
	}
	return nil
}

// withFound marks the devices a scan found a hollow on, adding the ones
// that answered from another mesh than the tailnet.
func withFound(devices []Device, found []desks.Found) []Device {
	for _, f := range found {
		d := deviceAt(devices, f.URL)
		if d == nil {
			devices = append(devices, Device{Name: f.Name, OS: "linux", Addr: hostOfURL(f.URL), Online: true})
			d = &devices[len(devices)-1]
		}
		if d.Hollow == "" {
			d.Hollow, d.URL = f.Version, f.URL
		}
	}
	return devices
}

// withHosts marks the devices alpaca has as hosts, adds the hosts that are
// on no device found, and puts the list in order: hosts alpaca has, then
// machines with a hollow running, then the rest, this machine leading its
// group.
func withHosts(devices []Device, hosts []desks.Host) []Device {
	for _, h := range hosts {
		var d *Device
		for _, u := range h.URLs {
			if d = deviceAt(devices, u); d != nil {
				break
			}
		}
		if d == nil {
			for i := range devices {
				if strings.EqualFold(devices[i].Name, h.Name) {
					d = &devices[i]
				}
			}
		}
		if d == nil {
			devices = append(devices, Device{Name: h.Name})
			d = &devices[len(devices)-1]
		}
		d.Host = h.Name
	}
	rank := func(d Device) int {
		switch {
		case d.Host != "":
			return 0
		case d.Running():
			return 1
		case d.Online:
			return 2
		}
		return 3
	}
	sort.SliceStable(devices, func(i, j int) bool {
		a, b := devices[i], devices[j]
		if rank(a) != rank(b) {
			return rank(a) < rank(b)
		}
		if a.Self != b.Self {
			return a.Self
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	return devices
}

// knock asks whether a hollow answers at a URL, and which version.
var knock = func(ctx context.Context, url string) (version string, ok bool) {
	h, err := client.Hello(ctx, url)
	return h.Hollow, err == nil
}

// knockAgain asks the tailnet machines the scan heard nothing from once
// more, with more patience: a path that is waking up, from a relay to a
// direct one, can outlast the scan's own knock.
func knockAgain(ctx context.Context, devices []Device) {
	var wg sync.WaitGroup
	for i := range devices {
		d := &devices[i]
		if d.Running() || !d.Online || d.Addr == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			url := "http://" + net.JoinHostPort(d.Addr, strconv.Itoa(HollowPort))
			if version, ok := knock(ctx, url); ok {
				d.Hollow, d.URL = version, url
			}
		}()
	}
	wg.Wait()
}

// tailnet is this machine and its peers as Tailscale lists them, kept to the
// kinds of machine a desk can run on. No Tailscale is no devices.
func tailnet(ctx context.Context) []Device {
	bin := tailscaleBinary()
	if bin == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, bin, "status", "--json")
	cmd.Stdout = &out
	if cmd.Run() != nil {
		return nil
	}
	return parseTailnet(out.Bytes())
}

type tailscalePeer struct {
	HostName     string
	DNSName      string
	OS           string
	Online       bool
	TailscaleIPs []string
}

func parseTailnet(data []byte) []Device {
	var status struct {
		Self *tailscalePeer
		Peer map[string]tailscalePeer
	}
	if json.Unmarshal(data, &status) != nil {
		return nil
	}
	var out []Device
	add := func(p tailscalePeer, self bool) {
		if p.OS != "linux" && p.OS != "macOS" {
			return // phones, Windows, Tailscale's own relay nodes
		}
		name, _, _ := strings.Cut(p.DNSName, ".")
		if name == "" {
			name = p.HostName
		}
		d := Device{Name: name, OS: p.OS, Self: self, Online: p.Online || self}
		for _, ip := range p.TailscaleIPs {
			if parsed := net.ParseIP(ip); parsed != nil && parsed.To4() != nil {
				d.Addr = ip
				break
			}
		}
		if d.Addr == "" && len(p.TailscaleIPs) > 0 {
			d.Addr = p.TailscaleIPs[0]
		}
		out = append(out, d)
	}
	if status.Self != nil {
		add(*status.Self, true)
	}
	for _, p := range status.Peer {
		add(p, false)
	}
	return out
}

func tailscaleBinary() string {
	if p, err := exec.LookPath("tailscale"); err == nil {
		return p
	}
	if runtime.GOOS == "darwin" {
		p := "/Applications/Tailscale.app/Contents/MacOS/Tailscale"
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

func hostOfURL(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return raw
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// chosenFile holds the host desks start on.
const chosenFile = "chosen"

// Chosen is the host the model's desks start on, or "" to leave it to
// whichever host has the most memory free.
func (c *Computer) Chosen() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	data, err := os.ReadFile(filepath.Join(c.hosts.Dir(), chosenFile))
	if err != nil {
		return ""
	}
	name := strings.TrimSpace(string(data))
	if _, ok := c.hosts.Get(name); !ok {
		return ""
	}
	return name
}

// Choose sets the host desks start on.
func (c *Computer) Choose(name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.hosts.Get(name); !ok {
		return ErrNoSuchHost(name)
	}
	if err := os.MkdirAll(c.hosts.Dir(), 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(c.hosts.Dir(), chosenFile), []byte(name+"\n"), 0o600)
}

// ErrNoSuchHost is a host alpaca does not have.
type ErrNoSuchHost string

func (e ErrNoSuchHost) Error() string {
	return "alpaca has no host called " + string(e) + "; alpaca computer lists the ones there are"
}
