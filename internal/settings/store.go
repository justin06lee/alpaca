package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/justin06lee/alpaca/internal/atomicfile"
	"github.com/justin06lee/alpaca/internal/config"
)

// File is what settings.json holds: values for every model, and for single
// models by name.
type File struct {
	Global map[string]string            `json:"global,omitempty"`
	Models map[string]map[string]string `json:"models,omitempty"`
}

// Set stores a value, checked, for one model or for all of them when model
// is "". It returns the setting's canonical key.
func (f *File) Set(model, key, value string) (string, error) {
	d, ok := Lookup(key)
	if !ok {
		return "", UnknownError(key)
	}
	v, err := d.Normalize(value)
	if err != nil {
		return "", err
	}
	if model == "" {
		if f.Global == nil {
			f.Global = map[string]string{}
		}
		f.Global[d.Key] = v
		return d.Key, nil
	}
	if f.Models == nil {
		f.Models = map[string]map[string]string{}
	}
	if f.Models[model] == nil {
		f.Models[model] = map[string]string{}
	}
	f.Models[model][d.Key] = v
	return d.Key, nil
}

// Unset clears a value, so the layer below shows through.
func (f *File) Unset(model, key string) (string, error) {
	d, ok := Lookup(key)
	if !ok {
		return "", UnknownError(key)
	}
	if model == "" {
		delete(f.Global, d.Key)
		return d.Key, nil
	}
	delete(f.Models[model], d.Key)
	if len(f.Models[model]) == 0 {
		delete(f.Models, model)
	}
	return d.Key, nil
}

// ForgetModel drops a model's own settings, as when it is uninstalled.
func (f *File) ForgetModel(model string) bool {
	if _, ok := f.Models[model]; !ok {
		return false
	}
	delete(f.Models, model)
	return true
}

// Configured lists the models with settings of their own.
func (f *File) Configured() []string {
	out := make([]string, 0, len(f.Models))
	for name := range f.Models {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Store is settings.json on disk. It is read fresh each time, which costs
// a small file read and means a change made by another alpaca — `alpaca
// config set` while a server runs — applies to the next model load or reply.
type Store struct {
	path string
}

// Open uses the settings file at path.
func Open(path string) *Store { return &Store{path: path} }

// OpenDefault uses settings.json in alpaca's config directory.
func OpenDefault() (*Store, error) {
	path, err := config.Path("settings.json")
	if err != nil {
		return nil, err
	}
	return Open(path), nil
}

// Path is where the settings live.
func (s *Store) Path() string { return s.path }

// Load reads the settings. A missing file is no settings at all.
func (s *Store) Load() (*File, error) {
	f := &File{}
	if s == nil {
		return f, nil
	}
	data, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read settings: %w", err)
	}
	if err := json.Unmarshal(data, f); err != nil {
		return nil, fmt.Errorf("%s is not valid JSON (%v); fix or delete it", s.path, err)
	}
	f.drop()
	return f, nil
}

// drop forgets keys this version does not know, or values it would refuse,
// so a hand edit or an older alpaca cannot smuggle a bad flag through.
func (f *File) drop() {
	clean := func(m map[string]string) {
		for k, v := range m {
			d, ok := byKey[k]
			if !ok {
				delete(m, k)
				continue
			}
			canon, err := d.Normalize(v)
			if err != nil {
				delete(m, k)
				continue
			}
			m[k] = canon
		}
	}
	clean(f.Global)
	for _, m := range f.Models {
		clean(m)
	}
}

// Update changes the settings under a lock, so two writers never lose each
// other's change.
func (s *Store) Update(fn func(*File) error) (*File, error) {
	unlock, err := config.LockFile(s.path + ".lock")
	if err != nil {
		return nil, err
	}
	defer unlock()
	f, err := s.Load()
	if err != nil {
		return nil, err
	}
	if err := fn(f); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return nil, err
	}
	if err := atomicfile.Write(s.path, append(data, '\n'), 0o600); err != nil {
		return nil, err
	}
	return f, nil
}
