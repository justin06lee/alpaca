package computer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
var run = func(ctx context.Context, name string, args ...string) (stdout, stderr string, err error) {
	var out, errb bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = &out, &errb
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
		out, errText, err := run(ctx, "sh", "-c", script)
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
		out, errText, err := run(ctx, "ssh", sshArgs(dest, script)...)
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
