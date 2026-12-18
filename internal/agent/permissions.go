package agent

import (
	"fmt"
	"strings"
)

// Mode is how much the model may do before the user says yes.
type Mode string

const (
	// AskAll asks before every call, reads included.
	AskAll Mode = "ask-all"
	// Ask asks before anything that changes the machine — a write, an
	// edit, a command — and before looking outside the project. Reading,
	// listing and searching the project just happen.
	Ask Mode = "ask"
	// AutoEdit lets writes and edits inside the project go ahead, and
	// actions on the model's own desk; commands and anything outside the
	// project still ask.
	AutoEdit Mode = "auto-edit"
	// Yolo never asks.
	Yolo Mode = "yolo"
)

// Modes are the modes in order, strictest first.
var Modes = []Mode{AskAll, Ask, AutoEdit, Yolo}

// Label is how the interface names the mode.
func (m Mode) Label() string {
	switch m {
	case AskAll:
		return "ask all"
	case AutoEdit:
		return "auto edits"
	case Yolo:
		return "yolo"
	}
	return "ask"
}

// ParseMode reads a mode by its name or its label.
func ParseMode(s string) (Mode, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	for _, m := range Modes {
		if s == string(m) || s == m.Label() || strings.ReplaceAll(s, "_", "-") == string(m) {
			return m, nil
		}
	}
	switch s {
	case "", "default":
		return Ask, nil
	case "bypass", "bypass-permissions", "dangerously-skip-permissions":
		return Yolo, nil
	case "accept-edits", "edits":
		return AutoEdit, nil
	}
	return Ask, fmt.Errorf("unknown permission mode %q: use ask-all, ask, auto-edit or yolo", s)
}

// Asks reports whether a planned call needs a yes under this mode. A call
// that cannot run never asks: it goes straight back to the model.
func (m Mode) Asks(p Plan) bool {
	if p.Err != nil {
		return false
	}
	switch m {
	case Yolo:
		return false
	case AskAll:
		return true
	case AutoEdit:
		if (p.Name() == ToolWrite || p.Name() == ToolEdit) && !p.outside {
			return false
		}
		// The desk is the model's own computer, not this machine; the
		// user's shared desktop is this machine.
		if p.desk && !p.local {
			return false
		}
	}
	return p.Ask
}
