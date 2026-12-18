package tui

import (
	"fmt"
	"strings"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
)

// runSlash executes a /command typed into the composer.
//
// Slash commands duplicate the key bindings on purpose: keys are faster once
// learned, but a discoverable typed command is what a new user reaches for.
func (m *Model) runSlash(line string) tea.Cmd {
	command, rest, _ := strings.Cut(strings.TrimPrefix(line, "/"), " ")
	rest = strings.TrimSpace(rest)

	switch strings.ToLower(command) {

	case "help", "h", "?":
		m.showHelp = true
		return nil

	case "quit", "q", "exit":
		return m.quit()

	case "new", "n":
		return m.newSession()

	case "sessions", "chats", "s":
		return m.openSessionPicker()

	case "model", "m":
		if rest == "" {
			return m.openModelPicker()
		}
		return m.setModelByName(rest)

	case "system":
		return m.setSystem(rest)

	case "retry", "r", "regen":
		return m.retry()

	case "copy", "y":
		return m.copyLastReply()

	case "clear":
		return m.clearMessages()

	case "search", "web":
		if rest == "" {
			return m.setStatus("usage: /search <query>", true)
		}
		return m.runSearch(rest)

	case "graph", "g":
		if sub, arg, _ := strings.Cut(rest, " "); strings.EqualFold(sub, "model") {
			if arg = strings.TrimSpace(arg); arg == "" {
				return m.openGraphModelPicker()
			}
			chosen, ok := m.resolveModel(arg)
			if !ok {
				return m.setStatus(fmt.Sprintf("no model matching %q", arg), true)
			}
			return m.setGraphModel(chosen)
		}
		return m.openGraph()

	case "install", "pull":
		return m.startInstall(rest)

	case "remove", "rm", "uninstall":
		return m.startRemove(rest)

	case "computer", "desk":
		return m.computerCommand(rest)

	case "stats", "info":
		return m.stats()

	case "settings", "config", "set":
		return m.openSettings(rest)

	default:
		return m.setStatus(fmt.Sprintf("unknown command /%s — try /help", command), true)
	}
}

// resolveModel matches a partial model name against the server's list, so
// "llama" finds "llama3.2:latest" without typing all of it.
func (m *Model) resolveModel(want string) (string, bool) {
	want = strings.ToLower(want)

	var exact, prefix, contains string
	for _, mod := range m.models {
		id := strings.ToLower(mod.ID)
		switch {
		case id == want:
			exact = mod.ID
		case strings.HasPrefix(id, want) && prefix == "":
			prefix = mod.ID
		case strings.Contains(id, want) && contains == "":
			contains = mod.ID
		}
	}

	chosen := exact
	if chosen == "" {
		chosen = prefix
	}
	if chosen == "" {
		chosen = contains
	}
	return chosen, chosen != ""
}

// setModelByName resolves a partial model name, so "/model llama" works without
// typing the full "llama3.2:latest".
func (m *Model) setModelByName(want string) tea.Cmd {
	chosen, ok := m.resolveModel(want)
	if !ok {
		return m.setStatus(fmt.Sprintf("no model matching %q — ctrl+p to see the list", want), true)
	}

	m.sess.Model = chosen
	m.rememberModel()
	m.rebuildCache()
	m.refreshViewport(true)
	return m.statusAfterSave(m.persist(), "model: "+chosen)
}

// setSystem changes the system prompt; an empty argument clears it. Either
// way the choice is remembered for this server, like the model.
func (m *Model) setSystem(text string) tea.Cmd {
	m.sess.System = text
	m.rememberSystem()
	m.refreshViewport(true)

	if text == "" {
		return m.statusAfterSave(m.persist(), "system prompt cleared")
	}
	return m.statusAfterSave(m.persist(), fmt.Sprintf("system prompt set (%d chars)", utf8.RuneCountInString(text)))
}

// clearMessages empties the current chat but keeps the model and system prompt.
func (m *Model) clearMessages() tea.Cmd {
	// An empty chat was asked for, so a reply in progress is dropped rather
	// than committed — left to finish, it came back into the cleared chat.
	m.discardStream()
	m.haltAgent()
	m.sess.Clear()
	m.convEpoch++
	m.editFrom = -1
	m.rendered = m.rendered[:0]
	m.lastUsage = nil
	m.lastElapsed = 0
	m.refreshViewport(true)

	// The saved copy has to go too, and saving cannot do it: the store skips
	// empty sessions, so a save here left the old file exactly as it was and
	// the "cleared" chat came back, every message intact, in the saved-chat
	// list and on --resume. The session keeps its identity in memory, so the
	// next message saves it afresh under the same ID.
	if err := m.store.Delete(m.sess.ID); err != nil {
		return m.setStatus("could not delete the saved chat: "+err.Error(), true)
	}
	return m.setStatus("chat cleared", false)
}
