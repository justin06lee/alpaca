package computer

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/justin06lee/bangboo/desks"
)

const tailscaleStatus = `{
 "Self": {"HostName": "Justin’s Mac mini", "DNSName": "justins-mac-mini-1.tail1234.ts.net.", "OS": "macOS", "Online": true, "TailscaleIPs": ["100.71.90.33", "fd7a::1"]},
 "Peer": {
  "a": {"HostName": "tenet", "DNSName": "tenet.tail1234.ts.net.", "OS": "linux", "Online": true, "TailscaleIPs": ["fd7a::2", "100.97.46.114"]},
  "b": {"HostName": "localhost", "DNSName": "iphone-15.tail1234.ts.net.", "OS": "iOS", "Online": true, "TailscaleIPs": ["100.1.1.1"]},
  "c": {"HostName": "funnel-ingress-node", "DNSName": "", "OS": "", "Online": false, "TailscaleIPs": ["100.1.1.2"]},
  "d": {"HostName": "midna", "DNSName": "midna.tail1234.ts.net.", "OS": "linux", "Online": false, "TailscaleIPs": ["100.74.137.16"]},
  "e": {"HostName": "box", "DNSName": "box.tail1234.ts.net.", "OS": "windows", "Online": true, "TailscaleIPs": ["100.1.1.3"]}
 }}`

func named(devices []Device, name string) *Device {
	for i := range devices {
		if devices[i].Name == name {
			return &devices[i]
		}
	}
	return nil
}

func TestTheTailnetKeepsMachinesADeskCanRunOn(t *testing.T) {
	devices := parseTailnet([]byte(tailscaleStatus))
	if len(devices) != 3 {
		t.Fatalf("devices %+v", devices)
	}
	self := named(devices, "justins-mac-mini-1")
	if self == nil || !self.Self || !self.Online || self.Addr != "100.71.90.33" || self.OS != "macOS" {
		t.Errorf("self %+v", self)
	}
	if tenet := named(devices, "tenet"); tenet == nil || tenet.Addr != "100.97.46.114" || !tenet.Online {
		t.Errorf("tenet %+v: the IPv4 address should be picked", tenet)
	}
	if midna := named(devices, "midna"); midna == nil || midna.Online {
		t.Errorf("midna %+v", midna)
	}
	if parseTailnet([]byte("not json")) != nil {
		t.Error("garbage gave devices")
	}
}

func TestDevicesAreMarkedAndOrdered(t *testing.T) {
	devices := parseTailnet([]byte(tailscaleStatus))
	devices = withFound(devices, []desks.Found{
		{Name: "tenet", Version: "v0.3.0", URL: "http://100.97.46.114:7070", Via: "tailscale"},
		{Name: "mini", Version: "v0.3.0", URL: "http://127.0.0.1:7070", Via: "local"},
		{Name: "attic", Version: "v0.2.0", URL: "http://10.77.0.9:7070", Via: "makima"},
	})
	devices = withHosts(devices, []desks.Host{
		{Name: "tenet", URLs: []string{"http://10.77.0.3:7070", "http://100.97.46.114:7070"}},
		{Name: "cloud", URLs: []string{"http://203.0.113.5:7070"}},
	})
	var order []string
	for _, d := range devices {
		order = append(order, d.Name)
	}
	// Hosts alpaca has, then machines running hollow (this one first), then
	// the rest.
	if got := strings.Join(order, " "); got != "cloud tenet justins-mac-mini-1 attic midna" {
		t.Errorf("order %q", got)
	}
	if tenet := named(devices, "tenet"); tenet.Host != "tenet" || tenet.Hollow != "v0.3.0" {
		t.Errorf("tenet %+v", tenet)
	}
	if self := named(devices, "justins-mac-mini-1"); !self.Running() || self.URL != "http://127.0.0.1:7070" || self.Host != "" {
		t.Errorf("a hollow on loopback is this machine's: %+v", self)
	}
	if attic := named(devices, "attic"); attic == nil || !attic.Running() || attic.Addr != "10.77.0.9" {
		t.Errorf("a hollow on another mesh: %+v", attic)
	}
	if cloud := named(devices, "cloud"); cloud == nil || cloud.Host != "cloud" {
		t.Errorf("a host on no device found: %+v", cloud)
	}
}

