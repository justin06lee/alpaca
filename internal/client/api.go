package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"
)

// Message is one turn of a conversation.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	// ToolCalls is set on an assistant turn that asked for tools to run.
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	// ToolCallID ties a tool turn to the call it answers.
	ToolCallID string `json:"tool_call_id,omitempty"`
}

// Roles used by the chat API.
const (
	RoleSystem    = "system"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// Tool is a function the model may ask the client to run, in OpenAI's shape.
type Tool struct {
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

// ToolFunction is a tool's name, what it does, and its JSON Schema parameters.
type ToolFunction struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Parameters  any    `json:"parameters"`
}

// ToolCall is the model asking for a tool to run. Arguments is the
// JSON-encoded object of its arguments, as a string, the way OpenAI sends it.
type ToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function ToolCallFunction `json:"function"`
}

// ToolCallFunction names the tool and carries its arguments.
type ToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ChatRequest asks for a completion.
type ChatRequest struct {
	Model       string
	Messages    []Message
	Temperature *float64
	MaxTokens   *int
	// Effort is how hard a reasoning model thinks: "" leaves it to the
	// model; "none", "low", "medium" or "high" ask.
	Effort string
	// NoSearch withholds permission for the model to search the web.
	NoSearch bool
	// Tools are functions the model may ask this client to run. A call to
	// one ends the reply with FinishReason "tool_calls" and the calls on the
	// last chunk before Done.
	Tools []Tool
}

// Usage reports token counts for a completed reply.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// Chunk is one increment of a streamed reply.
type Chunk struct {
	Content      string
	Done         bool
	FinishReason string
	Usage        *Usage
	// Event and Detail report work the gateway did on our behalf mid-turn,
	// such as a web search. They ride in a field standard OpenAI clients
	// ignore, so they cost nothing for anyone who does not want them.
	Event  string
	Detail string
	// ToolCalls are the calls the model made, complete, on one chunk.
	ToolCalls []ToolCall
}

// SearchResult is one hit from the server's search provider.
type SearchResult struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet"`
}

// Model is a model available on the server.
type Model struct {
	ID            string `json:"id"`
	Size          int64  `json:"size"`
	ParameterSize string `json:"parameter_size"`
	Quantization  string `json:"quantization"`
	Family        string `json:"family"`
}

// HumanBytes renders a model's size for a listing, in SI units to one decimal.
// A size the server did not report comes out as a dash.
func HumanBytes(n int64) string {
	if n <= 0 {
		return "-"
	}
	const unit = 1000
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for n/div >= unit && exp < 3 {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "kMGT"[exp])
}

// Info describes the connected server.
type Info struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Models  int    `json:"models"`
	// Search reports whether the server can search the web for the model.
	Search struct {
		Enabled bool `json:"enabled"`
		// Installable reports a server that can install web search on
		// request (InstallSearch).
		Installable bool `json:"installable"`
	} `json:"search"`
	// Backend is what runs the server's models.
	Backend struct {
		Name     string `json:"name"`
		Location string `json:"location"`
		Version  string `json:"version"`
		Error    string `json:"error"`
		// Installs reports a server that installs models on request.
		Installs bool `json:"installs"`
	} `json:"backend"`
	// Ollama is what servers from before the engine report instead.
	Ollama struct {
		Version string `json:"version"`
		URL     string `json:"url"`
		Error   string `json:"error"`
	} `json:"ollama"`
}

// BackendName and BackendVersion describe what runs the models, whichever
// way the server reported it.
func (i *Info) BackendName() string {
	if i.Backend.Name != "" {
		return i.Backend.Name
	}
	return "ollama"
}

// BackendVersion is the backend's version, or "" when it is unknown.
func (i *Info) BackendVersion() string {
	if i.Backend.Name != "" {
		return i.Backend.Version
	}
	return i.Ollama.Version
}

// Chat streams a completion, calling onChunk for each increment.
func (c *Client) Chat(ctx context.Context, req ChatRequest, onChunk func(Chunk) error) error {
	payload := map[string]any{
		"model":    req.Model,
		"messages": req.Messages,
		"stream":   true,
		// Ask for token counts so the TUI can show throughput; OpenAI omits
		// usage from streams unless this is set.
		"stream_options": map[string]any{"include_usage": true},
	}
	if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	}
	if req.MaxTokens != nil {
		payload["max_tokens"] = *req.MaxTokens
	}
	if req.Effort != "" {
		payload["reasoning_effort"] = req.Effort
	}
	switch {
	case len(req.Tools) > 0:
		payload["tools"] = req.Tools
		if req.NoSearch {
			// tool_choice "none" would forbid these tools too; this keeps
			// only the server's web search out.
			payload["web_search"] = false
		}
	case req.NoSearch:
		payload["tool_choice"] = "none"
	}

	resp, err := c.post(ctx, "/v1/chat/completions", payload)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	return parseSSE(ctx, resp.Body, onChunk)
}

