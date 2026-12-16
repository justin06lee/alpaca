package server

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/justin06lee/alpaca/internal/ollama"
)

// maxRequestBytes is generous because chat requests carry base64 images for
// multimodal models.
const maxRequestBytes = 32 << 20

// ---------------------------------------------------------------------------
// Request types
// ---------------------------------------------------------------------------

type chatCompletionRequest struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`
	Stream   bool          `json:"stream"`

	Temperature *float64 `json:"temperature"`
	TopP        *float64 `json:"top_p"`
	TopK        *int     `json:"top_k"`
	// OpenAI deprecated max_tokens in favour of max_completion_tokens; accept
	// both so old and new clients each work.
	MaxTokens           *int `json:"max_tokens"`
	MaxCompletionTokens *int `json:"max_completion_tokens"`

	Stop stringList `json:"stop"`
	// ReasoningEffort is OpenAI's: "none" turns a reasoning model's thinking
	// off; "minimal", "low", "medium" and "high" ask for a level.
	ReasoningEffort string `json:"reasoning_effort"`
	// ToolChoice "none" keeps the gateway's own tools — web search — out of
	// the request. It is how a client withholds permission to search.
	ToolChoice json.RawMessage `json:"tool_choice"`
	// Tools are the client's own functions. A call to one is handed back to
	// the client to run, in OpenAI's shape, rather than run here.
	Tools []clientTool `json:"tools"`
	// WebSearch false keeps the gateway's web search out while leaving the
	// client's own tools in, which tool_choice "none" cannot. An alpaca
	// extension; other clients never send it.
	WebSearch      *bool           `json:"web_search"`
	Seed           *int            `json:"seed"`
	ResponseFormat *responseFormat `json:"response_format"`
	StreamOptions  *streamOptions  `json:"stream_options"`
}

type responseFormat struct {
	Type string `json:"type"`
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type chatMessage struct {
	Role    string  `json:"role"`
	Content content `json:"content"`
	// ToolCalls is an assistant turn's request for tools, replayed by the
	// client; ToolCallID ties a tool turn to the call it answers.
	ToolCalls  []wireToolCall `json:"tool_calls"`
	ToolCallID string         `json:"tool_call_id"`
	Name       string         `json:"name"`
}

// clientTool is one function declaration in OpenAI's shape.
type clientTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

// wireToolCall is a tool call in OpenAI's shape: arguments as a
// JSON-encoded string. Index is set only on streamed deltas.
type wireToolCall struct {
	Index    *int   `json:"index,omitempty"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name string `json:"name"`
		// Arguments is kept raw on the way in: OpenAI sends a string, and
		// some clients send the object itself.
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

// toWire renders a model's tool call for the client, with an id it can
// answer to.
func toWire(call ollama.ToolCall) wireToolCall {
	var w wireToolCall
	w.ID = call.ID
	if w.ID == "" {
		w.ID = "call_" + strings.TrimPrefix(newCompletionID(), "chatcmpl-")
	}
	w.Type = "function"
	w.Function.Name = call.Function.Name
	args, _ := json.Marshal(argumentText(call.Function.Arguments))
	w.Function.Arguments = args
	return w
}

// argumentText is a call's arguments as the JSON text of an object,
// whichever shape they arrived in.
func argumentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "{}"
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

// argumentObject is the reverse: arguments as raw JSON, an object when the
// text holds one, which is what Ollama wants and llama.cpp accepts.
func argumentObject(raw json.RawMessage) json.RawMessage {
	text := strings.TrimSpace(argumentText(raw))
	if text == "" {
		return json.RawMessage("{}")
	}
	if json.Valid([]byte(text)) {
		return json.RawMessage(text)
	}
	quoted, _ := json.Marshal(text)
	return quoted
}

// content accepts both shapes OpenAI allows for a message body: a plain string,
// or an array of typed parts for multimodal input.
type content struct {
	Text   string
	Images []string
}

