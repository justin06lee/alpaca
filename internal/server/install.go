package server

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"

	"github.com/justin06lee/alpaca/internal/models"
)

// installer is the backend's model management, or nil when the backend
// keeps none of its own.
func (s *Server) installer() Installer {
	in, _ := s.opts.Backend.(Installer)
	return in
}

// forgetCapabilities drops cached tool support after the models changed.
func (s *Server) forgetCapabilities() {
	s.capMu.Lock()
	s.toolCapable = map[string]bool{}
	s.capMu.Unlock()
}

func (s *Server) noInstalls(w http.ResponseWriter) {
	writeError(w, http.StatusNotImplemented,
		"this server runs its models through "+s.opts.Backend.Name()+
			", which installs them itself — run `ollama pull` on that machine", "installs_unsupported")
}

// pullEvent is one line of a pull's progress stream.
type pullEvent struct {
	models.Progress
	Model *modelSummary `json:"model,omitempty"`
	Error string        `json:"error,omitempty"`
}

type modelSummary struct {
	Name          string `json:"name"`
	Size          int64  `json:"size"`
	Kind          string `json:"kind"`
	ParameterSize string `json:"parameter_size,omitempty"`
	Quantization  string `json:"quantization,omitempty"`
	Linked        bool   `json:"linked,omitempty"`
}

// handlePull installs a model, streaming progress as newline-delimited JSON
// and ending with a line carrying either the installed model or an error.
//
// A path on the server's disk is only accepted from the server itself: a
// client elsewhere has no business pointing the server at its own files.
func (s *Server) handlePull(w http.ResponseWriter, r *http.Request) {
	in := s.installer()
	if in == nil {
		s.noInstalls(w)
		return
	}
	var req struct {
		Model string `json:"model"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Model) == "" {
		writeError(w, http.StatusBadRequest, "`model` is required", "invalid_request")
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

	m, err := in.Install(r.Context(), req.Model, fromLoopback(r), func(p models.Progress) {
		send(pullEvent{Progress: p})
	})
	s.forgetCapabilities()
	if err != nil {
		if s.clientGone(r) {
			return
		}
		s.log.Warn("model install failed", "ref", req.Model, "error", err)
		send(pullEvent{Error: err.Error()})
		return
	}
	s.log.Info("model installed", "model", m.Name, "source", m.Source)
	send(pullEvent{
		Progress: models.Progress{Status: "success"},
		Model: &modelSummary{
			Name: m.Name, Size: m.Size, Kind: string(m.Kind),
			ParameterSize: m.ParameterSize, Quantization: m.Quantization, Linked: m.Linked,
		},
	})
}

// handleRemove uninstalls a model.
func (s *Server) handleRemove(w http.ResponseWriter, r *http.Request) {
	in := s.installer()
	if in == nil {
		s.noInstalls(w)
		return
	}
	var req struct {
		Model string `json:"model"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.Model) == "" {
		writeError(w, http.StatusBadRequest, "`model` is required", "invalid_request")
		return
	}
	err := in.Remove(r.Context(), req.Model)
	s.forgetCapabilities()
	if err != nil {
		var coded statusCoder
		if errors.As(err, &coded) {
			writeError(w, coded.StatusCode(), coded.ClientMessage(), "remove_failed")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error(), "remove_failed")
		return
	}
	s.log.Info("model removed", "model", req.Model)
	writeJSON(w, http.StatusOK, map[string]any{"removed": req.Model})
}

// fromLoopback reports a request made from this machine.
func fromLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
