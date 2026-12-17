package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/justin06lee/alpaca/internal/catalog"
	"github.com/justin06lee/alpaca/internal/models"
	"github.com/justin06lee/alpaca/internal/ollama"
	"github.com/justin06lee/alpaca/internal/settings"
)

// The Manager is the gateway's backend when alpaca runs models itself. These
// methods are the gateway's side of it; the request and reply types are the
// ones the Ollama client already uses, so the gateway handles both backends
// the same way.

// Name identifies the backend.
func (m *Manager) Name() string { return "llama.cpp" }

// Location is where the engine is, for diagnostics.
func (m *Manager) Location() string { return m.opts.Binary }

// Models lists the installed models.
func (m *Manager) Models(ctx context.Context) ([]ollama.Model, error) {
	list, err := m.opts.Store.List()
	if err != nil {
		return nil, err
	}
	out := make([]ollama.Model, 0, len(list))
	for _, mod := range list {
		var om ollama.Model
		om.Name = mod.Name
		om.Size = mod.Size
		om.ModifiedAt = mod.InstalledAt
		om.Details.Family = mod.Architecture
		om.Details.ParameterSize = mod.ParameterSize
		om.Details.Quantization = mod.Quantization
		out = append(out, om)
	}
	return out, nil
}

// Capabilities reports what a model can do, in Ollama's vocabulary.
func (m *Manager) Capabilities(ctx context.Context, name string) ([]string, error) {
	mod, err := m.opts.Store.Get(name)
	if err != nil {
		return nil, notFound(err)
	}
	if mod.Kind == models.KindEmbedding {
		return []string{"embedding"}, nil
	}
	caps := []string{"completion"}
	if mod.Tools {
		caps = append(caps, "tools")
	}
	if mod.Projector != "" {
		caps = append(caps, "vision")
	}
	return caps, nil
}

func notFound(err error) error {
	var nf *models.NotFoundError
	if errors.As(err, &nf) {
		return &StatusError{Status: http.StatusNotFound, Message: err.Error()}
	}
	return err
}

// Install installs a model into the store, unloading any running copy of an
// older install under the same name. allowFiles permits a path on this
// machine as the source.
func (m *Manager) Install(ctx context.Context, ref string, allowFiles bool, progress func(models.Progress)) (*models.Model, error) {
	name := ""
	if install, as, ok, err := catalog.Resolve(ctx, ref, m.opts.UserAgent); err == nil && ok {
		// A name from alpaca's catalogue: its weights on Hugging Face.
		ref, name = install, as
	}
	mod, err := m.opts.Store.Install(ctx, ref, models.InstallOptions{
		Name:       name,
		Progress:   progress,
		UserAgent:  m.opts.UserAgent,
		AllowFiles: allowFiles,
	})
	if err != nil {
		return nil, err
	}
	m.Unload(mod.Name)
	return mod, nil
}

// Remove uninstalls a model, stopping it first if it is loaded.
func (m *Manager) Remove(ctx context.Context, name string) error {
	mod, err := m.opts.Store.Get(name)
	if err != nil {
		return notFound(err)
	}
	m.Unload(mod.Name)
	if _, err = m.opts.Store.Remove(mod.Name); err != nil {
		return err
	}
	m.forgetSettings(mod.Name)
	return nil
}

// --- chat -----------------------------------------------------------------

