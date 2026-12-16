package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/config"
)

// TestLiveAgentFixesATypo runs the agent loop against a real server and
// model, approving everything, in a throwaway folder. It is skipped unless
// ALPACA_LIVE_ENDPOINT, ALPACA_LIVE_ID, ALPACA_LIVE_KEY and ALPACA_LIVE_MODEL are set.
func TestLiveAgentFixesATypo(t *testing.T) {
	endpoint, key, model, id := os.Getenv("ALPACA_LIVE_ENDPOINT"), os.Getenv("ALPACA_LIVE_KEY"), os.Getenv("ALPACA_LIVE_MODEL"), os.Getenv("ALPACA_LIVE_ID")
	if endpoint == "" || key == "" || model == "" {
		t.Skip("set ALPACA_LIVE_ENDPOINT, ALPACA_LIVE_ID, ALPACA_LIVE_KEY and ALPACA_LIVE_MODEL")
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "greeting.txt"), []byte("Helo, wrold!\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "notes.md"), []byte("# Notes\nNothing here.\n"), 0o644)
	w, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	c, err := client.Connect(ctx, &config.Profile{ID: id, Name: "live", APIKey: key}, client.Options{ForceEndpoint: endpoint, SkipDiscovery: true})
	if err != nil {
		t.Fatal(err)
	}
	msgs := []client.Message{
		{Role: client.RoleSystem, Content: w.SystemPrompt()},
		{Role: client.RoleUser, Content: "Fix the spelling mistakes in greeting.txt."},
	}
	for round := 0; round < 8; round++ {
		var text strings.Builder
		var calls []client.ToolCall
		err := c.Chat(ctx, client.ChatRequest{Model: model, Messages: msgs, Tools: Tools(), NoSearch: true}, func(ch client.Chunk) error {
			text.WriteString(ch.Content)
			calls = append(calls, ch.ToolCalls...)
			if ch.Event != "" {
				t.Logf("event %s %s", ch.Event, ch.Detail)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("round %d said %q, called %d tools", round, text.String(), len(calls))
		msgs = append(msgs, client.Message{Role: client.RoleAssistant, Content: text.String(), ToolCalls: calls})
		if len(calls) == 0 {
			break
		}
		for _, call := range calls {
			p := w.Plan(call)
			r := w.Run(ctx, p)
			t.Logf("  %s(%s) → %s", call.Function.Name, call.Function.Arguments, r.Summary)
			msgs = append(msgs, client.Message{Role: client.RoleTool, Content: r.Output, ToolCallID: call.ID})
		}
	}
	data, _ := os.ReadFile(filepath.Join(dir, "greeting.txt"))
	t.Logf("greeting.txt now: %q", data)
	if !strings.Contains(string(data), "Hello, world!") {
		t.Errorf("the typo is still there: %q", data)
	}
}