func (c *content) UnmarshalJSON(data []byte) error {
	// The common case: a bare string.
	var text string
	if err := json.Unmarshal(data, &text); err == nil {
		c.Text = text
		return nil
	}
	// An assistant message carrying only tool calls has null content.
	if string(data) == "null" {
		return nil
	}

	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL *struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if err := json.Unmarshal(data, &parts); err != nil {
		return fmt.Errorf("message content must be a string or an array of content parts")
	}

	var sb strings.Builder
	for _, part := range parts {
		switch part.Type {
		case "text":
			sb.WriteString(part.Text)
		case "image_url":
			if part.ImageURL == nil {
				continue
			}
			// Ollama wants raw base64, so a data: URL has to be unwrapped.
			// Remote URLs are refused rather than fetched: making the gateway
			// fetch arbitrary URLs would turn it into an SSRF proxy into
			// whatever network it is running on.
			payload, ok := decodeDataURL(part.ImageURL.URL)
			if !ok {
				return fmt.Errorf("image_url must be a base64 data: URL; alpaca does not fetch remote images")
			}
			c.Images = append(c.Images, payload)
		}
	}
	c.Text = sb.String()
	return nil
}

// decodeDataURL pulls the base64 payload out of a data: URL.
func decodeDataURL(url string) (string, bool) {
	if !strings.HasPrefix(url, "data:") {
		return "", false
	}
	_, payload, found := strings.Cut(url, ",")
	if !found {
		return "", false
	}
	// Validate now so a malformed image fails here with a clear message rather
	// than deep inside the daemon.
	if _, err := base64.StdEncoding.DecodeString(payload); err != nil {
		return "", false
	}
	return payload, true
}

// stringList accepts OpenAI's "one or many" fields, which may be a bare string
// or an array of them.
type stringList []string

func (s *stringList) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return nil
	}
	var single string
	if err := json.Unmarshal(data, &single); err == nil {
		*s = []string{single}
		return nil
	}
	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return fmt.Errorf("expected a string or an array of strings")
	}
	*s = many
	return nil
}

// toOllama translates the request, returning a client-facing error for anything
// invalid.
func (r *chatCompletionRequest) toOllama() (ollama.ChatRequest, error) {
	if strings.TrimSpace(r.Model) == "" {
		return ollama.ChatRequest{}, errors.New("`model` is required")
	}
	if len(r.Messages) == 0 {
		return ollama.ChatRequest{}, errors.New("`messages` must contain at least one message")
	}

	msgs := make([]ollama.Message, 0, len(r.Messages))
	// A tool turn names the call it answers; Ollama wants the tool's name.
	callNames := map[string]string{}
	for i, m := range r.Messages {
		role := strings.TrimSpace(m.Role)
		if role == "" {
			return ollama.ChatRequest{}, fmt.Errorf("messages[%d] is missing `role`", i)
		}
		msg := ollama.Message{Role: role, Content: m.Content.Text, Images: m.Content.Images, ToolCallID: m.ToolCallID}
		for _, call := range m.ToolCalls {
			msg.ToolCalls = append(msg.ToolCalls, ollama.ToolCall{
				ID: call.ID,
				Function: ollama.ToolCallFunction{
					Name:      call.Function.Name,
					Arguments: argumentObject(call.Function.Arguments),
				},
			})
			callNames[call.ID] = call.Function.Name
		}
		if role == "tool" {
			msg.ToolName = m.Name
			if msg.ToolName == "" {
				msg.ToolName = callNames[m.ToolCallID]
			}
		}
		msgs = append(msgs, msg)
	}

	opts := &ollama.Options{
		Temperature: r.Temperature,
		TopP:        r.TopP,
		TopK:        r.TopK,
		Seed:        r.Seed,
		Stop:        r.Stop,
	}
	if r.MaxCompletionTokens != nil {
		opts.NumPredict = r.MaxCompletionTokens
	} else if r.MaxTokens != nil {
		opts.NumPredict = r.MaxTokens
	}

	req := ollama.ChatRequest{Model: r.Model, Messages: msgs, Options: opts}
	for i, t := range r.Tools {
		if t.Type != "" && t.Type != "function" {
			return ollama.ChatRequest{}, fmt.Errorf("tools[%d]: only function tools are supported", i)
		}
		if strings.TrimSpace(t.Function.Name) == "" {
			return ollama.ChatRequest{}, fmt.Errorf("tools[%d] is missing `function.name`", i)
		}
		var params any = map[string]any{"type": "object", "properties": map[string]any{}}
		if len(t.Function.Parameters) > 0 && string(t.Function.Parameters) != "null" {
			params = t.Function.Parameters
		}
		req.Tools = append(req.Tools, ollama.Tool{Type: "function", Function: ollama.ToolFunction{
			Name: t.Function.Name, Description: t.Function.Description, Parameters: params,
		}})
	}
	switch effort := strings.ToLower(strings.TrimSpace(r.ReasoningEffort)); effort {
	case "":
	case "none", "low", "medium", "high":
		req.Effort = effort
	case "minimal":
		req.Effort = "low"
	default:
		return ollama.ChatRequest{}, fmt.Errorf("`reasoning_effort` must be none, minimal, low, medium or high, not %q", r.ReasoningEffort)
	}
	if r.ResponseFormat != nil && r.ResponseFormat.Type == "json_object" {
		req.Format = "json"
	}
	return req, nil
}

