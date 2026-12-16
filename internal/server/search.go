package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/justin06lee/alpaca/internal/models"
	"github.com/justin06lee/alpaca/internal/ollama"
	"github.com/justin06lee/alpaca/internal/search"
)

// searchToolName is the function the model calls to look something up.
const searchToolName = "web_search"

// searchTimeout bounds a single lookup. A metasearch instance fanning out to
// several engines is the slow part, and a hung search must not hold a chat
// turn open indefinitely.
const searchTimeout = 25 * time.Second

// searchProvider is the web search in service, or nil.
func (s *Server) searchProvider() search.Provider {
	s.searchMu.RLock()
	defer s.searchMu.RUnlock()
	return s.search
}

// searchEnabled reports whether the gateway can run web searches.
func (s *Server) searchEnabled() bool { return s.searchProvider() != nil }

// searchTool is the declaration handed to the model.
//
// A caveat measured rather than assumed: on llama3.2:3b the decision to call
// this tool is close to a coin flip for anything borderline. Running the same
// four prompts twice against two quite different descriptions — one broad, one
// with an explicit list of things not to search for — scored identically, and
// individual prompts flipped between repeats of the same description. Sampling
// noise dominates, so the wording below is written to read clearly rather than
// tuned against a benchmark it cannot actually move.
//
// The practical consequence is that automatic search is a convenience, not a
// guarantee. The /search command and POST /api/search exist because they always
// run, and larger tool-tuned models make far better use of this declaration.
func searchTool() ollama.Tool {
	return ollama.Tool{
		Type: "function",
		Function: ollama.ToolFunction{
			Name: searchToolName,
			Description: "Look something up on the public web. " +
				"Use it when the question concerns recent events or current data, when it names a " +
				"specific product, library, version, person, or organisation whose details you are " +
				"not certain of, or when the user asks you to search. " +
				"Do not use it for arithmetic, definitions, translation, writing or explaining code, " +
				"or general knowledge you already have \u2014 answer those directly.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{
						"type":        "string",
						"description": "The search query, phrased as you would type it into a search engine.",
					},
				},
				"required": []string{"query"},
			},
		},
	}
}

// toolRound is what happened during one pass of the tool loop.
type toolRound struct {
	Query   string
	Results int
	Err     error
}

// runSearchCall executes one tool call and returns the text fed back to the
// model, along with a summary for the client's status line.
func (s *Server) runSearchCall(ctx context.Context, call ollama.ToolCall) (string, toolRound) {
	if call.Function.Name != searchToolName {
		// The model invented a tool. Say so plainly rather than failing the
		// turn: it usually recovers and answers directly.
		return fmt.Sprintf("There is no tool named %q. Answer using what you already know.",
			call.Function.Name), toolRound{Err: fmt.Errorf("unknown tool %q", call.Function.Name)}
	}

	if !s.searchEnabled() {
		// The tool is only offered when there is a provider, but nothing stops
		// a model or daemon from emitting the call anyway — and calling a nil
		// provider would panic mid-turn.
		return "Web search is not available on this server. Answer from what you know.",
			toolRound{Err: errors.New("web search is not enabled on this server")}
	}

	query, ok := call.Function.StringArg("query")
	query = strings.TrimSpace(query)
	if !ok || query == "" {
		return "The web_search tool needs a non-empty `query` string.",
			toolRound{Err: fmt.Errorf("tool call had no query")}
	}

	limit := s.opts.SearchResults
	if limit <= 0 {
		limit = defaultSearchResults
	}

	searchCtx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()

	results, err := s.searchProvider().Search(searchCtx, query, limit)
	if err != nil {
		// Judged on ctx, not searchCtx: a search that ran out its own timeout
		// is a real failure, one abandoned with the request is not.
		s.log.Log(ctx, levelUnlessGone(ctx, slog.LevelWarn),
			"web search failed", "query", query, "error", err)
		// The model gets a plain-language failure so it can fall back to its
		// own knowledge instead of stalling.
		return fmt.Sprintf("The web search for %q failed: %v. Answer from what you know, "+
				"and say that you could not check the web.", query, err),
			toolRound{Query: query, Err: err}
	}

	s.log.Debug("web search", "query", query, "results", len(results))
	return search.Format(query, results), toolRound{Query: query, Results: len(results)}
}

