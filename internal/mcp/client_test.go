package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// The test binary doubles as a tiny MCP server: run with MCP_FAKE_SERVER
// set, it answers on stdin and stdout and does nothing else.
func TestMain(m *testing.M) {
	if mode := os.Getenv("MCP_FAKE_SERVER"); mode != "" {
		fakeServer(mode)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func fakeServer(mode string) {
	if mode == "crash" {
		fmt.Fprintln(os.Stderr, "no hosts configured")
		os.Exit(3)
	}
	sc := bufio.NewScanner(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	for sc.Scan() {
		var req struct {
			ID     *int64          `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil || req.ID == nil {
			continue
		}
		reply := func(result any) {
			_ = out.Encode(map[string]any{"jsonrpc": "2.0", "id": *req.ID, "result": result})
		}
		switch req.Method {
		case "initialize":
			// A notification first, which the client must skip.
			_ = out.Encode(map[string]any{"jsonrpc": "2.0", "method": "notifications/message", "params": map[string]any{}})
			reply(map[string]any{"protocolVersion": "2025-06-18", "instructions": "use desks"})
		case "tools/list":
			reply(map[string]any{"tools": []any{map[string]any{"name": "echo", "description": "say it back", "inputSchema": map[string]any{"type": "object"}}}})
		case "tools/call":
			var p struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &p)
			switch p.Name {
			case "echo":
				reply(map[string]any{"content": []any{
					map[string]any{"type": "text", "text": fmt.Sprint(p.Arguments["text"])},
					map[string]any{"type": "image", "data": "aGk=", "mimeType": "image/png"},
				}})
			case "slow":
				// Never answers: the client gives up and says so.
			default:
				_ = out.Encode(map[string]any{"jsonrpc": "2.0", "id": *req.ID, "error": map[string]any{"code": -32602, "message": "no tool " + p.Name}})
			}
		}
	}
}

func start(t *testing.T, mode string) (*Client, error) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return Start(ctx, exe, nil, append(os.Environ(), "MCP_FAKE_SERVER="+mode))
}

func TestClientListsAndCalls(t *testing.T) {
	c, err := start(t, "ok")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.Instructions != "use desks" {
		t.Errorf("instructions = %q", c.Instructions)
	}
	ctx := context.Background()
	tools, err := c.Tools(ctx)
	if err != nil || len(tools) != 1 || tools[0].Name != "echo" {
		t.Fatalf("tools = %+v, %v", tools, err)
	}
	res, err := c.Call(ctx, "echo", map[string]any{"text": "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text() != "hello" || len(res.Content) != 2 || res.Content[1].Data != "aGk=" {
		t.Errorf("result = %+v", res)
	}
	if _, err := c.Call(ctx, "nope", nil); err == nil || !strings.Contains(err.Error(), "no tool nope") {
		t.Errorf("unknown tool: %v", err)
	}
}

func TestClientCallGivesUpWithContext(t *testing.T) {
	c, err := start(t, "ok")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := c.Call(ctx, "slow", nil); err != context.DeadlineExceeded {
		t.Errorf("err = %v", err)
	}
	// The client still works after a call it gave up on.
	if _, err := c.Call(context.Background(), "echo", map[string]any{"text": "x"}); err != nil {
		t.Errorf("after cancel: %v", err)
	}
}

func TestClientReportsAServerThatDies(t *testing.T) {
	_, err := start(t, "crash")
	if err == nil || !strings.Contains(err.Error(), "no hosts configured") {
		t.Fatalf("err = %v", err)
	}
}

func TestCloseStopsTheServer(t *testing.T) {
	c, err := start(t, "ok")
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	if c.Alive() {
		t.Error("still alive after Close")
	}
}