// toolsRefused reports a request that set tool_choice to "none".
func (r *chatCompletionRequest) toolsRefused() bool {
	var choice string
	return json.Unmarshal(r.ToolChoice, &choice) == nil && choice == "none"
}

// ---------------------------------------------------------------------------
// Response types
// ---------------------------------------------------------------------------

type completionResponse struct {
	ID      string             `json:"id"`
	Object  string             `json:"object"`
	Created int64              `json:"created"`
	Model   string             `json:"model"`
	Choices []completionChoice `json:"choices"`
	Usage   *usage             `json:"usage,omitempty"`
}

type completionChoice struct {
	Index        int         `json:"index"`
	Message      responseMsg `json:"message"`
	FinishReason string      `json:"finish_reason"`
}

type chunkResponse struct {
	ID      string        `json:"id"`
	Object  string        `json:"object"`
	Created int64         `json:"created"`
	Model   string        `json:"model"`
	Choices []chunkChoice `json:"choices"`
	Usage   *usage        `json:"usage,omitempty"`
	// Alpaca carries out-of-band progress that has no place in the OpenAI
	// schema. Clients that do not know about it see a chunk with no choices
	// and skip it, which is exactly the desired behaviour.
	Alpaca *alpacaEvent `json:"alpaca,omitempty"`
}

// alpacaEvent reports something the gateway did on the client's behalf.
type alpacaEvent struct {
	Event  string `json:"event"`
	Detail string `json:"detail,omitempty"`
}

type chunkChoice struct {
	Index        int         `json:"index"`
	Delta        responseMsg `json:"delta"`
	FinishReason *string     `json:"finish_reason"`
}

type responseMsg struct {
	Role      string         `json:"role,omitempty"`
	Content   string         `json:"content,omitempty"`
	ToolCalls []wireToolCall `json:"tool_calls,omitempty"`
}

type usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

func usageFrom(s ollama.Stats) *usage {
	return &usage{
		PromptTokens:     s.PromptTokens,
		CompletionTokens: s.EvalTokens,
		TotalTokens:      s.PromptTokens + s.EvalTokens,
	}
}

// finishReason maps Ollama's done_reason onto OpenAI's vocabulary. The two
// already agree on the words they share ("stop", "length"), so only a missing
// reason needs a value.
func finishReason(reason string) string {
	if reason == "" {
		return "stop"
	}
	return reason
}

func newCompletionID() string {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		// An ID only has to be unique enough to correlate logs; a timestamp is
		// an acceptable fallback if the entropy source is unavailable.
		return fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	}
	return "chatcmpl-" + hex.EncodeToString(buf)
}