// resolveToolCalls runs every call the model made and appends the resulting
// conversation turns, so the next generation sees the answers.
func (s *Server) resolveToolCalls(ctx context.Context, req *ollama.ChatRequest, calls []ollama.ToolCall) []toolRound {
	// The assistant turn that asked for the tools has to be replayed, or the
	// tool replies below have nothing to attach to.
	req.Messages = append(req.Messages, ollama.Message{
		Role:      "assistant",
		ToolCalls: calls,
	})

	rounds := make([]toolRound, 0, len(calls))
	for _, call := range calls {
		content, round := s.runSearchCall(ctx, call)
		req.Messages = append(req.Messages, ollama.Message{
			Role:       "tool",
			Content:    content,
			ToolName:   call.Function.Name,
			ToolCallID: call.ID,
		})
		rounds = append(rounds, round)
	}
	return rounds
}

// prepareTools attaches the search tool when the gateway has a provider AND
// the target model advertises the "tools" capability. Attaching tools to a
// model that cannot use them makes Ollama reject the request outright ("does
// not support tools"); models that do support them but are too small to call
// reliably would otherwise emit the raw tool-call JSON as prose. Gating on the
// capability keeps both failure modes off the screen — an unsupported model
// simply answers directly instead.
func (s *Server) prepareTools(ctx context.Context, req *ollama.ChatRequest) {
	if !s.searchEnabled() {
		return
	}
	if !s.modelSupportsTools(ctx, req.Model) {
		return
	}
	req.Tools = append(req.Tools, searchTool())
}

// maxRounds is how many tool passes are allowed before the model is made to
// answer. Without a cap a model that keeps searching never produces a reply.
func (s *Server) maxRounds() int {
	if s.opts.SearchRounds > 0 {
		return s.opts.SearchRounds
	}
	return defaultSearchRounds
}

const (
	defaultSearchResults = 5
	defaultSearchRounds  = 3
	// maxSearchLimit caps what a client may request through /api/search. The
	// provider fans out one request regardless, but an unbounded limit turns
	// the response payload over to the client's imagination.
	maxSearchLimit = 25
)

// handleSearch exposes the search provider directly.
//
// The TUI's /search command uses this so a lookup is deterministic, rather
// than depending on a small model choosing to call the tool.
func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	if !s.searchEnabled() {
		writeError(w, http.StatusNotImplemented,
			"web search is not installed on this server — `alpaca install search` there, or /install search in the chat",
			"search_disabled")
		return
	}

	var req struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Query) == "" {
		writeError(w, http.StatusBadRequest, "`query` is required", "invalid_request")
		return
	}
	if req.Limit <= 0 {
		req.Limit = s.opts.SearchResults
	}
	if req.Limit <= 0 {
		req.Limit = defaultSearchResults
	}
	if req.Limit > maxSearchLimit {
		req.Limit = maxSearchLimit
	}

	ctx, cancel := context.WithTimeout(r.Context(), searchTimeout)
	defer cancel()

	provider := s.searchProvider()
	results, err := provider.Search(ctx, req.Query, req.Limit)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error(), "search_failed")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"query":    req.Query,
		"provider": provider.Name(),
		"results":  results,
	})
}

// handleSearchInstall installs web search on this machine and switches it on,
// streaming progress the way /api/pull does.
func (s *Server) handleSearchInstall(w http.ResponseWriter, r *http.Request) {
	if s.searchEnabled() {
		writeJSON(w, http.StatusOK, pullEvent{Progress: models.Progress{Status: "success", File: "web search is already on"}})
		return
	}
	if s.opts.SearchInstaller == nil {
		writeError(w, http.StatusNotImplemented,
			"this server cannot install web search itself; start it with --search searxng --search-url URL", "not_supported")
		return
	}
	ctrl := http.NewResponseController(w)
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	send := func(ev pullEvent) {
		_ = enc.Encode(ev)
		_ = ctrl.Flush()
	}
	provider, err := s.opts.SearchInstaller(r.Context(), func(p models.Progress) { send(pullEvent{Progress: p}) })
	if err != nil {
		if s.clientGone(r) {
			return
		}
		s.log.Warn("web search install failed", "error", err)
		send(pullEvent{Error: err.Error()})
		return
	}
	s.searchMu.Lock()
	s.search = provider
	s.searchMu.Unlock()
	s.log.Info("web search installed", "provider", provider.Name())
	send(pullEvent{Progress: models.Progress{Status: "success", File: provider.Name()}})
}
