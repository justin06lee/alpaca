package computer

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/justin06lee/alpaca/internal/agent"
)

// The test binary doubles as a fake bangboo: with FAKE_BANGBOO set it
// serves MCP on stdio, offering the tools alpaca needs (all of them, or all
// but one with FAKE_BANGBOO=old) and writing each call it gets to the log
// file named by FAKE_BANGBOO_LOG.
func TestMain(m *testing.M) {
	if mode := os.Getenv("FAKE_BANGBOO"); mode != "" {
		fakeBangboo(mode)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func fakeBangboo(mode string) {
	logf, _ := os.OpenFile(os.Getenv("FAKE_BANGBOO_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	var tools []any
	for _, b := range agent.DeskBangbooTools() {
		if mode == "old" && b == "browser_read" {
			continue
		}
		tools = append(tools, map[string]any{"name": b, "inputSchema": map[string]any{"type": "object"}})
	}
	out := json.NewEncoder(os.Stdout)
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var req struct {
			ID     *int64 `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil || req.ID == nil {
			continue
		}
		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": "2025-06-18"}
		case "tools/list":
			result = map[string]any{"tools": tools}
		case "tools/call":
			args, _ := json.Marshal(req.Params.Arguments)
			fmt.Fprintf(logf, "%s %s\n", req.Params.Name, args)
			content := []any{map[string]any{"type": "text", "text": "did " + req.Params.Name}}
			if req.Params.Name == "desk_new" {
				content = append(content, map[string]any{"type": "image", "data": "iVBORw0KGgo=", "mimeType": "image/png"})
			}
			result = map[string]any{"content": content}
			if req.Params.Name == "exit" {
				os.Exit(1)
			}
		}
		_ = out.Encode(map[string]any{"jsonrpc": "2.0", "id": *req.ID, "result": result})
	}
}

func fake(t *testing.T, mode string) (*Computer, string) {
	t.Helper()
	t.Setenv("ALPACA_HOME", t.TempDir())
	log := filepath.Join(t.TempDir(), "calls.log")
	t.Setenv("FAKE_BANGBOO", mode)
	t.Setenv("FAKE_BANGBOO_LOG", log)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := New(Setup{Command: exe}, "alpaca-proj")
	t.Cleanup(c.Close)
	return c, log
}

func calls(t *testing.T, log string) []string {
	t.Helper()
	data, _ := os.ReadFile(log)
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func TestCallNamesTheChatsDeskAndSavesScreens(t *testing.T) {
	c, log := fake(t, "all")
	ans, err := c.Call(context.Background(), "desk_new", nil)
	if err != nil {
		t.Fatal(err)
	}
	if ans.Text != "did desk_new" || len(ans.Screens) != 1 {
		t.Fatalf("answer %+v", ans)
	}
	if data, err := os.ReadFile(ans.Screens[0]); err != nil || len(data) == 0 {
		t.Errorf("screenshot not saved: %v", err)
	}
	if got := calls(t, log); got[0] != `desk_new {"name":"alpaca-proj"}` {
		t.Errorf("calls %q", got)
	}
	if c.OnOwnDesktop() {
		t.Error("a VM desk counted as the user's desktop")
	}
	if _, err := c.Call(context.Background(), "desk_new", map[string]any{"host": "local"}); err != nil {
		t.Fatal(err)
	}
	if !c.OnOwnDesktop() {
		t.Error("host=local not tracked")
	}
	if got := calls(t, log); got[1] != `desk_new {"host":"local"}` {
		t.Errorf("the user's desktop got a name: %q", got[1])
	}
}

func TestRestartPutsTheModelBackOnItsDesk(t *testing.T) {
	c, log := fake(t, "all")
	ctx := context.Background()
	if _, err := c.Call(ctx, "desk_new", map[string]any{"name": "research"}); err != nil {
		t.Fatal(err)
	}
	_, _ = c.Call(ctx, "exit", nil) // bangboo dies mid-chat
	if _, err := c.Call(ctx, "browser_read", nil); err != nil {
		t.Fatal(err)
	}
	got := calls(t, log)
	if len(got) < 4 || got[2] != `desk_use {"desk":"research"}` || got[3] != "browser_read {}" {
		t.Errorf("calls %q", got)
	}
}

func TestAnOldBangbooIsNamed(t *testing.T) {
	c, _ := fake(t, "old")
	_, err := c.Call(context.Background(), "desk_new", nil)
	if err == nil || !strings.Contains(err.Error(), "too old") || !strings.Contains(err.Error(), "browser_read") {
		t.Errorf("err = %v", err)
	}
}

func TestFindSaveForget(t *testing.T) {
	t.Setenv("ALPACA_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	if _, _, err := Find(); err != ErrNotSetUp {
		t.Fatalf("nothing installed: %v", err)
	}
	bin := filepath.Join(t.TempDir(), "bangboo")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Save(Setup{Command: bin}); err != nil {
		t.Fatal(err)
	}
	s, where, err := Find()
	if err != nil || where != "saved" || s.Command != bin || len(s.Args) != 1 || s.Args[0] != "mcp" {
		t.Fatalf("saved: %+v %q %v", s, where, err)
	}
	os.Remove(bin)
	if _, _, err := Find(); err == nil || !strings.Contains(err.Error(), "is gone") {
		t.Errorf("a saved bangboo that went away: %v", err)
	}
	if err := Forget(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Find(); err != ErrNotSetUp {
		t.Errorf("after forget: %v", err)
	}
	if err := Forget(); err != nil {
		t.Errorf("forget twice: %v", err)
	}
}

func TestDeskName(t *testing.T) {
	cases := map[string]string{
		"/Users/me/code/alpaca":                "alpaca-alpaca",
		"/tmp/My Project!":                     "alpaca-my-project",
		"/":                                    "alpaca",
		"":                                     "alpaca",
		"/x/éé":                                "alpaca",
		"/x/a-very-long-folder-name-that-goes": "alpaca-a-very-long-folder-name",
	}
	for dir, want := range cases {
		if got := DeskName(dir); got != want {
			t.Errorf("DeskName(%q) = %q, want %q", dir, got, want)
		}
	}
}

func TestPruneKeepsTheNewest(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 5; i++ {
		p := filepath.Join(dir, fmt.Sprintf("%d.png", i))
		os.WriteFile(p, []byte("x"), 0o600)
		mt := time.Unix(int64(1_700_000_000+i), 0)
		_ = os.Chtimes(p, mt, mt)
	}
	prune(dir, 2)
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 || entries[0].Name() != "3.png" || entries[1].Name() != "4.png" {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("left %v", names)
	}
}

func TestFinishClosesTheChatsDesk(t *testing.T) {
	c, log := fake(t, "all")
	ctx := context.Background()
	if closed, err := c.Finish(ctx); closed != "" || err != nil {
		t.Fatalf("nothing started: %q %v", closed, err)
	}
	if _, err := c.Call(ctx, "desk_new", nil); err != nil {
		t.Fatal(err)
	}
	closed, err := c.Finish(ctx)
	if err != nil || closed != "alpaca-proj" {
		t.Fatalf("finish: %q %v", closed, err)
	}
	if got := calls(t, log); got[len(got)-1] != `desk_close {"desk":"alpaca-proj"}` {
		t.Errorf("calls %q", got)
	}
	if closed, _ := c.Finish(ctx); closed != "" {
		t.Error("closed twice")
	}
	// The user's own desktop is never closed for them.
	if _, err := c.Call(ctx, "desk_new", map[string]any{"host": "local"}); err != nil {
		t.Fatal(err)
	}
	if closed, _ := c.Finish(ctx); closed != "" {
		t.Error("finish closed the user's desktop")
	}
}
