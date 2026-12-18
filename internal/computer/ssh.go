package computer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

// A host is added from its connect code, which holds its token, and the
// token lives on the host. For a machine on the tailnet alpaca fetches the
// code itself over ssh, the way the user would by hand: ssh in, run hollow
// connect, paste what it prints.

// connectScript finds the hollow on a machine and prints its connect code as
// JSON. A hollow started by hand lives where its user put it, so the running
// one is asked first: its own path and state folder are on its command line.
// %s is the address the code should lead with.
const connectScript = `
line=$(ps -eo args 2>/dev/null | grep '[h]ollow serve' | head -1)
bin=$(printf '%%s\n' "$line" | awk '{print $1}')
state=$(printf '%%s\n' "$line" | sed -n 's/.*--state[ =]\([^ ]*\).*/\1/p')
if [ ! -x "$bin" ]; then
  for bin in "$(command -v hollow 2>/dev/null)" /usr/local/bin/hollow "$HOME/.local/bin/hollow"; do
    [ -x "$bin" ] && break
  done
fi
[ -x "$bin" ] || { echo "hollow is not installed here" >&2; exit 3; }
[ -n "$state" ] || { [ -d /var/lib/hollow ] && state=/var/lib/hollow; }
set -- connect --json --url %s
[ -n "$state" ] && set -- "$@" --state "$state"
HOLLOW_PORT=%d "$bin" "$@" 2>/dev/null || HOLLOW_PORT=%d sudo -n "$bin" "$@"
`

func sshArgs(dest, script string) []string {
	return []string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-o", "StrictHostKeyChecking=accept-new",
		dest, "sh -c " + shQuote(script)}
}

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// run is how a command is run, swapped out by tests.
var run = func(ctx context.Context, stdin io.Reader, name string, args ...string) (stdout, stderr string, err error) {
	var out, errb bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, &out, &errb
	err = cmd.Run()
	return out.String(), errb.String(), err
}

// Connect adds a device that runs hollow as a host, fetching its connect
// code over ssh, and reports the name it has now.
func (c *Computer) Connect(ctx context.Context, d Device) (string, error) {
	if d.Host != "" {
		return d.Host, nil
	}
	if !d.Running() {
		return "", fmt.Errorf("%s has no hollow running", d.Name)
	}
	code, err := fetchCode(ctx, d)
	if err != nil {
		return "", err
	}
	return c.AddHost(code)
}

// fetchCode asks the hollow on a device for its connect code.
func fetchCode(ctx context.Context, d Device) (string, error) {
	port := HollowPort
	addr := d.Addr
	if u := hostOfURL(d.URL); u != "" {
		addr = u
	}
	script := fmt.Sprintf(connectScript, shQuote(d.URL), port, port)
	parse := func(out string) (string, error) {
		var info struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal([]byte(out), &info); err != nil || info.Code == "" {
			return "", errors.New("it did not print a connect code")
		}
		return info.Code, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	if d.Self {
		out, errText, err := run(ctx, nil, "sh", "-c", script)
		if err != nil {
			return "", fmt.Errorf("reading this machine's connect code: %s", lastLine(errText, err))
		}
		return parse(out)
	}
	if _, err := exec.LookPath("ssh"); err != nil {
		return "", errors.New("there is no ssh on this machine to fetch the code with: run hollow connect on " + d.Name + " and paste it after /computer add")
	}
	// As the user ssh picks, who is most likely the one running hollow,
	// then as root.
	var why []string
	for _, dest := range []string{addr, "root@" + addr} {
		out, errText, err := run(ctx, nil, "ssh", sshArgs(dest, script)...)
		if err == nil {
			if code, err := parse(out); err == nil {
				return code, nil
			}
		}
		why = append(why, lastLine(errText, err))
	}
	return "", fmt.Errorf("could not fetch %s's connect code over ssh (%s): run hollow connect there and paste it after /computer add",
		d.Name, strings.Join(dedupe(why), "; "))
}

func lastLine(text string, err error) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if last := strings.TrimSpace(lines[len(lines)-1]); last != "" {
		return last
	}
	if err != nil {
		return err.Error()
	}
	return "no answer"
}

