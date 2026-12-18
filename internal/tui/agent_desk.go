package tui

import (
	"errors"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/justin06lee/alpaca/internal/agent"
	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/config"
)

// The model's own computer: a desk on the user's hollow host. The
// composer's computer control switches it on for the chat (remembered per
// server, like web search); while it is on, every request carries the desk
// tools and the system prompt says how to use them. It needs a host, which
// /computer add takes from a connect code.

// Desk is the computer the chat drives.
type Desk interface {
	agent.Desk
	// Ready reports whether there is a host to start a desk on.
	Ready() bool
	// AddHost adds a hollow host from its connect code, and names it.
	AddHost(code string) (string, error)
}

// noHostHelp says how to give the model a computer.
const noHostHelp = "no computer yet: it needs a hollow host — /computer add <connect code> (hollow connect prints one on the machine that runs the desks)"

// WithComputer gives the chat a computer.
func (m *Model) WithComputer(desk Desk) { m.desk = desk }

func (m *Model) computerReady() bool { return m.desk != nil && m.desk.Ready() }

// computerOn reports whether this request carries the desk tools.
func (m *Model) computerOn() bool {
	return m.computerChosen() && !m.noTools[m.sess.Model] && m.computerReady()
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
	case !m.computerReady():
		return control{kind: ctlComputer, value: "no computer", off: true}
	case m.computerChosen():
		return control{kind: ctlComputer, label: "computer", value: "on"}
	}
	return control{kind: ctlComputer, label: "computer", value: "off"}
}

// computerCommand is /computer: on, off, add <connect code>, or with
// nothing a toggle.
func (m *Model) computerCommand(arg string) tea.Cmd {
	word, rest, _ := strings.Cut(strings.TrimSpace(arg), " ")
	if strings.EqualFold(word, "add") {
		return m.addComputerHost(strings.TrimSpace(rest))
	}
	if !m.computerReady() {
		return m.setStatus(noHostHelp, true)
	}
	switch strings.ToLower(word) {
	case "on", "yes":
		return m.setComputer(true)
	case "off", "no":
		return m.setComputer(false)
	case "":
		return m.setComputer(!m.computerChosen())
	}
	return m.setStatus("usage: /computer [on|off|add <connect code>]", true)
}

// addComputerHost adds a hollow host and switches the computer on.
func (m *Model) addComputerHost(code string) tea.Cmd {
	if m.desk == nil {
		return m.setStatus("this chat has no computer to add a host to", true)
	}
	if code == "" {
		return m.setStatus("usage: /computer add <connect code> — hollow connect prints one on the machine that runs the desks", true)
	}
	name, err := m.desk.AddHost(code)
	if err != nil {
		return m.setStatus("could not add that host: "+err.Error(), true)
	}
	m.setComputer(true)
	return m.setStatus("added "+name+" — computer: on, the model can start a desk there", false)
}

// computerMenu opens the control, or says how to set the computer up.
func (m *Model) computerMenu() (*controlMenu, tea.Cmd) {
	if !m.computerReady() {
		return nil, m.setStatus(noHostHelp, true)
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
	case !m.computerReady():
		return agent.Refuse(call, errors.New("there is no computer here yet: the user has to add a hollow host first, with /computer add <connect code>"))
	case !m.computerOn():
		return agent.Refuse(call, errors.New("the computer is switched off in this chat; the user can switch it on in the composer's controls"))
	}
	return agent.PlanDesk(call, m.desk)
}
