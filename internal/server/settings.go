package server

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/justin06lee/alpaca/internal/models"
	"github.com/justin06lee/alpaca/internal/settings"
)

// Configurer is implemented by a backend whose llama.cpp settings clients
// may read and change, and whose models they may look inside.
type Configurer interface {
	// Settings is every setting as it applies to model, or to all models
	// when model is "".
	Settings(ctx context.Context, model string) (settings.View, error)
	UpdateSettings(ctx context.Context, model string, set map[string]string, unset []string) (settings.View, error)
	Show(ctx context.Context, model string) (*models.Report, error)
}

func (s *Server) configurer(w http.ResponseWriter) Configurer {
	c, ok := s.opts.Backend.(Configurer)
	if !ok {
		writeError(w, http.StatusNotImplemented,
			"this server runs its models through "+s.opts.Backend.Name()+
				", which keeps its own settings", "settings_unsupported")
	}
	return c
}

// writeConfigError reports a failure with the status it carries.
func writeConfigError(w http.ResponseWriter, err error) {
	var coded statusCoder
	if errors.As(err, &coded) {
		writeError(w, coded.StatusCode(), coded.ClientMessage(), "settings_failed")
		return
	}
	writeError(w, http.StatusInternalServerError, err.Error(), "settings_failed")
}

// handleSettings answers GET /api/settings?model=NAME with every setting as
// it applies to that model, or to all models without one.
func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	c := s.configurer(w)
	if c == nil {
		return
	}
	view, err := c.Settings(r.Context(), strings.TrimSpace(r.URL.Query().Get("model")))
	if err != nil {
		writeConfigError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// SettingsUpdate is the body of POST /api/settings.
type SettingsUpdate struct {
	// Model is the model the change is for; empty means all models.
	Model string            `json:"model,omitempty"`
	Set   map[string]string `json:"set,omitempty"`
	Unset []string          `json:"unset,omitempty"`
}

func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	c := s.configurer(w)
	if c == nil {
		return
	}
	var req SettingsUpdate
	if !decodeBody(w, r, &req) {
		return
	}
	if len(req.Set)+len(req.Unset) > 200 {
		writeError(w, http.StatusBadRequest, "too many changes at once", "invalid_request")
		return
	}
	view, err := c.UpdateSettings(r.Context(), strings.TrimSpace(req.Model), req.Set, req.Unset)
	if err != nil {
		writeConfigError(w, err)
		return
	}
	s.log.Info("settings changed", "model", req.Model, "set", len(req.Set), "unset", len(req.Unset))
	writeJSON(w, http.StatusOK, view)
}

// handleShow answers GET /api/show?model=NAME with everything known about
// an installed model.
func (s *Server) handleShow(w http.ResponseWriter, r *http.Request) {
	c := s.configurer(w)
	if c == nil {
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("model"))
	if name == "" {
		writeError(w, http.StatusBadRequest, "`model` is required", "invalid_request")
		return
	}
	report, err := c.Show(r.Context(), name)
	if err != nil {
		writeConfigError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}