// ---------------------------------------------------------------------------
// Handlers
// ---------------------------------------------------------------------------

func (s *Server) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	var req chatCompletionRequest
	if !decodeBody(w, r, &req) {
		return
	}

	ollamaReq, err := req.toOllama()
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error(), "invalid_request")
		return
	}

	turn := s.planTools(r, &req, &ollamaReq)

	if req.Stream {
		s.streamChat(w, r, req, ollamaReq, turn)
		return
	}
	s.bufferChat(w, r, ollamaReq, turn)
}

// toolPlan is which tools a request ended up with: the client's own, which
// are handed back to it when called, and whether the gateway offered its
// web search, which it runs itself.
type toolPlan struct {
	client map[string]bool
	search bool
	// dropped reports client tools withheld from a model that cannot call
	// them, so the client can say so instead of waiting for calls.
	dropped bool
}

// planTools settles the request's tools. tool_choice "none" withholds every
// tool. The client's tools reach only a model that advertises tool support —
// one without it is rejected by Ollama and talks the calls as prose on
// llama.cpp. Web search is added when the gateway has a provider, the model
// can call tools, and the client did not turn it off.
func (s *Server) planTools(r *http.Request, req *chatCompletionRequest, ollamaReq *ollama.ChatRequest) toolPlan {
	var plan toolPlan
	if req.toolsRefused() {
		ollamaReq.Tools = nil
		return plan
	}
	if len(ollamaReq.Tools) > 0 {
		if !s.modelSupportsTools(r.Context(), ollamaReq.Model) {
			ollamaReq.Tools = nil
			plan.dropped = true
		} else {
			plan.client = map[string]bool{}
			for _, t := range ollamaReq.Tools {
				plan.client[t.Function.Name] = true
			}
		}
	}
	if req.WebSearch != nil && !*req.WebSearch {
		return plan
	}
	if plan.client[searchToolName] {
		return plan // the client brought its own; it runs that one itself
	}
	before := len(ollamaReq.Tools)
	s.prepareTools(r.Context(), ollamaReq)
	plan.search = len(ollamaReq.Tools) > before
	return plan
}

// forClient reports whether a call is the client's to run: any call but
// the gateway's own search, once the client has brought tools of its own.
func (p toolPlan) forClient(call ollama.ToolCall) bool {
	if p.client == nil {
		return false
	}
	return !(p.search && call.Function.Name == searchToolName)
}

// bufferChat collects the whole reply and returns it as one JSON document.
func (s *Server) bufferChat(w http.ResponseWriter, r *http.Request, req ollama.ChatRequest, plan toolPlan) {
	var body strings.Builder
	var final ollama.Chunk
	var handBack []ollama.ToolCall

	// Tool rounds run to completion before anything is returned. The first
	// generation that produces prose is the answer: the streaming path cannot
	// take back tokens it has already sent, so buffering must stop at the same
	// point or the two paths would return different replies to the same request.
	for round := 0; ; round++ {
		lastRound := round >= s.maxRounds()
		if lastRound {
			// Withhold the tools so the model has no choice but to answer.
			req.Tools = nil
		}

		var calls []ollama.ToolCall

		err := s.opts.Backend.Chat(r.Context(), req, func(ch ollama.Chunk) error {
			for _, call := range ch.ToolCalls {
				if plan.forClient(call) {
					handBack = append(handBack, call)
				} else {
					calls = append(calls, call)
				}
			}
			body.WriteString(ch.Content)
			if ch.Done {
				final = ch
			}
			return nil
		})
		if err != nil {
			s.writeUpstreamError(w, r, err)
			return
		}

		if len(handBack) > 0 || len(calls) == 0 || body.Len() > 0 || lastRound {
			break
		}
		s.resolveToolCalls(r.Context(), &req, calls)
	}

	msg := responseMsg{Role: "assistant", Content: body.String()}
	reason := finishReason(final.Reason)
	if len(handBack) > 0 {
		for _, call := range handBack {
			msg.ToolCalls = append(msg.ToolCalls, toWire(call))
		}
		reason = "tool_calls"
	}
	writeJSON(w, http.StatusOK, completionResponse{
		ID:      newCompletionID(),
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   req.Model,
		Choices: []completionChoice{{Index: 0, Message: msg, FinishReason: reason}},
		Usage:   usageFrom(final.Stats),
	})
}

