package client

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/justin06lee/alpaca/internal/config"
	"github.com/justin06lee/alpaca/internal/ollama"
	"github.com/justin06lee/alpaca/internal/server"
)

// LocalOptions configures an in-process gateway in front of a local Ollama
// daemon.
//
// The chat client speaks the gateway's OpenAI API, not Ollama's native one.
// Standing that gateway up inside the process — bound to a loopback port that
// dies with it — is what lets `alpaca chat --local` reuse streaming, model
// listing, and the rest of the gateway without publishing anything or minting
// a connect string.
type LocalOptions struct {
	// OllamaURL is the daemon address. Empty means the default localhost port.
	OllamaURL string
	// Model, when set, is listed first in /v1/models, which is what a fresh
	// chat adopts when the session has no model yet.
	Model string
	// Version is reported by /api/info.
	Version string
	// Profile is the persisted local profile, so model choices keep landing
	// on the same entry. Its API key is ignored: the gateway mints an
	// ephemeral one for this process and never writes it back, because the
	// key would be useless the moment the process exits.
	Profile *config.Profile
}

// ProbeOllama reports the daemon's version and installed models.
//
// A refused connection fails immediately. The context is what bounds a daemon
// that accepts and then stalls.
func ProbeOllama(ctx context.Context, base string) (version string, models []ollama.Model, err error) {
	daemon, err := ollama.New(base)
	if err != nil {
		return "", nil, err
	}
	version, err = daemon.Version(ctx)
	if err != nil {
		return "", nil, UnreachableOllama(daemon.BaseURL(), err)
	}
	models, err = daemon.Models(ctx)
	if err != nil {
		return version, nil, fmt.Errorf("connected to ollama but could not list models: %w", err)
	}
	return version, models, nil
}

// UnreachableOllama is the guidance for a daemon at baseURL that did not
// answer, with err as the reason. It lives here so everything that checks for
// the daemon, `alpaca serve` included, says the same thing.
func UnreachableOllama(baseURL string, err error) error {
	return fmt.Errorf("cannot reach ollama at %s.\n"+
		"  Start it with `ollama serve`, or point alpaca elsewhere with --ollama URL.\n"+
		"  (%v)", baseURL, err)
}

// NewLocal starts an in-process gateway pointed at a local Ollama daemon and
// returns a client already connected to it.
//
// The stop function shuts the gateway down. It is safe to call more than once.
// On failure stop is nil: nothing was left running.
func NewLocal(ctx context.Context, opts LocalOptions) (*Client, func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	daemon, err := ollama.New(opts.OllamaURL)
	if err != nil {
		return nil, nil, err
	}
	// A version check is enough to know the daemon is there. Callers have
	// already run ProbeOllama to report on it; fetching the whole model list
	// again here only to discard it would delay every local start.
	if _, err := daemon.Version(ctx); err != nil {
		return nil, nil, UnreachableOllama(daemon.BaseURL(), err)
	}
	key, err := config.NewAPIKey()
	if err != nil {
		return nil, nil, err
	}

	// Copy the profile before stamping the ephemeral key onto it. The caller
	// keeps the saved entry, and that entry must not grow a key that only
	// this process will ever accept.
	base := opts.Profile
	if base == nil {
		base = &config.Profile{ID: "local", Name: "local", Local: true}
	}
	session := *base
	session.APIKey = key
	if session.Name == "" {
		session.Name = "local"
	}
	if session.ID == "" {
		session.ID = "local"
	}
	session.Local = true

	gateway := server.New(server.Options{
		Ollama:       daemon,
		APIKey:       key,
		ID:           session.ID,
		Name:         session.Name,
		DefaultModel: opts.Model,
		Version:      opts.Version,
		// The TUI is the user interface. Gateway logs would paint over it,
		// and a failed request already comes back as the reply the client shows.
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, nil, fmt.Errorf("start local gateway: %w", err)
	}
	httpSrv := gateway.NewHTTPServer()
	// Nothing is waiting on this goroutine. The next request the client makes
	// surfaces a failure, and a shutdown is not one.
	go func() { _ = httpSrv.Serve(ln) }()

	var once sync.Once
	stop := func() {
		once.Do(func() {
			shutCtx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_ = httpSrv.Shutdown(shutCtx)
		})
	}

	c, err := newClient(&session, Route{
		Endpoint: ln.Addr().String(),
		Source:   SourceLocal,
	})
	if err != nil {
		stop()
		return nil, nil, err
	}

	// Serve starts on another goroutine, so the first probe can lose the race
	// with Accept. A short retry covers that without hiding a gateway that
	// genuinely failed to come up.
	start := time.Now()
	var readyErr error
	for attempt := 0; attempt < 25; attempt++ {
		probeCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
		_, readyErr = c.Info(probeCtx)
		cancel()
		if readyErr == nil {
			c.route.Latency = time.Since(start)
			return c, stop, nil
		}
		if ctx.Err() != nil {
			stop()
			return nil, nil, ctx.Err()
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	return nil, nil, fmt.Errorf("local gateway did not come up: %w", readyErr)
}
