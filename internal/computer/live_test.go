package computer

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/justin06lee/alpaca/internal/agent"
	"github.com/justin06lee/alpaca/internal/client"
)

// TestLiveDesk drives a real desk end to end through the desk tools. It
// needs a bangboo that knows a hollow host, named by ALPACA_LIVE_BANGBOO
// (BANGBOO_HOME passes through to it), and starts and closes one desk.
func TestLiveDesk(t *testing.T) {
	bin := os.Getenv("ALPACA_LIVE_BANGBOO")
	if bin == "" {
		t.Skip("set ALPACA_LIVE_BANGBOO to a bangboo with a host to run this")
	}
	t.Setenv("ALPACA_HOME", t.TempDir())
	c := New(Setup{Command: bin, Args: []string{"mcp"}}, "alpaca-live-test")
	defer c.Close()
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
		_, _ = c.Call(closeCtx, "desk_close", map[string]any{"desk": "alpaca-live-test"})
	}()
	step(agent.ToolDeskNew, `{}`)
	r := step(agent.ToolDeskOpen, `{"url":"example.com"}`)
	if !strings.Contains(r.Output, "Example Domain") {
		t.Errorf("page text: %s", r.Output)
	}
	step(agent.ToolDeskPage, `{}`)
	r = step(agent.ToolDeskShell, `{"command":"echo hi from $(whoami)"}`)
	if !strings.Contains(r.Output, "hi from bot") {
		t.Errorf("shell: %s", r.Output)
	}
	step(agent.ToolDeskWriteFile, `{"path":"note.txt","content":"one\ntwo\n"}`)
	step(agent.ToolDeskReadFile, `{"path":"note.txt"}`)
	r = step(agent.ToolDeskScreen, `{"action":"screenshot"}`)
	if !strings.Contains(r.Output, "screenshot saved to") {
		t.Errorf("no screenshot: %s", r.Output)
	}
	step(agent.ToolDeskView, `{}`)
	step(agent.ToolDeskClose, `{}`)
}