// streamChat relays the reply as server-sent events.
//
// Headers are withheld until the first token arrives. That matters: once a 200
// and the SSE content type are on the wire the status can never be corrected,
// so an immediate failure — an unknown model, a daemon that is down — would
// have to be reported as a 200 containing an error. Deferring the header lets
// those cases return a truthful HTTP status instead.
func (s *Server) streamChat(w http.ResponseWriter, r *http.Request, req chatCompletionRequest, ollamaReq ollama.ChatRequest, plan toolPlan) {
	ctrl := http.NewResponseController(w)
	id := newCompletionID()
	created := time.Now().Unix()
	started := false
	var final ollama.Chunk

	emit := func(payload any) error {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
			return err
		}
		// Without an explicit flush the reply arrives in one lump when the
		// buffer fills, which defeats the point of streaming.
		return ctrl.Flush()
	}

	begin := func() error {
		h := w.Header()
		h.Set("Content-Type", "text/event-stream")
		h.Set("Cache-Control", "no-cache")
		h.Set("Connection", "keep-alive")
		// Tell nginx and friends not to buffer the stream.
		h.Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		started = true

		// OpenAI's first chunk announces the role and carries no content.
		if err := emit(chunkResponse{
			ID: id, Object: "chat.completion.chunk", Created: created, Model: ollamaReq.Model,
			Choices: []chunkChoice{{Index: 0, Delta: responseMsg{Role: "assistant"}}},
		}); err != nil {
			return err
		}
		if plan.dropped {
			return emit(chunkResponse{
				ID: id, Object: "chat.completion.chunk", Created: created, Model: ollamaReq.Model,
				Choices: []chunkChoice{},
				Alpaca:  &alpacaEvent{Event: "tools_unsupported", Detail: ollamaReq.Model},
			})
		}
		return nil
	}

	// notify reports a tool round to the client. The frame carries no choices,
	// so an ordinary OpenAI client iterates an empty list and moves on, while
	// alpaca's own client can surface it as a status line.
	notify := func(event, detail string) {
		_ = emit(chunkResponse{
			ID: id, Object: "chat.completion.chunk", Created: created, Model: ollamaReq.Model,
			Choices: []chunkChoice{},
			Alpaca:  &alpacaEvent{Event: event, Detail: detail},
		})
	}

	var err error
	var handBack []ollama.ToolCall
	for round := 0; ; round++ {
		lastRound := round >= s.maxRounds()
		if lastRound {
			ollamaReq.Tools = nil
		}

		var calls []ollama.ToolCall
		producedContent := false

		err = s.opts.Backend.Chat(r.Context(), ollamaReq, func(ch ollama.Chunk) error {
			// A tool call normally arrives complete in its own frame with no
			// prose. Collecting it without starting the stream is what lets a
			// search happen invisibly before the first token of the real answer.
			// Deliberately no early return: a frame that carries prose alongside
			// the call falls through so the prose is streamed rather than lost —
			// and prose ends the tool loop below, exactly as it does when it
			// arrives in a frame of its own.
			// The client's calls are its to run, prose or no prose before
			// them; they are handed back when the reply ends.
			for _, call := range ch.ToolCalls {
				switch {
				case plan.forClient(call):
					handBack = append(handBack, call)
				case !producedContent && !lastRound:
					calls = append(calls, call)
				}
			}
			if ch.Done {
				final = ch
				return nil
			}
			if ch.Content == "" {
				return nil
			}
			producedContent = true
			if !started {
				if err := begin(); err != nil {
					return err
				}
			}
			return emit(chunkResponse{
				ID: id, Object: "chat.completion.chunk", Created: created, Model: ollamaReq.Model,
				Choices: []chunkChoice{{Index: 0, Delta: responseMsg{Content: ch.Content}}},
			})
		})
		if err != nil {
			break
		}

		if len(handBack) > 0 || len(calls) == 0 || producedContent || lastRound {
			break
		}

		// Committing to the stream here is deliberate: the request is clearly
		// valid and the model is working, so the status is worth more than
		// keeping the option of a non-200 status open.
		if !started {
			if err = begin(); err != nil {
				break
			}
		}
		for _, round := range s.resolveToolCalls(r.Context(), &ollamaReq, calls) {
			switch {
			case round.Err != nil:
				notify("search_failed", round.Err.Error())
			default:
				notify("search", fmt.Sprintf("%s — %d results", round.Query, round.Results))
			}
		}
	}

	if err != nil {
		if !started {
			// Nothing has been committed yet, so a real status code is possible.
			s.writeUpstreamError(w, r, err)
			return
		}
		if s.clientGone(r) {
			// Nobody is listening for an error frame or a terminator.
			return
		}
		// Mid-stream failure. The client already has a 200, so the only honest
		// signal left is an error event before closing the stream.
		s.log.Warn("chat stream failed after it began", "error", err)
		_ = emit(errorBody{Error: errorDetail{
			Message: err.Error(), Type: "api_error", Code: "stream_interrupted",
		}})
		fmt.Fprint(w, "data: [DONE]\n\n")
		_ = ctrl.Flush()
		return
	}

	if !started {
		// A reply with no tokens at all still needs a well-formed stream.
		if err := begin(); err != nil {
			return
		}
	}

	reason := finishReason(final.Reason)
	if len(handBack) > 0 {
		delta := responseMsg{}
		for i, call := range handBack {
			wire := toWire(call)
			wire.Index = &i
			delta.ToolCalls = append(delta.ToolCalls, wire)
		}
		_ = emit(chunkResponse{
			ID: id, Object: "chat.completion.chunk", Created: created, Model: ollamaReq.Model,
			Choices: []chunkChoice{{Index: 0, Delta: delta}},
		})
		reason = "tool_calls"
	}
	stop := chunkResponse{
		ID: id, Object: "chat.completion.chunk", Created: created, Model: ollamaReq.Model,
		Choices: []chunkChoice{{Index: 0, Delta: responseMsg{}, FinishReason: &reason}},
	}
	// OpenAI only reports usage on a stream when the client opts in.
	if req.StreamOptions != nil && req.StreamOptions.IncludeUsage {
		stop.Usage = usageFrom(final.Stats)
	}
	_ = emit(stop)

	fmt.Fprint(w, "data: [DONE]\n\n")
	_ = ctrl.Flush()
}

