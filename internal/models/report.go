package models

import (
	"github.com/justin06lee/alpaca/internal/gguf"
)

// Report describes an installed model in full: what the store knows, what
// its GGUF header says, and how the engine starts it.
type Report struct {
	Model *Model `json:"model"`
	// Path is the weights file the engine loads.
	Path           string            `json:"path"`
	ParameterCount uint64            `json:"parameter_count,omitempty"`
	Blocks         int               `json:"blocks,omitempty"`
	TensorCount    int               `json:"tensor_count,omitempty"`
	Tensors        []gguf.TensorType `json:"tensors,omitempty"`
	Metadata       []gguf.KV         `json:"metadata,omitempty"`
	ChatTemplate   string            `json:"chat_template,omitempty"`
	// Command is the llama-server command line the engine would run it
	// with, its settings applied; Loaded says whether it is running now.
	Command []string `json:"command,omitempty"`
	Loaded  bool     `json:"loaded"`
}

// Inspect reads an installed model's header in full.
func (s *Store) Inspect(name string) (*Report, error) {
	m, err := s.Get(name)
	if err != nil {
		return nil, err
	}
	r := &Report{Model: m, Path: m.Path()}
	info, detail, err := gguf.InspectFile(m.Path())
	if err != nil {
		return nil, err
	}
	r.ParameterCount = info.ParameterCount
	r.ChatTemplate = info.ChatTemplate
	r.Blocks, r.TensorCount = detail.Blocks, detail.TensorCount
	r.Tensors, r.Metadata = detail.Tensors, detail.Metadata
	return r, nil
}
