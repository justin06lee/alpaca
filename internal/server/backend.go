package server

import (
	"context"

	"github.com/justin06lee/alpaca/internal/models"
	"github.com/justin06lee/alpaca/internal/ollama"
)

// Backend is what runs the models: alpaca's own engine, or an Ollama daemon.
// Requests and replies use the Ollama client's types, which already carry
// everything the gateway needs from either.
type Backend interface {
	// Name identifies the backend: "llama.cpp" or "ollama".
	Name() string
	// Location says where it is — an engine binary, a daemon URL — for
	// diagnostics.
	Location() string
	Version(ctx context.Context) (string, error)
	Models(ctx context.Context) ([]ollama.Model, error)
	Capabilities(ctx context.Context, model string) ([]string, error)
	Chat(ctx context.Context, req ollama.ChatRequest, onChunk func(ollama.Chunk) error) error
	Embed(ctx context.Context, model string, input []string) ([][]float64, error)
}

// Installer is implemented by a backend that manages its own models, which
// lets clients install and remove them through the gateway.
type Installer interface {
	// Install fetches the model ref names. allowFiles permits a path on the
	// server's own disk as the source.
	Install(ctx context.Context, ref string, allowFiles bool, progress func(models.Progress)) (*models.Model, error)
	Remove(ctx context.Context, name string) error
}

// statusCoder is a backend failure that knows the HTTP status it deserves
// and what the client should be told.
type statusCoder interface {
	error
	StatusCode() int
	ClientMessage() string
}