func TestKnockAgainFindsAHollowTheScanMissed(t *testing.T) {
	old := knock
	defer func() { knock = old }()
	knock = func(_ context.Context, url string) (string, bool) {
		return "v0.3.0", url == "http://100.97.46.114:7070"
	}
	devices := parseTailnet([]byte(tailscaleStatus))
	knockAgain(context.Background(), devices)
	if tenet := named(devices, "tenet"); !tenet.Running() || tenet.URL != "http://100.97.46.114:7070" {
		t.Errorf("tenet %+v", tenet)
	}
	if named(devices, "justins-mac-mini-1").Running() || named(devices, "midna").Running() {
		t.Error("a machine that did not answer, or is offline, counts as running hollow")
	}
}

func TestConnectFetchesTheCodeOverSSH(t *testing.T) {
	c, _ := fake(t)
	old := run
	defer func() { run = old }()
	var dests []string
	run = func(_ context.Context, _ io.Reader, name string, args ...string) (string, string, error) {
		if name != "ssh" {
			t.Errorf("ran %s", name)
		}
		dest, script := args[len(args)-2], args[len(args)-1]
		dests = append(dests, dest)
		if !strings.Contains(script, "connect --json --url") || !strings.Contains(script, "http://100.9.9.9:7070") {
			t.Errorf("script %q", script)
		}
		if dest == "100.9.9.9" {
			return "", "Permission denied (publickey).\n", errors.New("exit status 255")
		}
		return `{"code": "not-a-real-code", "name": "attic"}`, "", nil
	}
	d := Device{Name: "attic", Addr: "100.9.9.9", Online: true, Hollow: "v0.3.0", URL: "http://100.9.9.9:7070"}
	// The code is fetched, as root once the plain user is refused, and
	// handed to the registry, which turns this made-up one down.
	if _, err := c.Connect(context.Background(), d); err == nil || strings.Contains(err.Error(), "over ssh") {
		t.Errorf("err = %v", err)
	}
	if strings.Join(dests, " ") != "100.9.9.9 root@100.9.9.9" {
		t.Errorf("tried %v", dests)
	}

	run = func(context.Context, io.Reader, string, ...string) (string, string, error) {
		return "", "hollow is not installed here\n", errors.New("exit status 3")
	}
	_, err := c.Connect(context.Background(), d)
	if err == nil || !strings.Contains(err.Error(), "hollow is not installed here") || !strings.Contains(err.Error(), "/computer add") {
		t.Errorf("err = %v", err)
	}
	if _, err := c.Connect(context.Background(), Device{Name: "midna", Online: true}); err == nil {
		t.Error("connected a machine with no hollow")
	}
	if name, err := c.Connect(context.Background(), Device{Name: "tenet", Host: "tenet"}); err != nil || name != "tenet" {
		t.Errorf("a host already added: %q %v", name, err)
	}
}

func TestChosenHostIsWhereDesksStart(t *testing.T) {
	c, s := fake(t)
	if c.Chosen() != "" {
		t.Fatal("something chosen on a fresh computer")
	}
	if err := c.Choose("nobody"); err == nil {
		t.Error("chose a host alpaca does not have")
	}
	if err := c.Choose("tenet"); err != nil || c.Chosen() != "tenet" {
		t.Fatalf("choose: %v, %q", err, c.Chosen())
	}
	c.Call(context.Background(), "desk_new", nil)
	if s.calls[0] != `desk_new {"host":"tenet","name":"alpaca-proj"}` {
		t.Errorf("calls %q", s.calls)
	}
	// The model's own choice of host stands.
	c.Call(context.Background(), "desk_new", map[string]any{"host": "local"})
	if s.calls[len(s.calls)-1] != `desk_new {"host":"local"}` {
		t.Errorf("calls %q", s.calls)
	}
	// A chosen host that was since removed is no choice.
	if err := c.hosts.Remove("tenet"); err != nil {
		t.Fatal(err)
	}
	if c.Chosen() != "" {
		t.Error("a removed host is still chosen")
	}
}
