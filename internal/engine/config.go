package engine

import (
	"context"
	"net/http"
	"slices"

	"github.com/justin06lee/alpaca/internal/models"
	"github.com/justin06lee/alpaca/internal/settings"
)

// These methods let a client read and change the engine's settings, and look
// inside a model, through the gateway.

// Settings is every setting as it applies to a model, or to all models when
// name is "".
func (m *Manager) Settings(ctx context.Context, name string) (settings.View, error) {
	f, err := m.opts.Settings.Load()
	if err != nil {
		return settings.View{}, err
	}
	if name == "" {
		return settings.NewView(f, "", settings.Resolve(f, "", m.opts.Session, nil)), nil
	}
	mod, err := m.opts.Store.Get(name)
	if err != nil {
		return settings.View{}, notFound(err)
	}
	vals := settings.Resolve(f, mod.Name, m.opts.Session, Recommended(mod))
	return settings.NewView(f, mod.Name, vals), nil
}

// UpdateSettings sets and clears values for a model, or for all models when
// name is "". A setting marked local-only cannot be changed this way: it is
// for the machine's own `alpaca config`.
func (m *Manager) UpdateSettings(ctx context.Context, name string, set map[string]string, unset []string) (settings.View, error) {
	if m.opts.Settings == nil {
		return settings.View{}, &StatusError{Status: http.StatusNotImplemented, Message: "this engine keeps no settings"}
	}
	model := ""
	if name != "" {
		mod, err := m.opts.Store.Get(name)
		if err != nil {
			return settings.View{}, notFound(err)
		}
		model = mod.Name
	}
	check := func(key string) error {
		d, ok := settings.Lookup(key)
		if !ok {
			return &StatusError{Status: http.StatusBadRequest, Message: settings.UnknownError(key).Error()}
		}
		if d.LocalOnly {
			return &StatusError{Status: http.StatusForbidden,
				Message: d.Key + " can only be changed on the server itself, with `alpaca config set`"}
		}
		return nil
	}
	_, err := m.opts.Settings.Update(func(f *settings.File) error {
		for _, key := range unset {
			if err := check(key); err != nil {
				return err
			}
			if _, err := f.Unset(model, key); err != nil {
				return err
			}
		}
		keys := make([]string, 0, len(set))
		for k := range set {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, key := range keys {
			if err := check(key); err != nil {
				return err
			}
			if _, err := f.Set(model, key, set[key]); err != nil {
				return &StatusError{Status: http.StatusBadRequest, Message: err.Error()}
			}
		}
		return nil
	})
	if err != nil {
		return settings.View{}, err
	}
	return m.Settings(ctx, model)
}

// Show describes an installed model: its header, and the command line the
// engine runs it with.
func (m *Manager) Show(ctx context.Context, name string) (*models.Report, error) {
	r, err := m.opts.Store.Inspect(name)
	if err != nil {
		return nil, notFound(err)
	}
	l, err := m.plan(r.Model)
	if err != nil {
		return nil, err
	}
	r.Command = append([]string{m.opts.Binary}, l.args...)
	r.Command = append(r.Command, "--port", "<free port>")
	m.mu.Lock()
	p := m.procs[r.Model.Name]
	r.Loaded = p != nil && !p.exited()
	m.mu.Unlock()
	return r, nil
}

// forgetSettings drops a removed model's own settings.
func (m *Manager) forgetSettings(name string) {
	if m.opts.Settings == nil {
		return
	}
	_, _ = m.opts.Settings.Update(func(f *settings.File) error {
		f.ForgetModel(name)
		return nil
	})
}
