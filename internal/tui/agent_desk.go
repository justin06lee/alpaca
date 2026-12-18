package tui

import (
	"context"
	"errors"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/justin06lee/alpaca/internal/agent"
	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/computer"
	"github.com/justin06lee/alpaca/internal/config"
)

// The model's own computer: a desk on one of the user's machines. The
// composer's computer control opens a list of where desks can run — the
// hosts alpaca has and the machines on the tailnet — and picking one
// switches the computer on there (remembered, like web search). While it is
// on, every request carries the desk tools and the system prompt says how
// to use them.

// Desk is the computer the chat drives.
type Desk interface {
	agent.Desk
	// Ready reports whether there is a host to start a desk on.
	Ready() bool
	// AddHost adds a hollow host from its connect code, and names it.
	AddHost(code string) (string, error)
	// Hosts are the hosts alpaca has, and Chosen the one desks start on.
	Hosts() []string
	Chosen() string
	Choose(name string) error
	// Devices looks for machines a desk could run on; it takes seconds.
	Devices(ctx context.Context) []computer.Device
	// Connect adds a device that runs hollow as a host, and names it.
	Connect(ctx context.Context, d computer.Device) (string, error)
	// SetUp makes a device with no hollow a host, which takes minutes,
	// and names it.
	SetUp(ctx context.Context, d computer.Device, progress func(computer.Step)) (string, error)
}

const (
	// computerOffID is the picker's first row.
	computerOffID = "\x00off"
	// devicesLookingID is the row shown while the network is asked.
	devicesLookingID = "\x00looking"
)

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
	if !on {
		return m.setStatus("computer: off", false)
	}
	where := "a desk of its own"
	if host := m.desk.Chosen(); host != "" {
		where = "a desk of its own on " + host
	}
	return m.setStatus("computer: on — the model has "+where+", a Linux VM with a browser and a terminal", false)
}

// computerControl is the control as the row draws it: the host desks run
// on while it is on.
func (m *Model) computerControl() control {
	if !m.computerChosen() || !m.computerReady() {
		return control{kind: ctlComputer, label: "computer", value: "off"}
	}
	if host := m.desk.Chosen(); host != "" {
		return control{kind: ctlComputer, label: "computer", value: host}
	}
	return control{kind: ctlComputer, label: "computer", value: "on"}
}

// computerCommand is /computer: with nothing it opens the list of where
// desks can run; on, off and add <connect code> do what they say.
func (m *Model) computerCommand(arg string) tea.Cmd {
	word, rest, _ := strings.Cut(strings.TrimSpace(arg), " ")
	switch strings.ToLower(word) {
	case "":
		return m.openComputerPicker()
	case "add":
		return m.addComputerHost(strings.TrimSpace(rest))
	case "off", "no":
		return m.setComputer(false)
	case "on", "yes":
		if !m.computerReady() {
			return m.openComputerPicker()
		}
		return m.setComputer(true)
	}
	return m.setStatus("usage: /computer [on|off|add <connect code>]", true)
}

// addComputerHost adds a hollow host by its connect code and puts the
// model's desks there.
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
	return m.useHost(name)
}

// useHost puts the model's desks on a host alpaca has and switches the
// computer on.
func (m *Model) useHost(name string) tea.Cmd {
	if err := m.desk.Choose(name); err != nil {
		return m.setStatus(err.Error(), true)
	}
	m.devices = nil // what the list says of this host is stale now
	return m.setComputer(true)
}

// devicesMsg is the machines found; gen is the look it answers.
type devicesMsg struct {
	gen     int
	devices []computer.Device
}

// hostConnectedMsg is a device's hollow added as a host, or why not. setup
// marks one that had to be set up first, under the install bar.
type hostConnectedMsg struct {
	device string
	name   string
	err    error
	setup  bool
}

// openComputerPicker lists where desks can run. What is already known
// shows at once; the network is asked again behind it.
func (m *Model) openComputerPicker() tea.Cmd {
	if m.desk == nil {
		return m.setStatus("this chat has no computer", true)
	}
	m.pick = newPicker(pickerComputer, "The model's computer", m.computerItems(true))
	m.mode = pickerComputer
	m.setupArmed = ""
	// Start on what is in force.
	want := computerOffID
	if m.computerOn() {
		want = "host:" + m.desk.Chosen()
	}
	for i, item := range m.pick.items {
		if item.id == want {
			m.pick.cursor = i
		}
	}
	m.devicesGen++
	gen, desk := m.devicesGen, m.desk
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		return devicesMsg{gen: gen, devices: desk.Devices(ctx)}
	}
}

// gotDevices fills the open list with what the network answered.
func (m *Model) gotDevices(msg devicesMsg) tea.Cmd {
	if msg.gen != m.devicesGen {
		return nil
	}
	m.devices = msg.devices
	if m.devices == nil {
		m.devices = []computer.Device{}
	}
	if m.mode != pickerComputer {
		return nil
	}
	cur, _ := m.pick.selected()
	filter := m.pick.filter
	m.pick = newPicker(pickerComputer, m.pick.title, m.computerItems(false))
	m.pick.filter = filter
	m.pick.refilter()
	for i, idx := range m.pick.visible {
		if m.pick.items[idx].id == cur.id {
			m.pick.cursor = i
		}
	}
	return nil
}