// parseSSE reads an OpenAI-style event stream.
func parseSSE(ctx context.Context, body io.Reader, onChunk func(Chunk) error) error {
	scan := bufio.NewScanner(body)
	scan.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var sawTerminator bool
	// Tool calls stream in fragments keyed by index: the first fragment of
	// each carries its id and name, the rest pieces of its arguments.
	var calls []ToolCall
	callAt := map[int]int{}
	for scan.Scan() {
		line := bytes.TrimSpace(scan.Bytes())
		if len(line) == 0 {
			continue // blank line separates events
		}
		payload, found := bytes.CutPrefix(line, []byte("data:"))
		if !found {
			continue // comments and other SSE fields are not used here
		}
		// The space after the colon is optional in SSE. The gateway sends it;
		// other OpenAI-compatible servers and some proxies do not.
		payload = bytes.TrimPrefix(payload, []byte(" "))
		if string(payload) == "[DONE]" {
			sawTerminator = true
			break
		}

		// One decode per frame: this runs for every token of every reply. The
		// error member is kept raw so that only a frame which actually carries
		// one pays for a second look.
		var frame struct {
			Error   json.RawMessage `json:"error"`
			Choices []struct {
				Delta struct {
					Content   string `json:"content"`
					ToolCalls []struct {
						Index    *int   `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
				FinishReason *string `json:"finish_reason"`
			} `json:"choices"`
			Usage  *Usage `json:"usage"`
			Alpaca *struct {
				Event  string `json:"event"`
				Detail string `json:"detail"`
			} `json:"alpaca"`
		}
		err := json.Unmarshal(payload, &frame)

		// The gateway reports a failure that happened after the stream began
		// as an error frame; surface it instead of treating it as content. It
		// is checked ahead of the decode error so a frame that is an error
		// with something else malformed beside it still reads as the error.
		if failure := streamFailure(frame.Error); failure != nil {
			return failure
		}
		if err != nil {
			return fmt.Errorf("unreadable stream frame: %w", err)
		}

		chunk := Chunk{Usage: frame.Usage}
		if frame.Alpaca != nil {
			chunk.Event, chunk.Detail = frame.Alpaca.Event, frame.Alpaca.Detail
		}
		if len(frame.Choices) > 0 {
			for _, tc := range frame.Choices[0].Delta.ToolCalls {
				i := len(callAt)
				if tc.Index != nil {
					i = *tc.Index
				}
				at, ok := callAt[i]
				if !ok {
					at = len(calls)
					callAt[i] = at
					calls = append(calls, ToolCall{Type: "function"})
				}
				if tc.ID != "" {
					calls[at].ID = tc.ID
				}
				if tc.Function.Name != "" {
					calls[at].Function.Name = tc.Function.Name
				}
				calls[at].Function.Arguments += tc.Function.Arguments
			}
			chunk.Content = frame.Choices[0].Delta.Content
			if frame.Choices[0].FinishReason != nil {
				chunk.FinishReason = *frame.Choices[0].FinishReason
			}
		}
		if chunk.Content == "" && chunk.FinishReason == "" && chunk.Usage == nil && chunk.Event == "" {
			continue // role-announcement frame, nothing to report
		}
		if err := onChunk(chunk); err != nil {
			return err
		}
	}

	if err := scan.Err(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return fmt.Errorf("read stream: %w", err)
	}
	if !sawTerminator {
		// The connection dropped mid-reply. Saying so beats silently
		// presenting a truncated answer as complete.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return fmt.Errorf("connection closed before the reply finished")
	}

	if len(calls) > 0 {
		for i := range calls {
			if calls[i].ID == "" {
				calls[i].ID = fmt.Sprintf("call_%d", i)
			}
			if strings.TrimSpace(calls[i].Function.Arguments) == "" {
				calls[i].Function.Arguments = "{}"
			}
		}
		if err := onChunk(Chunk{ToolCalls: calls}); err != nil {
			return err
		}
	}
	return onChunk(Chunk{Done: true})
}

// streamFailure turns a frame's "error" member into the error that ends the
// stream, or nil when the frame has none.
//
// Anything there other than null is a failure, whatever its shape. The gateway
// sends {"message": …}, but other servers send a bare string or an object laid
// out differently, and skipping what is not recognised is the one wrong
// answer: the [DONE] that follows would make a failed reply read as a
// complete one.
func streamFailure(raw json.RawMessage) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}

	var object struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &object) == nil && object.Message != "" {
		return fmt.Errorf("server: %s", object.Message)
	}
	var text string
	if json.Unmarshal(raw, &text) == nil && text != "" {
		return fmt.Errorf("server: %s", text)
	}

	// No message to quote, so show what was sent. It is the server's to choose
	// the size of, so only the start of it.
	const maxShown = 120
	shown := raw
	var compact bytes.Buffer
	if json.Compact(&compact, raw) == nil {
		shown = compact.Bytes()
	}
	if len(shown) > maxShown {
		cut := maxShown
		for cut > 0 && !utf8.RuneStart(shown[cut]) {
			cut--
		}
		shown = append(shown[:cut:cut], "…"...)
	}
	return fmt.Errorf("server reported an error: %s", shown)
}

// Models lists what the server can run.
func (c *Client) Models(ctx context.Context) ([]Model, error) {
	resp, err := c.get(ctx, "/v1/models")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var out struct {
		Data []Model `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode model list: %w", err)
	}
	return out.Data, nil
}

// Info fetches server details.
func (c *Client) Info(ctx context.Context) (*Info, error) {
	resp, err := c.get(ctx, "/api/info")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var info Info
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return nil, fmt.Errorf("decode server info: %w", err)
	}
	return &info, nil
}

func (c *Client) get(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, err
	}
	return c.do(req)
}

func (c *Client) post(ctx context.Context, path string, body any) (*http.Response, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.do(req)
}

func (c *Client) do(req *http.Request) (*http.Response, error) {
	req.Header.Set("Authorization", "Bearer "+c.profile.APIKey)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request to %s failed: %w", c.route.Endpoint, err)
	}
	if resp.StatusCode >= 400 {
		defer resp.Body.Close()
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 8*1024))

		var body struct {
			Error struct {
				Message string `json:"message"`
				Code    string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(snippet, &body) == nil && body.Error.Message != "" {
			if resp.StatusCode == http.StatusUnauthorized {
				return nil, fmt.Errorf("the server rejected this API key — re-link with a fresh "+
					"connect string from `alpaca serve` (%s)", body.Error.Message)
			}
			return nil, fmt.Errorf("%s", body.Error.Message)
		}
		return nil, fmt.Errorf("server returned %d: %s", resp.StatusCode,
			strings.TrimSpace(string(snippet)))
	}
	return resp, nil
}

// Search runs a query against the server's search provider directly, rather
// than waiting for the model to decide to call the tool.
func (c *Client) Search(ctx context.Context, query string, limit int) ([]SearchResult, error) {
	resp, err := c.post(ctx, "/api/search", map[string]any{"query": query, "limit": limit})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var out struct {
		Results []SearchResult `json:"results"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode search results: %w", err)
	}
	return out.Results, nil
}

// PullProgress is one update from a model install on the server.
type PullProgress struct {
	Status    string `json:"status"`
	File      string `json:"file"`
	Completed int64  `json:"completed"`
	Total     int64  `json:"total"`
}

// PulledModel describes a model the server just installed.
type PulledModel struct {
	Name          string `json:"name"`
	Size          int64  `json:"size"`
	Kind          string `json:"kind"`
	ParameterSize string `json:"parameter_size"`
	Quantization  string `json:"quantization"`
	Linked        bool   `json:"linked"`
}

// Pull asks the server to install a model, reporting progress as it goes.
// The download happens on the server, not here.
func (c *Client) Pull(ctx context.Context, ref string, onProgress func(PullProgress)) (*PulledModel, error) {
	resp, err := c.post(ctx, "/api/pull", map[string]any{"model": ref})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	scan := bufio.NewScanner(resp.Body)
	scan.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for scan.Scan() {
		line := bytes.TrimSpace(scan.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev struct {
			PullProgress
			Model *PulledModel `json:"model"`
			Error string       `json:"error"`
		}
		if err := json.Unmarshal(line, &ev); err != nil {
			return nil, fmt.Errorf("unreadable install progress: %w", err)
		}
		if ev.Error != "" {
			return nil, fmt.Errorf("%s", ev.Error)
		}
		if ev.Model != nil {
			return ev.Model, nil
		}
		if onProgress != nil {
			onProgress(ev.PullProgress)
		}
	}
	if err := scan.Err(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("read install progress: %w", err)
	}
	return nil, fmt.Errorf("the server stopped reporting before the install finished")
}

// InstallSearch asks the server to install web search on its machine and
// switch it on, reporting progress as it goes.
func (c *Client) InstallSearch(ctx context.Context, onProgress func(PullProgress)) error {
	resp, err := c.post(ctx, "/api/search/install", map[string]any{})
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	scan := bufio.NewScanner(resp.Body)
	scan.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for scan.Scan() {
		line := bytes.TrimSpace(scan.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev struct {
			PullProgress
			Error string `json:"error"`
		}
		if err := json.Unmarshal(line, &ev); err != nil {
			return fmt.Errorf("unreadable install progress: %w", err)
		}
		switch {
		case ev.Error != "":
			return fmt.Errorf("%s", ev.Error)
		case ev.Status == "success":
			return nil
		case onProgress != nil:
			onProgress(ev.PullProgress)
		}
	}
	if err := scan.Err(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("read install progress: %w", err)
	}
	return fmt.Errorf("the server stopped reporting before the install finished")
}

// RemoveModel asks the server to uninstall a model.
func (c *Client) RemoveModel(ctx context.Context, name string) error {
	resp, err := c.post(ctx, "/api/remove", map[string]any{"model": name})
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}