func dedupe(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// --- setting a machine up ---------------------------------------------------

// probeScript says what a machine is: its system, its processor, who ssh
// came in as, and whether it has KVM, systemd and a sudo that asks nothing.
const probeScript = `uname -s; uname -m; id -u; [ -e /dev/kvm ] && echo kvm || echo nokvm; command -v systemctl >/dev/null 2>&1 && echo systemd || echo nosystemd; sudo -n true >/dev/null 2>&1 && echo sudo || echo nosudo`

// installScript installs the hollow that was sent as a service and prints
// its connect code as JSON; hollow installs QEMU itself where it is missing.
const installScript = `if [ "$(id -u)" = 0 ]; then /tmp/hollow.alpaca service install --quiet --json; else sudo -n /tmp/hollow.alpaca service install --quiet --json; fi; rc=$?; rm -f /tmp/hollow.alpaca; exit $rc`

// SetUpNote says what setting a machine up will do, before it is done.
func SetUpNote(d Device) (note string, ok bool) {
	switch {
	case d.Self:
		if err := CanHostHere(); err != nil {
			return err.Error(), false
		}
		return "setting this machine up downloads hollow and builds a desk image: about 2.4 GB, and a few minutes to twenty", true
	case !d.Online:
		return d.Name + " is offline", false
	case d.OS != "linux":
		return "alpaca can set hollow up on this machine and on Linux machines; on " + d.Name + ", start hollow yourself (hollow serve) and pick it again", false
	}
	return "setting " + d.Name + " up installs hollow there as a service, as root over ssh, and builds a desk image", true
}

// SetUp makes a machine with no hollow a host — this one, or a Linux
// machine ssh reaches — and reports the name it has.
func (c *Computer) SetUp(ctx context.Context, d Device, progress func(Step)) (string, error) {
	if progress == nil {
		progress = func(Step) {}
	}
	if note, ok := SetUpNote(d); !ok {
		return "", errors.New(note)
	}
	if d.Self {
		return c.SetUpHere(ctx, progress)
	}
	return c.setUpRemote(ctx, d, progress)
}

func (c *Computer) setUpRemote(ctx context.Context, d Device, progress func(Step)) (string, error) {
	if _, err := exec.LookPath("ssh"); err != nil {
		return "", errors.New("there is no ssh on this machine to set " + d.Name + " up with")
	}
	progress(Step{Text: "looking at " + d.Name + " over ssh", Frac: -1})
	// Root first: installing a service needs it, and a user's sudo may
	// want a password nobody is there to type.
	var dest string
	var facts []string
	var why []string
	for _, try := range []string{"root@" + d.Addr, d.Addr} {
		pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		out, errText, err := run(pctx, nil, "ssh", sshArgs(try, probeScript)...)
		cancel()
		if f := strings.Fields(out); err == nil && len(f) == 6 {
			if f[2] == "0" || f[5] == "sudo" {
				dest, facts = try, f
				break
			}
			why = append(why, "sudo there wants a password")
			continue
		}
		why = append(why, lastLine(errText, err))
	}
	if dest == "" {
		return "", fmt.Errorf("could not get into %s as root over ssh (%s): alpaca needs ssh with a key, as root or as a user whose sudo asks no password",
			d.Name, strings.Join(dedupe(why), "; "))
	}
	switch {
	case facts[0] != "Linux" || facts[1] != "x86_64":
		return "", fmt.Errorf("%s is %s %s: a hollow host on Linux needs x86_64", d.Name, facts[0], facts[1])
	case facts[3] != "kvm":
		return "", fmt.Errorf("%s has no /dev/kvm: turn on virtualization (VT-x or AMD-V) in its firmware", d.Name)
	case facts[4] != "systemd":
		return "", fmt.Errorf("%s has no systemd, which hollow's service needs", d.Name)
	}
	bin, err := hollowBinary(ctx, "linux/amd64", progress)
	if err != nil {
		return "", err
	}
	f, err := os.Open(bin)
	if err != nil {
		return "", err
	}
	defer f.Close()
	progress(Step{Text: "sending hollow to " + d.Name, Frac: -1})
	if _, errText, err := run(ctx, f, "ssh", sshArgs(dest, "cat > /tmp/hollow.alpaca && chmod 0755 /tmp/hollow.alpaca")...); err != nil {
		return "", fmt.Errorf("sending hollow to %s: %s", d.Name, lastLine(errText, err))
	}
	progress(Step{Text: "installing hollow on " + d.Name + " as a service", Frac: -1})
	ictx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	out, errText, err := run(ictx, nil, "ssh", sshArgs(dest, installScript)...)
	var info struct {
		Code string `json:"code"`
	}
	if err != nil || json.Unmarshal([]byte(out), &info) != nil || info.Code == "" {
		return "", fmt.Errorf("installing hollow on %s: %s", d.Name, lastLine(errText, err))
	}
	name, err := c.AddHost(info.Code)
	if err != nil {
		return "", err
	}
	if err := c.buildImage(ctx, name, progress); err != nil {
		return "", err
	}
	return name, nil
}
