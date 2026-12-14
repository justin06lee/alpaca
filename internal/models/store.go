// Package models keeps the GGUF weights alpaca runs, and installs them from
// wherever they are: Ollama's store on this machine, Ollama's registry,
// Hugging Face, any URL, or a file on disk.
//
// Each model is a directory under the store holding its weights and a
// model.json describing them. Weights already on this machine — Ollama's, or
// a file the user points at — are hard-linked rather than copied where the
// filesystem allows, so importing an 8 GB model costs no disk space and
// survives the original being deleted.
package models

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/justin06lee/alpaca/internal/atomicfile"
	"github.com/justin06lee/alpaca/internal/config"
)

// Kind is what a model is for.
type Kind string

const (
	KindChat      Kind = "chat"
	KindEmbedding Kind = "embedding"
)

// Params are generation defaults that came with the model, applied when a
// request does not set its own.
type Params struct {
	Temperature *float64 `json:"temperature,omitempty"`
	TopK        *int     `json:"top_k,omitempty"`
	TopP        *float64 `json:"top_p,omitempty"`
	Stop        []string `json:"stop,omitempty"`
	// System is a system prompt the publisher shipped with the model, used
	// when a conversation brings none of its own.
	System string `json:"system,omitempty"`
}

// Model is one installed model.
type Model struct {
	Name   string `json:"name"`
	Source string `json:"source"`
	// Files are the weights in load order; a model sharded across several
	// files lists every shard, and the engine is handed the first.
	Files []string `json:"files"`
	// Projector is the vision encoder for a multimodal model, if any.
	Projector string `json:"projector,omitempty"`
	Size      int64  `json:"size"`
	// Digest is "sha256:<hex>" of the first weights file, when the source
	// published one.
	Digest        string    `json:"digest,omitempty"`
	Kind          Kind      `json:"kind"`
	Architecture  string    `json:"architecture,omitempty"`
	ParameterSize string    `json:"parameter_size,omitempty"`
	Quantization  string    `json:"quantization,omitempty"`
	ContextLength int       `json:"context_length,omitempty"`
	Tools         bool      `json:"tools,omitempty"`
	Params        Params    `json:"params"`
	Linked        bool      `json:"linked,omitempty"`
	InstalledAt   time.Time `json:"installed_at"`

	dir string
}

// Path is the weights file to load.
func (m *Model) Path() string { return filepath.Join(m.dir, m.Files[0]) }

// ProjectorPath is the vision encoder's file, or "" when there is none.
func (m *Model) ProjectorPath() string {
	if m.Projector == "" {
		return ""
	}
	return filepath.Join(m.dir, m.Projector)
}

// Dir is the model's directory.
func (m *Model) Dir() string { return m.dir }

// ErrNotFound is returned for a model that is not installed.
var ErrNotFound = errors.New("model not installed")

// NotFoundError names the model that was asked for.
type NotFoundError struct{ Name string }

func (e *NotFoundError) Error() string {
	return fmt.Sprintf("model %q is not installed — run `alpaca install %s`", e.Name, e.Name)
}

func (e *NotFoundError) Unwrap() error { return ErrNotFound }

const (
	metaFile    = "model.json"
	incomingDir = ".incoming"
	locksDir    = ".locks"
	trashDir    = ".trash"
	dirPerm     = 0o700
)

// Store is a directory of installed models.
type Store struct {
	dir string
}

// DefaultDir is where models live: $ALPACA_MODELS, or "models" inside
// alpaca's config directory.
func DefaultDir() (string, error) {
	if custom := os.Getenv("ALPACA_MODELS"); custom != "" {
		return custom, os.MkdirAll(custom, dirPerm)
	}
	return config.Subdir("models")
}

// Open returns the store at dir, creating it if needed.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return nil, fmt.Errorf("create model store: %w", err)
	}
	return &Store{dir: dir}, nil
}

// OpenDefault opens the store at DefaultDir.
func OpenDefault() (*Store, error) {
	dir, err := DefaultDir()
	if err != nil {
		return nil, err
	}
	return Open(dir)
}

// Dir is the store's root directory.
func (s *Store) Dir() string { return s.dir }