type oaiToolCall struct {
	Index    *int   `json:"index,omitempty"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type oaiMessage struct {
	Role       string        `json:"role"`
	Content    any           `json:"content"`
	ToolCalls  []oaiToolCall `json:"tool_calls,omitempty"`
	ToolCallID string        `json:"tool_call_id,omitempty"`
}

type oaiRequest struct {
	Model          string            `json:"model"`
	Messages       []oaiMessage      `json:"messages"`
	Stream         bool              `json:"stream"`
	StreamOptions  map[string]bool   `json:"stream_options,omitempty"`
	Temperature    *float64          `json:"temperature,omitempty"`
	TopP           *float64          `json:"top_p,omitempty"`
	TopK           *int              `json:"top_k,omitempty"`
	MaxTokens      *int              `json:"max_tokens,omitempty"`
	Seed           *int              `json:"seed,omitempty"`
	Stop           []string          `json:"stop,omitempty"`
	ResponseFormat map[string]string `json:"response_format,omitempty"`
	Tools          []ollama.Tool     `json:"tools,omitempty"`
	// ReasoningEffort reaches templates that take a level; "none" with
	// enable_thinking false turns thinking off for the ones that only have
	// a switch.
	ReasoningEffort    string         `json:"reasoning_effort,omitempty"`
	ChatTemplateKwargs map[string]any `json:"chat_template_kwargs,omitempty"`
	// Extra carries the sampling settings that have no field above, in
	// llama-server's own names.
	Extra map[string]any `json:"-"`
}

// MarshalJSON writes the request with Extra's fields alongside the others.
// A field the request already has wins.
func (r oaiRequest) MarshalJSON() ([]byte, error) {
	type plain oaiRequest
	base, err := json.Marshal(plain(r))
	if err != nil || len(r.Extra) == 0 {
		return base, err
	}
	var merged map[string]json.RawMessage
	if err := json.Unmarshal(base, &merged); err != nil {
		return nil, err
	}
	for k, v := range r.Extra {
		if _, taken := merged[k]; taken {
			continue
		}
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		merged[k] = raw
	}
	return json.Marshal(merged)
}

type oaiChunk struct {
	Choices []struct {
		Delta struct {
			Content   string        `json:"content"`
			ToolCalls []oaiToolCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Timings *struct {
		PromptMS    float64 `json:"prompt_ms"`
		PredictedMS float64 `json:"predicted_ms"`
		PredictedN  int     `json:"predicted_n"`
		PromptN     int     `json:"prompt_n"`
	} `json:"timings"`
	Error *apiError `json:"error"`
}

type apiError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Type    string `json:"type"`
}

// translate turns a gateway request into llama-server's OpenAI request.
// What the request asks for wins; where it is silent, the sampling settings
// fill in (params, already holding the publisher's recommendations below
// anything set), and the model's own stop words and system prompt.
func translate(req ollama.ChatRequest, mod *models.Model, params map[string]any) (oaiRequest, error) {
	out := oaiRequest{
		Model:         mod.Name,
		Stream:        true,
		StreamOptions: map[string]bool{"include_usage": true},
		Tools:         req.Tools,
	}
	if o := req.Options; o != nil {
		out.Temperature, out.TopP, out.TopK = o.Temperature, o.TopP, o.TopK
		out.MaxTokens, out.Seed, out.Stop = o.NumPredict, o.Seed, o.Stop
	}
	extra := map[string]any{}
	for k, v := range params {
		extra[k] = v
	}
	takeFloat(extra, "temperature", &out.Temperature)
	takeFloat(extra, "top_p", &out.TopP)
	takeInt(extra, "top_k", &out.TopK)
	takeInt(extra, "seed", &out.Seed)
	takeInt(extra, "max_tokens", &out.MaxTokens)
	if out.Temperature == nil {
		out.Temperature = mod.Params.Temperature
	}
	if out.TopP == nil {
		out.TopP = mod.Params.TopP
	}
	if out.TopK == nil {
		out.TopK = mod.Params.TopK
	}
	if out.MaxTokens != nil && *out.MaxTokens < 0 {
		// No limit is llama.cpp's default; saying so is not needed.
		out.MaxTokens = nil
	}
	if len(extra) > 0 {
		out.Extra = extra
	}
	if len(out.Stop) == 0 {
		out.Stop = mod.Params.Stop
	}
	if req.Format == "json" {
		out.ResponseFormat = map[string]string{"type": "json_object"}
	}
	if req.Effort != "" {
		out.ReasoningEffort = req.Effort
		if req.Effort == "none" {
			out.ChatTemplateKwargs = map[string]any{"enable_thinking": false}
		}
	}

	hasSystem := false
	for _, msg := range req.Messages {
		if msg.Role == "system" {
			hasSystem = true
		}
	}
	if !hasSystem && mod.Params.System != "" {
		out.Messages = append(out.Messages, oaiMessage{Role: "system", Content: mod.Params.System})
	}

	for _, msg := range req.Messages {
		om := oaiMessage{Role: msg.Role, Content: msg.Content, ToolCallID: msg.ToolCallID}
		if len(msg.Images) > 0 {
			if mod.Projector == "" {
				return oaiRequest{}, &StatusError{Status: http.StatusBadRequest,
					Message: mod.Name + " cannot read images: it was installed without a vision projector"}
			}
			parts := []map[string]any{}
			if msg.Content != "" {
				parts = append(parts, map[string]any{"type": "text", "text": msg.Content})
			}
			for _, img := range msg.Images {
				parts = append(parts, map[string]any{
					"type":      "image_url",
					"image_url": map[string]string{"url": "data:" + imageType(img) + ";base64," + img},
				})
			}
			om.Content = parts
		}
		for _, call := range msg.ToolCalls {
			var tc oaiToolCall
			tc.ID = call.ID
			tc.Type = "function"
			tc.Function.Name = call.Function.Name
			tc.Function.Arguments = argumentString(call.Function.Arguments)
			om.ToolCalls = append(om.ToolCalls, tc)
		}
		out.Messages = append(out.Messages, om)
	}
	return out, nil
}

// takeFloat moves a setting into a request field the request left empty.
func takeFloat(extra map[string]any, key string, field **float64) {
	v, ok := extra[key]
	if !ok {
		return
	}
	delete(extra, key)
	if f, isFloat := v.(float64); isFloat && *field == nil {
		*field = &f
	}
}

func takeInt(extra map[string]any, key string, field **int) {
	v, ok := extra[key]
	if !ok {
		return
	}
	delete(extra, key)
	if n, isInt := v.(int64); isInt && *field == nil {
		i := int(n)
		*field = &i
	}
}

// argumentString renders tool-call arguments as the JSON-encoded string the
// OpenAI format wants, whichever shape they arrived in.
func argumentString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "{}"
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

// imageType sniffs an image's MIME type from its first bytes.
func imageType(b64 string) string {
	head := b64
	if len(head) > 64 {
		head = head[:64]
	}
	data, _ := base64.StdEncoding.DecodeString(head[:len(head)/4*4])
	t := http.DetectContentType(data)
	if strings.HasPrefix(t, "image/") {
		return t
	}
	return "image/png"
}

// Chat streams a reply from the model, loading it first if needed.
func (m *Manager) Chat(ctx context.Context, req ollama.ChatRequest, onChunk func(ollama.Chunk) error) error {
	p, release, loaded, err := m.acquire(ctx, req.Model)
	if err != nil {
		return err
	}
	defer release()
	if p.model.Kind == models.KindEmbedding {
		return &StatusError{Status: http.StatusBadRequest,
			Message: p.model.Name + " is an embedding model; it cannot chat"}
	}

	vals, err := m.resolve(p.model)
	if err != nil {
		return err
	}
	body, err := translate(req, p.model, settings.RequestParams(vals))
	if err != nil {
		return err
	}
	resp, err := p.post(ctx, "/v1/chat/completions", body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	var (
		think   ollama.ThinkFilter
		calls   = map[int]*ollama.ToolCall{}
		args    = map[int]*strings.Builder{}
		order   []int
		reason  string
		stats   ollama.Stats
		started = time.Now()
	)
	stats.LoadDuration = loaded

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 8<<20)
	finished := false
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		data, ok := bytes.CutPrefix(line, []byte("data:"))
		if !ok {
			if msg, isErr := bytes.CutPrefix(line, []byte("error:")); isErr {
				return streamError(msg)
			}
			continue
		}
		data = bytes.TrimSpace(data)
		if string(data) == "[DONE]" {
			finished = true
			break
		}
		var ch oaiChunk
		if err := json.Unmarshal(data, &ch); err != nil {
			return fmt.Errorf("llama-server sent an unreadable stream frame: %w", err)
		}
		if ch.Error != nil {
			return &StatusError{Status: statusOr(ch.Error.Code, http.StatusBadGateway), Message: ch.Error.Message}
		}
		if ch.Usage != nil {
			stats.PromptTokens = ch.Usage.PromptTokens
			stats.EvalTokens = ch.Usage.CompletionTokens
		}
		if ch.Timings != nil {
			stats.EvalDuration = time.Duration(ch.Timings.PredictedMS * float64(time.Millisecond))
			stats.TotalDuration = loaded + time.Duration((ch.Timings.PromptMS+ch.Timings.PredictedMS)*float64(time.Millisecond))
			if stats.EvalTokens == 0 {
				stats.EvalTokens = ch.Timings.PredictedN
			}
		}
		for _, choice := range ch.Choices {
			if choice.FinishReason != nil {
				reason = *choice.FinishReason
			}
			for _, tc := range choice.Delta.ToolCalls {
				i := len(order)
				if tc.Index != nil {
					i = *tc.Index
				}
				call, ok := calls[i]
				if !ok {
					call = &ollama.ToolCall{}
					calls[i] = call
					args[i] = &strings.Builder{}
					order = append(order, i)
				}
				if tc.ID != "" {
					call.ID = tc.ID
				}
				if tc.Function.Name != "" {
					call.Function.Name = tc.Function.Name
				}
				args[i].WriteString(tc.Function.Arguments)
			}
			if text := think.Feed(choice.Delta.Content); text != "" {
				if err := onChunk(ollama.Chunk{Content: text}); err != nil {
					return err
				}
			}
		}
	}
	if err := sc.Err(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("read llama-server stream: %w", err)
	}
	if !finished {
		return fmt.Errorf("llama-server closed the stream before finishing the reply")
	}

	if rest := think.Flush(); rest != "" {
		if err := onChunk(ollama.Chunk{Content: rest}); err != nil {
			return err
		}
	}
	if len(order) > 0 {
		sort.Ints(order)
		var out []ollama.ToolCall
		for n, i := range order {
			call := *calls[i]
			call.Function.Arguments = rawArguments(args[i].String())
			if call.ID == "" {
				call.ID = fmt.Sprintf("call_%d", n)
			}
			out = append(out, call)
		}
		if err := onChunk(ollama.Chunk{ToolCalls: out}); err != nil {
			return err
		}
	}
	if stats.TotalDuration == 0 {
		stats.TotalDuration = time.Since(started) + loaded
	}
	return onChunk(ollama.Chunk{Done: true, Reason: reason, Stats: stats})
}

// rawArguments keeps arguments that are valid JSON as they are, and wraps
// anything else as a JSON string so it can still be carried and reported.
func rawArguments(s string) json.RawMessage {
	s = strings.TrimSpace(s)
	if s == "" {
		return json.RawMessage("{}")
	}
	if json.Valid([]byte(s)) {
		return json.RawMessage(s)
	}
	quoted, _ := json.Marshal(s)
	return quoted
}

func statusOr(code, fallback int) int {
	if code >= 400 && code <= 599 {
		return code
	}
	return fallback
}

func streamError(raw []byte) error {
	var wrapped struct {
		Error apiError `json:"error"`
	}
	if json.Unmarshal(bytes.TrimSpace(raw), &wrapped) == nil && wrapped.Error.Message != "" {
		return &StatusError{Status: statusOr(wrapped.Error.Code, http.StatusBadGateway), Message: wrapped.Error.Message}
	}
	return fmt.Errorf("llama-server: %s", bytes.TrimSpace(raw))
}

// --- embeddings -------------------------------------------------------------

// Embed returns one embedding per input.
func (m *Manager) Embed(ctx context.Context, model string, input []string) ([][]float64, error) {
	mod, err := m.opts.Store.Get(model)
	if err != nil {
		return nil, notFound(err)
	}
	if mod.Kind != models.KindEmbedding {
		return nil, &StatusError{Status: http.StatusBadRequest,
			Message: mod.Name + " is a chat model; embeddings need an embedding model, like bge-m3"}
	}
	p, release, _, err := m.acquire(ctx, mod.Name)
	if err != nil {
		return nil, err
	}
	defer release()

	resp, err := p.post(ctx, "/v1/embeddings", map[string]any{"model": mod.Name, "input": input})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var payload struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256<<20)).Decode(&payload); err != nil {
		return nil, fmt.Errorf("decode embeddings: %w", err)
	}
	sort.Slice(payload.Data, func(i, j int) bool { return payload.Data[i].Index < payload.Data[j].Index })
	out := make([][]float64, len(payload.Data))
	for i, d := range payload.Data {
		out[i] = d.Embedding
	}
	return out, nil
}

// --- transport ----------------------------------------------------------------

// engineClient carries requests to the local llama-server processes. No
// overall timeout: a long reply is a long response body. The caller's
// context ends it.
var engineClient = &http.Client{Transport: &http.Transport{
	Proxy:               nil,
	MaxIdleConnsPerHost: 4,
	IdleConnTimeout:     90 * time.Second,
}}

func (p *proc) post(ctx context.Context, path string, body any) (*http.Response, error) {
	buf, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.base+path, bytes.NewReader(buf))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.key)
	resp, err := engineClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if p.exited() {
			return nil, p.failure("llama-server stopped running " + p.model.Name)
		}
		return nil, fmt.Errorf("reach llama-server for %s: %w", p.model.Name, err)
	}
	if resp.StatusCode >= 400 {
		defer resp.Body.Close()
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		var wrapped struct {
			Error apiError `json:"error"`
		}
		msg := strings.TrimSpace(string(snippet))
		if json.Unmarshal(snippet, &wrapped) == nil && wrapped.Error.Message != "" {
			msg = wrapped.Error.Message
		}
		status := resp.StatusCode
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			// The key between alpaca and its own llama-server; passing the
			// status on would tell the client its key was wrong.
			status = http.StatusBadGateway
			msg = "llama-server refused the engine's key: " + msg
		}
		return nil, &StatusError{Status: status, Message: msg}
	}
	return resp, nil
}
