package tui

import (
	"errors"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/justin06lee/alpaca/internal/agent"
	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/config"
)

// The model's own computer: a desk on the user's hollow host, through
// bangboo. The composer's computer control switches it on for the chat
// (remembered per server, like web search); while it is on, every request
// carries the desk tools and the system prompt says how to use them.

// Desk is the computer the chat drives, and what it says about itself.
type Desk interface {
	agent.Desk
	Where() string
}

// WithComputer gives the chat a computer. desk is nil when none was found;
// why then says how to get one.
func (m *Model) WithComputer(desk Desk, why string) {
	m.desk = desk
	m.deskWhy = why
}

// computerOn reports whether this request carries the desk tools.
func (m *Model) computerOn() bool {
	return m.desk != nil && m.computerChosen() && !m.noTools[m.sess.Model]
}

func (m *Model) computerChosen() bool {
	if p := m.prof(); p != nil {
		return p.Computer
	}
	return m.computerChoice
}

// setComputer switches the computer on or off, remembered for this server.
func (m *Model) setComputer(on bool) tea.Cmd {
	m.computerChoice = on
	if p := m.prof(); p != nil && p.Computer != on {
		p.Computer = on
		_, _ = config.UpdateProfiles(func(all *config.Profiles) error {
			if entry, ok := all.Entries[m.profileName]; ok {
				entry.Computer = on
			}
			return nil
		})
	}
	if on {
		return m.setStatus("computer: on — the model has a desk of its own, a Linux VM with a browser and a terminal", false)
	}
	return m.setStatus("computer: off", false)
}

// computerControl is the control as the row draws it.
func (m *Model) computerControl() control {
	switch {
	case m.desk == nil:
		return control{kind: ctlComputer, value: "no computer", off: true}
	case m.computerChosen():
		return control{kind: ctlComputer, label: "computer", value: "on"}
	}
	return control{kind: ctlComputer, label: "computer", value: "off"}
}

// computerCommand is /computer: on, off, or with nothing a toggle.
func (m *Model) computerCommand(arg string) tea.Cmd {
	if _, cmd := m.computerMenu(); m.desk == nil {
		return cmd
	}
	switch strings.ToLower(strings.TrimSpace(arg)) {
	case "on", "yes":
		return m.setComputer(true)
	case "off", "no":
		return m.setComputer(false)
	case "":
		return m.setComputer(!m.computerChosen())
	}
	return m.setStatus("usage: /computer [on|off]", true)
}

// computerMenu opens the control, or says how to set the computer up.
func (m *Model) computerMenu() (*controlMenu, tea.Cmd) {
	if m.desk == nil {
		why := m.deskWhy
		if why == "" {
			why = "no computer: install bangboo (phaethon install) and add a hollow host — alpaca computer says more"
		}
		return nil, m.setStatus(why, true)
	}
	menu := &controlMenu{kind: ctlComputer, items: []string{"on", "off"}, labels: []string{"on", "off"}, current: "off", cursor: 1}
	if m.computerChosen() {
		menu.cursor, menu.current = 0, "on"
	}
	return menu, nil
}

// planDesk plans a desk call: refused while the computer is off, whatever
// an earlier turn of the chat had.
func (m *Model) planDesk(call client.ToolCall) agent.Plan {
	switch {
	case m.desk == nil:
		return agent.Refuse(call, errors.New("there is no computer here: the user has to install bangboo and add a hollow host first"))
	case !m.computerOn():
		return agent.Refuse(call, errors.New("the computer is switched off in this chat; the user can switch it on in the composer's controls"))
	}
	return agent.PlanDesk(call, m.desk)
}