// List returns every installed model, most recently installed first. A
// directory without a readable model.json — an install that never finished,
// or something a person put there — is skipped rather than failing the list.
func (s *Store) List() ([]*Model, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, fmt.Errorf("read model store: %w", err)
	}
	var out []*Model
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		m, err := readMeta(filepath.Join(s.dir, e.Name()))
		if err != nil {
			continue
		}
		out = append(out, m)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].InstalledAt.Equal(out[j].InstalledAt) {
			return out[i].InstalledAt.After(out[j].InstalledAt)
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// Get finds an installed model by name. "llama3.2" finds "llama3.2:latest",
// as it would in Ollama, and case is ignored when nothing matches exactly.
func (s *Store) Get(name string) (*Model, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, &NotFoundError{Name: name}
	}
	if m, err := readMeta(filepath.Join(s.dir, slug(name))); err == nil && m.Name == name {
		return m, nil
	}
	all, err := s.List()
	if err != nil {
		return nil, err
	}
	candidates := []string{name}
	if !strings.Contains(name[strings.LastIndex(name, "/")+1:], ":") {
		candidates = append(candidates, name+":"+defaultTag)
	}
	for _, want := range candidates {
		for _, m := range all {
			if m.Name == want {
				return m, nil
			}
		}
	}
	for _, want := range candidates {
		for _, m := range all {
			if strings.EqualFold(m.Name, want) {
				return m, nil
			}
		}
	}
	return nil, &NotFoundError{Name: name}
}

// Remove deletes an installed model. Weights that were linked from Ollama's
// store stay there: only alpaca's link goes.
func (s *Store) Remove(name string) (*Model, error) {
	m, err := s.Get(name)
	if err != nil {
		return nil, err
	}
	unlock, err := s.lock(m.Name)
	if err != nil {
		return nil, err
	}
	defer unlock()
	// Moving the directory aside first makes the removal look atomic to a
	// concurrent List: the model is either there, whole, or gone.
	trash := filepath.Join(s.dir, trashDir)
	if err := os.MkdirAll(trash, dirPerm); err != nil {
		return nil, err
	}
	aside := filepath.Join(trash, fmt.Sprintf("%s-%d", filepath.Base(m.dir), time.Now().UnixNano()))
	if err := os.Rename(m.dir, aside); err != nil {
		return nil, fmt.Errorf("remove %s: %w", m.Name, err)
	}
	if err := os.RemoveAll(aside); err != nil {
		return m, fmt.Errorf("removed %s, but could not delete its files in %s: %w", m.Name, aside, err)
	}
	return m, nil
}

func (s *Store) lock(name string) (func(), error) {
	return config.LockFile(filepath.Join(s.dir, locksDir, slug(name)+".lock"))
}

func readMeta(dir string) (*Model, error) {
	data, err := os.ReadFile(filepath.Join(dir, metaFile))
	if err != nil {
		return nil, err
	}
	var m Model
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse %s: %w", filepath.Join(dir, metaFile), err)
	}
	if m.Name == "" || len(m.Files) == 0 {
		return nil, fmt.Errorf("%s is incomplete", filepath.Join(dir, metaFile))
	}
	for _, f := range append(append([]string{}, m.Files...), m.Projector) {
		if f != "" && (filepath.Base(f) != f || f == "." || f == "..") {
			return nil, fmt.Errorf("%s names a file outside its directory", filepath.Join(dir, metaFile))
		}
	}
	m.dir = dir
	return &m, nil
}

func writeMeta(dir string, m *Model) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(dir, metaFile), append(data, '\n'), 0o600)
}

// slug is the directory name for a model: readable, filesystem-safe, and
// made unique by a short hash of the exact name, since "a/b:c" and "a_b_c"
// would otherwise land in the same place.
func slug(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	s := strings.Trim(b.String(), "._")
	if len(s) > 80 {
		s = s[:80]
	}
	sum := sha256.Sum256([]byte(name))
	return s + "-" + hex.EncodeToString(sum[:4])
}

// fileExists reports a regular file (or a link to one) at path.
func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// isNotExist is errors.Is(err, fs.ErrNotExist), named for readability.
func isNotExist(err error) bool { return errors.Is(err, fs.ErrNotExist) }
