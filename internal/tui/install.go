package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/justin06lee/alpaca/internal/client"
)

// installRowID marks the model picker's "install a model…" row. Real model
// names never contain a space, so it cannot collide with one.
const installRowID = " install"

// installProgressMsg is one update from an install in flight. It carries the
// channel it came from so the next read can be armed.
type installProgressMsg struct {
	ch   <-chan tea.Msg
	text string
	// frac is how far the current download has got, 0 to 1, or -1 for a
	// step whose size is unknown.
	frac float64
}

// installTickMsg repaints the install bar while an install runs.
type installTickMsg struct{}

// installFrame is the install bar's repaint interval: smooth enough for
// the sweep of a step with no known size.
const installFrame = 60 * time.Millisecond

func installTick() tea.Cmd {
	return tea.Tick(installFrame, func(time.Time) tea.Msg { return installTickMsg{} })
}

// progressFrac reads an update as a fraction, or -1 when it has no size.
func progressFrac(p client.PullProgress) float64 {
	if p.Total > 0 && (p.Status == "downloading" || p.Status == "copying") {
		return clampFloat(float64(p.Completed)/float64(p.Total), 0, 1)
	}
	return -1
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// installDoneMsg ends an install.
type installDoneMsg struct {
	ref   string
	model *client.PulledModel
	err   error
}

// searchRef is what an install of web search is called while it runs.
const searchRef = "web search"

// isSearchRef reports /install search rather than a model.
func isSearchRef(ref string) bool {
	switch strings.ToLower(strings.TrimSpace(ref)) {
	case "search", "web search", "web-search", "websearch", "searxng":
		return true
	}
	return false
}

// startSearchInstall has the server install web search on its machine —
// this one when chatting locally — and switch it on.
func (m *Model) startSearchInstall() tea.Cmd {
	if m.client == nil {
		return m.setStatus("not connected yet", true)
	}
	if m.searchKnown && m.searchOnServer {
		return m.setStatus("web search is already on", false)
	}
	if m.installing != "" {
		return m.setStatus("already installing "+m.installing+" — one at a time", true)
	}
	m.installing = searchRef
	ctx, cancel := context.WithCancel(context.Background())
	m.installCancel = cancel
	c := m.client
	ch := make(chan tea.Msg, 8)
	go func() {
		defer close(ch)
		defer cancel()
		err := c.InstallSearch(ctx, func(p client.PullProgress) {
			select {
			case ch <- installProgressMsg{ch: ch, text: installStatus(searchRef, p), frac: progressFrac(p)}:
			default:
			}
		})
		ch <- installDoneMsg{ref: searchRef, err: err}
	}()
	m.installFrac, m.installStart = -1, time.Now()
	return tea.Batch(m.setStatus("installing web search — SearXNG, on "+m.whereInstalls()+"; a few minutes…", false), waitInstall(ch), installTick())
}

// whereInstalls names the machine an install lands on.
func (m *Model) whereInstalls() string {
	if m.client != nil && m.client.Route().Source == client.SourceLocal {
		return "this machine"
	}
	return "the server"
}

// removeDoneMsg ends a removal.
type removeDoneMsg struct {
	name string
	err  error
}

// startInstall has the server install a model — this machine's engine when
// chatting locally, the remote machine when linked — and reports progress on
// the status bar while the chat stays usable.
func (m *Model) startInstall(ref string) tea.Cmd {
	ref = strings.TrimSpace(ref)
	if isSearchRef(ref) {
		return m.startSearchInstall()
	}
	if ref == "" {
		return m.setStatus("usage: /install <model> — llama3.2, hf:owner/repo[:quant], a URL, or a .gguf path", true)
	}
	if m.client == nil {
		return m.setStatus("not connected yet", true)
	}
	if m.installing != "" {
		return m.setStatus("already installing "+m.installing+" — one at a time", true)
	}
	m.installing = ref
	ctx, cancel := context.WithCancel(context.Background())
	m.installCancel = cancel
	c := m.client

	ch := make(chan tea.Msg, 8)
	go func() {
		defer close(ch)
		defer cancel()
		model, err := c.Pull(ctx, ref, func(p client.PullProgress) {
			// Progress may be dropped when the interface is busy; the next
			// update supersedes it anyway.
			select {
			case ch <- installProgressMsg{ch: ch, text: installStatus(ref, p), frac: progressFrac(p)}:
			default:
			}
		})
		ch <- installDoneMsg{ref: ref, model: model, err: err}
	}()
	m.installFrac, m.installStart = -1, time.Now()
	return tea.Batch(m.setStatus("installing "+ref+"…", false), waitInstall(ch), installTick())
}

func waitInstall(ch <-chan tea.Msg) tea.Cmd {
	return func() tea.Msg {
		msg, ok := <-ch
		if !ok {
			return nil
		}
		return msg
	}
}

// installStatus is the status-bar line for an install's progress.
func installStatus(ref string, p client.PullProgress) string {
	line := "installing " + ref + " · " + p.Status
	if p.Total > 0 && (p.Status == "downloading" || p.Status == "copying") {
		line += fmt.Sprintf(" %s / %s (%d%%)", client.HumanBytes(p.Completed), client.HumanBytes(p.Total),
			p.Completed*100/p.Total)
	} else if p.File != "" && p.File != ref {
		line += " " + p.File
	}
	return line
}

func (m *Model) handleInstallProgress(msg installProgressMsg) tea.Cmd {
	if m.installing == "" {
		return nil
	}
	m.installFrac = msg.frac
	return tea.Batch(m.setStatus(msg.text, false), waitInstall(msg.ch))
}

func (m *Model) handleInstallDone(msg installDoneMsg) tea.Cmd {
	m.installing = ""
	m.installCancel = nil
	if msg.err != nil {
		return m.setStatus("could not install "+msg.ref+": "+msg.err.Error(), true)
	}
	if msg.ref == searchRef {
		m.searchKnown, m.searchOnServer = true, true
		m.setSearchAllowed(true)
		return tea.Batch(m.setStatus("web search installed and on — the model can look things up now", false), loadInfo(m.client))
	}
	mod := msg.model
	status := fmt.Sprintf("installed %s · %s", mod.Name, client.HumanBytes(mod.Size))
	if mod.Linked {
		status += " · linked, no extra disk used"
	}
	// A chat without a usable model adopts the one just installed, so the
	// next thing typed gets an answer. An embedding model cannot chat.
	if mod.Kind != "embedding" && (m.sess.Model == "" || !m.serverHasModel(m.sess.Model)) {
		m.sess.Model = mod.Name
		m.rememberModel()
		m.rebuildCache()
		m.refreshViewport(true)
		status += " · now chatting with it"
		return tea.Batch(m.statusAfterSave(m.persist(), status), loadModelsQuiet(m.client))
	}
	return tea.Batch(m.setStatus(status, false), loadModelsQuiet(m.client))
}

// startRemove uninstalls a model on the server. The name must match one the
// server lists: a partial name is fine for switching models, not for
// deleting one.
func (m *Model) startRemove(name string) tea.Cmd {
	name = strings.TrimSpace(name)
	if name == "" {
		return m.setStatus("usage: /remove <model>", true)
	}
	if m.client == nil {
		return m.setStatus("not connected yet", true)
	}
	exact := ""
	for _, mod := range m.models {
		if strings.EqualFold(modelRef(mod.ID), modelRef(name)) {
			exact = mod.ID
		}
	}
	if exact == "" {
		return m.setStatus(fmt.Sprintf("no model named %q — give its full name, as ctrl+p lists it", name), true)
	}
	c := m.client
	return tea.Batch(m.setStatus("removing "+exact+"…", false), func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		return removeDoneMsg{name: exact, err: c.RemoveModel(ctx, exact)}
	})
}

func (m *Model) handleRemoveDone(msg removeDoneMsg) tea.Cmd {
	if msg.err != nil {
		return m.setStatus("could not remove "+msg.name+": "+msg.err.Error(), true)
	}
	status := "removed " + msg.name
	if strings.EqualFold(modelRef(m.sess.Model), modelRef(msg.name)) {
		status += " — this chat needs another model: ctrl+p"
	}
	return tea.Batch(m.setStatus(status, false), loadModelsQuiet(m.client))
}

// loadModelsQuiet refreshes the model list after an install or removal.
func loadModelsQuiet(c *client.Client) tea.Cmd {
	if c == nil {
		return nil
	}
	return loadModels(c)
}

// beginInstallPrompt puts "/install " in the composer, for the picker's
// install row: the reference is typed, not picked.
func (m *Model) beginInstallPrompt() tea.Cmd {
	m.input.SetValue("/install ")
	m.input.CursorEnd()
	m.input.Focus()
	return m.setStatus("name a model: llama3.2, hf:owner/repo[:quant], a URL, or a .gguf path", false)
}
