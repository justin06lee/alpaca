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
	"github.com/justin06lee/alpaca/internal/models"
	"github.com/justin06lee/alpaca/internal/ollama"
	"github.com/justin06lee/alpaca/internal/search"
	"github.com/justin06lee/alpaca/internal/server"
)

// LocalOptions configures an in-process gateway in front of the models on
// this machine.
//
// The chat client speaks the gateway's OpenAI API, not a backend's native
// one. Standing that gateway up inside the process — bound to a loopback port
// that dies with it — is what lets `alpaca chat --local` reuse streaming,
// model listing, installs and the rest of the gateway without publishing
// anything or minting a connect string.
type LocalOptions struct {
	// Backend runs the models: alpaca's engine, or an Ollama daemon.
	Backend server.Backend
	// Close, when set, runs after the gateway shuts down. The engine uses it
	// to stop the llama-server processes it started.
	Close func()
	// Model, when set, is listed first in /v1/models, which is what a fresh
	// chat adopts when the session has no model yet.
	Model string
	// Version is reported by /api/info.
	Version string
	// Search and SearchInstaller give the gateway web search, or the means
	// to install it (see server.Options).
	Search          search.Provider
	SearchInstaller func(ctx context.Context, progress func(models.Progress)) (search.Provider, error)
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

// NewLocal starts an in-process gateway in front of opts.Backend and returns
// a client already connected to it.
//
// The stop function shuts the gateway down, then runs opts.Close. It is safe
// to call more than once. On failure stop is nil and opts.Close has already
// run: nothing was left running.
func NewLocal(ctx context.Context, opts LocalOptions) (c *Client, stop func(), err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.Backend == nil {
		return nil, nil, fmt.Errorf("no backend to run models with")
	}
	closeBackend := func() {
		if opts.Close != nil {
			opts.Close()
		}
	}
	defer func() {
		if err != nil {
			closeBackend()
		}
	}()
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
		Backend:         opts.Backend,
		APIKey:          key,
		ID:              session.ID,
		Name:            session.Name,
		DefaultModel:    opts.Model,
		Version:         opts.Version,
		Search:          opts.Search,
		SearchInstaller: opts.SearchInstaller,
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
	stopGateway := func() {
		once.Do(func() {
			shutCtx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_ = httpSrv.Shutdown(shutCtx)
		})
	}
	// On failure the deferred close above handles the backend; only the
	// gateway is this function's to stop.
	stop = stopGateway

	c, err = newClient(&session, Route{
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
			var closeOnce sync.Once
			return c, func() {
				stopGateway()
				closeOnce.Do(closeBackend)
			}, nil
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