func (s *Server) handleListModels(w http.ResponseWriter, r *http.Request) {
	models, err := s.opts.Backend.Models(r.Context())
	if err != nil {
		s.writeUpstreamError(w, r, err)
		return
	}
	PromoteDefault(models, s.opts.DefaultModel)

	type modelObject struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Created int64  `json:"created"`
		OwnedBy string `json:"owned_by"`
		// Beyond the OpenAI fields, pass through what the picker wants to show.
		Size          int64  `json:"size,omitempty"`
		ParameterSize string `json:"parameter_size,omitempty"`
		Quantization  string `json:"quantization,omitempty"`
		Family        string `json:"family,omitempty"`
	}

	data := make([]modelObject, 0, len(models))
	for _, m := range models {
		data = append(data, modelObject{
			ID:            m.Name,
			Object:        "model",
			Created:       m.ModifiedAt.Unix(),
			OwnedBy:       s.opts.Backend.Name(),
			Size:          m.Size,
			ParameterSize: m.Details.ParameterSize,
			Quantization:  m.Details.Quantization,
			Family:        m.Details.Family,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

// PromoteDefault moves the configured default model to the front of the
// list, leaving the daemon's order otherwise intact. Exact name first; then a
// prefix match, so `--model gpt-oss` finds gpt-oss:20b. A default the daemon
// no longer has changes nothing — a stale config must not invent a model.
// Exported because the serve banner leads with the same model this promotes.
func PromoteDefault(models []ollama.Model, def string) {
	if def == "" || len(models) == 0 {
		return
	}
	at := -1
	for i, m := range models {
		if m.Name == def {
			at = i
			break
		}
		if at < 0 && strings.HasPrefix(m.Name, def) {
			at = i
		}
	}
	if at <= 0 {
		return
	}
	promoted := models[at]
	copy(models[1:at+1], models[:at])
	models[0] = promoted
}

func (s *Server) handleEmbeddings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Model string     `json:"model"`
		Input stringList `json:"input"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Model) == "" {
		writeError(w, http.StatusBadRequest, "`model` is required", "invalid_request")
		return
	}
	if len(req.Input) == 0 {
		writeError(w, http.StatusBadRequest, "`input` is required", "invalid_request")
		return
	}

	vectors, err := s.opts.Backend.Embed(r.Context(), req.Model, req.Input)
	if err != nil {
		s.writeUpstreamError(w, r, err)
		return
	}

	type embeddingObject struct {
		Object    string    `json:"object"`
		Index     int       `json:"index"`
		Embedding []float64 `json:"embedding"`
	}
	data := make([]embeddingObject, 0, len(vectors))
	for i, v := range vectors {
		data = append(data, embeddingObject{Object: "embedding", Index: i, Embedding: v})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list",
		"model":  req.Model,
		"data":   data,
	})
}

// decodeBody reads and validates a JSON request body, reporting failures to the
// client. It returns false when the caller should stop.
func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
	dec := json.NewDecoder(r.Body)

	if err := dec.Decode(v); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge,
				fmt.Sprintf("request body exceeds %d MB", maxRequestBytes>>20), "payload_too_large")
			return false
		}
		writeError(w, http.StatusBadRequest, "could not parse request body: "+err.Error(), "invalid_json")
		return false
	}
	// A second JSON document after the first is a malformed request; reading
	// only the first and silently discarding the rest would mask client bugs.
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest,
			"request body contains data after the JSON document", "invalid_json")
		return false
	}
	return true
}

// clientGone reports whether the requester hung up or cancelled, noting it at
// debug level.
//
// Cancelling the request context is how a client stops a generation — esc in
// alpaca's own TUI does exactly that — and the upstream call then fails with
// that context's error. That is the client's decision, not a backend failure:
// it does not belong in the log as an error, and there is nobody left to read
// an error body.
func (s *Server) clientGone(r *http.Request) bool {
	if r.Context().Err() == nil {
		return false
	}
	s.log.Debug("client went away", "path", r.URL.Path)
	return true
}

// writeUpstreamError translates a backend failure into a client-facing one,
// preserving a 404 for an unknown model so clients can react to it
// specifically. A failure that is only the client hanging up is not reported
// at all.
func (s *Server) writeUpstreamError(w http.ResponseWriter, r *http.Request, err error) {
	if s.clientGone(r) {
		return
	}
	code := "engine"
	if s.opts.Backend.Name() == "ollama" {
		code = "ollama"
	}
	var coded statusCoder
	if errors.As(err, &coded) {
		status := coded.StatusCode()
		if status < 400 || status > 599 {
			status = http.StatusBadGateway
		}
		writeError(w, status, coded.ClientMessage(), code+"_error")
		return
	}
	s.log.Error("backend call failed", "backend", s.opts.Backend.Name(), "error", err)
	if code == "ollama" {
		writeError(w, http.StatusBadGateway,
			"could not reach the ollama daemon: "+err.Error(), "ollama_unreachable")
		return
	}
	writeError(w, http.StatusBadGateway, err.Error(), "engine_failed")
}