// computerItems are the list's rows: off, then every machine. Until the
// network has answered, the hosts alpaca has stand in.
func (m *Model) computerItems(looking bool) []pickerItem {
	on, chosen := m.computerOn(), m.desk.Chosen()
	items := []pickerItem{{id: computerOffID, title: "off"}}
	if !on {
		items[0].desc = "current"
	}
	if m.devices == nil {
		for _, name := range m.desk.Hosts() {
			items = append(items, hostItem(name, on && (chosen == name || chosen == "")))
		}
		if looking {
			items = append(items, pickerItem{id: devicesLookingID, title: "looking for machines on your tailnet…"})
		}
		return items
	}
	for _, d := range m.devices {
		title := d.Name
		if d.Self {
			title += " (this machine)"
		}
		switch {
		case d.Host != "":
			item := hostItem(d.Host, on && (chosen == d.Host || chosen == ""))
			item.title = title
			items = append(items, item)
		case d.Running():
			items = append(items, pickerItem{id: "device:" + d.Name, title: title, desc: "runs hollow"})
		case !d.Online:
			items = append(items, pickerItem{id: "device:" + d.Name, title: title, desc: "offline"})
		default:
			items = append(items, pickerItem{id: "device:" + d.Name, title: title, desc: "no hollow yet"})
		}
	}
	return items
}

func hostItem(name string, current bool) pickerItem {
	item := pickerItem{id: "host:" + name, title: name, desc: "ready"}
	if current {
		item.desc = "current"
	}
	return item
}

// chooseComputer applies a row of the list.
func (m *Model) chooseComputer(item pickerItem) tea.Cmd {
	switch {
	case item.id == computerOffID:
		return m.setComputer(false)
	case item.id == devicesLookingID:
		return nil
	case strings.HasPrefix(item.id, "host:"):
		return m.useHost(strings.TrimPrefix(item.id, "host:"))
	}
	name := strings.TrimPrefix(item.id, "device:")
	for _, d := range m.devices {
		if d.Name != name {
			continue
		}
		switch {
		case d.Running():
			desk := m.desk
			return tea.Batch(m.setStatus("asking "+d.Name+" for its connect code over ssh…", false), func() tea.Msg {
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()
				host, err := desk.Connect(ctx, d)
				return hostConnectedMsg{device: d.Name, name: host, err: err}
			})
		}
		note, ok := computer.SetUpNote(d)
		if !ok {
			return m.setStatus(note, true)
		}
		// Setting a machine up is minutes of work and gigabytes of disk,
		// and on another machine a service installed as root: the first
		// pick says so and the second does it.
		if m.setupArmed != d.Name {
			m.setupArmed = d.Name
			m.mode = pickerComputer
			for i := range m.pick.items {
				if m.pick.items[i].id == item.id {
					m.pick.items[i].desc = "enter again to set it up"
				}
			}
			return m.setStatus(note, false)
		}
		m.setupArmed = ""
		return m.startSetup(d)
	}
	return nil
}

// startSetup makes a machine a host, showing how far it has got in the
// install bar while the chat stays usable.
func (m *Model) startSetup(d computer.Device) tea.Cmd {
	if m.installing != "" {
		return m.setStatus("already installing "+m.installing+" — one at a time", true)
	}
	m.installing = "the computer on " + d.Name
	ctx, cancel := context.WithCancel(context.Background())
	m.installCancel = cancel
	desk := m.desk
	ch := make(chan tea.Msg, 8)
	go func() {
		defer close(ch)
		defer cancel()
		name, err := desk.SetUp(ctx, d, func(s computer.Step) {
			// Dropped when the interface is busy; the next one supersedes it.
			select {
			case ch <- installProgressMsg{ch: ch, text: s.Text, frac: s.Frac}:
			default:
			}
		})
		ch <- hostConnectedMsg{device: d.Name, name: name, err: err, setup: true}
	}()
	m.installFrac, m.installStart = -1, time.Now()
	return tea.Batch(m.setStatus("setting up "+d.Name+"…", false), waitInstall(ch), installTick())
}

// hostConnected finishes adding a device picked from the list.
func (m *Model) hostConnected(msg hostConnectedMsg) tea.Cmd {
	if msg.setup {
		m.installing, m.installCancel = "", nil
	}
	if msg.err != nil {
		return m.setStatus(msg.err.Error(), true)
	}
	return m.useHost(msg.name)
}

// planDesk plans a desk call: refused while the computer is off, whatever
// an earlier turn of the chat had.
func (m *Model) planDesk(call client.ToolCall) agent.Plan {
	switch {
	case !m.computerReady():
		return agent.Refuse(call, errors.New("there is no computer here yet: the user has to pick a machine for it first, with /computer"))
	case !m.computerOn():
		return agent.Refuse(call, errors.New("the computer is switched off in this chat; the user can switch it on in the composer's controls"))
	}
	return agent.PlanDesk(call, m.desk)
}
