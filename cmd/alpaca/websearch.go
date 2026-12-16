package main

import (
	"context"
	"sync"
	"time"

	"github.com/justin06lee/alpaca/internal/models"
	"github.com/justin06lee/alpaca/internal/search"
	"github.com/justin06lee/alpaca/internal/searxng"
)

// ownSearch is alpaca's own SearXNG, for a gateway in this process: in
// service when it is installed, installable on a client's request when not.
// The instance it starts lives until close.
type ownSearch struct {
	mu       sync.Mutex
	provider *searxng.Provider
}

// current is the provider when web search is installed, or nil.
func (o *ownSearch) current() search.Provider {
	if !searxng.Installed() {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.provider == nil {
		p, err := searxng.NewProvider()
		if err != nil {
			return nil
		}
		o.provider = p
	}
	// Repeat queries within a conversation are common, and every one
	// saved is one fewer round trip out of the network.
	return search.NewCached(o.provider, 10*time.Minute, 128)
}

// install installs web search and returns the provider for it.
func (o *ownSearch) install(ctx context.Context, progress func(models.Progress)) (search.Provider, error) {
	if err := searxng.Install(ctx, "alpaca/"+buildVersion(), progress); err != nil {
		return nil, err
	}
	if p := o.current(); p != nil {
		return p, nil
	}
	_, err := searxng.NewProvider()
	return nil, err
}

// close stops the instance, if one was started.
func (o *ownSearch) close() {
	o.mu.Lock()
	p := o.provider
	o.mu.Unlock()
	if p != nil {
		p.Close()
	}
}

// searchInstaller installs web search for a gateway (server.Options).
type searchInstaller = func(context.Context, func(models.Progress)) (search.Provider, error)
