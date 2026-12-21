package computer

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/justin06lee/alpaca/internal/agent"
	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/bangboo/desks"
)

// TestLiveDesk drives a real desk end to end through the desk tools, and
// starts and closes one desk. It needs one of:
//   - ALPACA_LIVE_HOSTS: a folder holding a hosts.json with a hollow host
//     that answers;
//   - ALPACA_LIVE_HOME: an alpaca home that already has a host chosen, this
//     machine's included, which is then started the way a chat starts it.
func TestLiveDesk(t *testing.T) {
	dir, home := os.Getenv("ALPACA_LIVE_HOSTS"), os.Getenv("ALPACA_LIVE_HOME")
	if dir == "" && home == "" {
		t.Skip("set ALPACA_LIVE_HOSTS or ALPACA_LIVE_HOME to run this")
	}
	if home == "" {
		home = t.TempDir()
	}
	t.Setenv("ALPACA_HOME", home)
	c, err := New("alpaca-live-test")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if dir != "" {
		hosts, err := desks.OpenHosts(dir)
		if err != nil {
			t.Fatal(err)
		}
		c.hosts, c.sess = hosts, desks.NewSession(hosts)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	step := func(name, args string) agent.Result {
		t.Helper()
		call := client.ToolCall{ID: "c", Type: "function"}
		call.Function.Name = name
		call.Function.Arguments = args
		p := agent.PlanDesk(call, c)
		if p.Err != nil {
			t.Fatalf("%s: plan: %v", name, p.Err)
		}
		r := agent.RunDesk(ctx, p, c)
		t.Logf("%s → %s | %s\n%s", p.Title, r.Summary, r.Detail, r.Output)
		if r.Failed {
			t.Fatalf("%s failed: %s", name, r.Output)
		}
		return r
	}
	defer func() {
		closeCtx, done := context.WithTimeout(context.Background(), time.Minute)
		defer done()
		_, _ = c.Finish(closeCtx)
	}()
	step(agent.ToolDeskNew, `{}`)
	r := step(agent.ToolDeskOpen, `{"url":"example.com"}`)
	if !strings.Contains(r.Output, "Example Domain") {
		t.Errorf("page text: %s", r.Output)
	}
	step(agent.ToolDeskPage, `{}`)
	r = step(agent.ToolDeskShell, `{"command":"echo hi from $(whoami)"}`)
	t.Log(step(agent.ToolDeskShell, `{"command":"uname -srm"}`).Output)
	if !strings.Contains(r.Output, "hi from bot") {
		t.Errorf("shell: %s", r.Output)
	}
	step(agent.ToolDeskWriteFile, `{"path":"note.txt","content":"one\ntwo\n"}`)
	step(agent.ToolDeskReadFile, `{"path":"note.txt"}`)
	r = step(agent.ToolDeskScreen, `{"action":"screenshot"}`)
	if !strings.Contains(r.Output, "A screenshot of the desk was saved") {
		t.Errorf("no screenshot: %s", r.Output)
	}
	step(agent.ToolDeskView, `{}`)
	step(agent.ToolDeskClose, `{}`)
}
