package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/justin06lee/alpaca/internal/agent"
	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/computer"
	"github.com/justin06lee/alpaca/internal/config"
	"github.com/justin06lee/alpaca/internal/session"
	"github.com/justin06lee/alpaca/internal/tui"
)

func runChat(args []string) error {
	fs := flag.NewFlagSet("chat", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), strings.TrimLeft(`
alpaca chat — open the chat interface, working in this folder

  --local              use the models on this machine
  --ollama URL         use an Ollama daemon's models instead of alpaca's engine
  --demo               open the interface with no server, using canned replies
  --profile NAME       which linked server to use (default: the default one)
  --model NAME         start with this model
  --resume             continue the most recent chat instead of starting fresh
  --endpoint HOST:PORT connect to exactly this address, skipping discovery
                       (over TLS unless it is a loopback or private IP)
  --tls                force TLS even on the local network
  --no-discovery       skip the mDNS scan
  --no-tools           only talk: the model gets no access to this folder
  --permissions MODE   how much the model may do before asking: ask-all,
                       ask (the default), auto-edit or yolo; shift+tab
                       changes it inside
  --yolo               the same as --permissions yolo: nothing asks
  --set KEY=VALUE      a llama.cpp setting for this chat only, like
                       --set ctx=32768 (repeatable; alpaca config lists them)

With nothing linked, chat uses the models on this machine. --local forces
that even when a remote server is the default. Inside, /install fetches
a model and /remove deletes one, on whichever machine you are chatting with.

The model works in the folder chat was started in: it can read, list and
search its files on its own, and asks before it writes or edits a file or
runs a command. The files stay here even when the model runs elsewhere.

The computer control (or /computer) gives the model a desk of its own, a
Linux VM on your hollow host: see alpaca computer --help.

`, "\n"))
	}
	local := fs.Bool("local", false, "")
	ollamaURL := fs.String("ollama", "", "")
	demo := fs.Bool("demo", false, "")
	profileName := fs.String("profile", "", "")
	model := fs.String("model", "", "")
	resume := fs.Bool("resume", false, "")
	endpoint := fs.String("endpoint", "", "")
	forceTLS := fs.Bool("tls", false, "")
	noDiscovery := fs.Bool("no-discovery", false, "")
	noTools := fs.Bool("no-tools", false, "")
	permissions := fs.String("permissions", "", "")
	yolo := fs.Bool("yolo", false, "")
	sets := setFlag{}
	fs.Var(sets, "set", "")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	mode, err := permissionMode(*permissions, *yolo)
	if err != nil {
		return err
	}

	if *demo {
		return runDemoChat(*model, *noTools, mode)
	}

	wantLocal := wantsLocal(*local, *ollamaURL)
	if err := rejectLocalMix(wantLocal, *profileName, *endpoint, *forceTLS, *noDiscovery); err != nil {
		return err
	}

	target, err := resolveTarget(*profileName, wantLocal)
	if err != nil {
		return err
	}
	if target.session, err = sessionFor(sets, target, *ollamaURL); err != nil {
		return err
	}
	// The engine check happens out here, before the interface takes the
	// screen, so a missing engine is a message you can read rather than a
	// flash behind the opening.
	if err := target.prepare(*ollamaURL); err != nil {
		return err
	}

	// Connecting happens inside the interface, behind the opening animation:
	// racing routes and waiting on an mDNS scan is the slow part of a cold
	// start, and a blank terminal for those seconds reads as a hang. A local
	// engine is already known to be there; what remains is the in-process gateway.
	var gate localGate
	defer gate.Close()
	connect := func(ctx context.Context) (*client.Client, error) {
		c, stop, err := target.dial(ctx, *ollamaURL, *model, buildVersion(), client.Options{
			ForceEndpoint: *endpoint,
			ForceTLS:      *forceTLS,
			SkipDiscovery: *noDiscovery,
		})
		if err != nil {
			return nil, err
		}
		gate.Hold(stop)
		return c, nil
	}

	store, err := session.NewStore()
	if err != nil {
		return err
	}

	sess, err := pickSession(store, target.profile, *resume)
	if err != nil {
		return err
	}
	if *model != "" {
		sess.Model = *model
	}

	ui := tui.New(connect, store, target.profiles, target.profile.Name, sess)
	if err := workHere(ui, *noTools, mode); err != nil {
		return err
	}
	defer giveComputer(ui)()
	// Mouse cell motion is what makes the wheel scroll the transcript and
	// drag-selection possible. The terminal's own click-drag selection is
	// captured as a consequence, so the interface provides its own: drag to
	// highlight, release to copy. Most terminals still offer theirs while a
	// modifier is held.
	if _, err := tea.NewProgram(ui, tea.WithAltScreen(), tea.WithMouseCellMotion()).Run(); err != nil {
		return fmt.Errorf("chat interface: %w", err)
	}
	// A connection failure ends the session, and a chat that could not be saved
	// on the way out has no status bar left to say so; both are reported out
	// here, where they can be printed in full.
	return ui.Err()
}

// pickSession decides which conversation to open.
//
// A new chat is the default rather than resuming the last one. Silently
// reattaching old history would let an unrelated question inherit context the
// user has forgotten about — and pay for those tokens. --resume and ctrl+s make
// history available when it is actually wanted.
func pickSession(store *session.Store, profile *config.Profile, resume bool) (*session.Session, error) {
	if resume {
		sessions, err := store.List()
		if err != nil {
			return nil, err
		}
		for _, s := range sessions {
			if s.Server == profile.Name {
				return s, nil
			}
		}
		fmt.Fprintln(os.Stderr, "no previous chat for this server — starting a new one")
	}

	sess := session.New(profile.Model, profile.Name)
	sess.System = profile.System
	return sess, nil
}

// contextWithTimeout is a small helper for the one-shot commands.
func contextWithTimeout(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}

// runDemoChat opens the interface against an in-process canned server, so it
// can be looked at with no gateway, no ollama, and no network.
//
// Sessions go to a throwaway directory rather than the real one: poking at a
// demo should not leave fake conversations mixed in with genuine history.
func runDemoChat(model string, noTools bool, mode agent.Mode) error {
	c, stop, err := client.NewDemo()
	if err != nil {
		return err
	}
	defer stop()

	cleanup, err := demoSandbox()
	if err != nil {
		return err
	}
	defer cleanup()

	store, err := session.NewStore()
	if err != nil {
		return err
	}
	seedDemoSessions(store)

	sess := session.New(c.Profile().Model, "demo")
	if model != "" {
		sess.Model = model
	}

	profiles := &config.Profiles{Entries: map[string]*config.Profile{}}
	ui := tui.New(tui.Connected(c), store, profiles, "demo", sess)
	if err := workHere(ui, noTools, mode); err != nil {
		return err
	}
	if _, err := tea.NewProgram(ui, tea.WithAltScreen(), tea.WithMouseCellMotion()).Run(); err != nil {
		return fmt.Errorf("chat interface: %w", err)
	}
	return ui.Err()
}

// workHere gives the model the folder chat was started in.
func workHere(ui *tui.Model, noTools bool, mode agent.Mode) error {
	if noTools {
		return nil
	}
	dir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("find the current folder: %w", err)
	}
	ui.SetPermissions(mode)
	return ui.WithWorkspace(dir)
}

// giveComputer finds bangboo and gives the chat a computer of its own,
// started only when the model first reaches for its desk. The desk is named
// after the folder, and closed when the chat ends.
// What it returns closes the desk the chat left running and stops bangboo.
func giveComputer(ui *tui.Model) func() {
	setup, _, err := computer.Find()
	if err != nil {
		why := "no computer: install bangboo (phaethon install) and give it a hollow host — alpaca computer says more"
		if !errors.Is(err, computer.ErrNotSetUp) {
			why = err.Error()
		}
		ui.WithComputer(nil, why)
		return func() {}
	}
	dir, _ := os.Getwd()
	c := computer.New(setup, computer.DeskName(dir))
	ui.WithComputer(c, "")
	return func() {
		defer c.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		closed, err := c.Finish(ctx)
		switch {
		case err != nil:
			fmt.Fprintf(os.Stderr, "the model's desk may still be running on its host (%v): alpaca computer lists it\n", err)
		case closed != "":
			fmt.Fprintf(os.Stderr, "closed the model's desk, %s\n", closed)
		}
	}
}

// permissionMode reads --permissions and --yolo.
func permissionMode(name string, yolo bool) (agent.Mode, error) {
	if yolo {
		if name != "" && name != string(agent.Yolo) {
			return "", fmt.Errorf("--yolo and --permissions %s disagree; pick one", name)
		}
		return agent.Yolo, nil
	}
	return agent.ParseMode(name)
}

// demoSandbox points ALPACA_HOME at a throwaway directory so demo sessions
// never mix into real history. ALPACA_HOME is what config.Dir honours, so
// this redirects the session store without threading a path anywhere. The
// returned cleanup restores the environment and deletes the sandbox.
func demoSandbox() (func(), error) {
	sandbox, err := os.MkdirTemp("", "alpaca-demo-*")
	if err != nil {
		return nil, fmt.Errorf("create demo sandbox: %w", err)
	}
	previous, hadPrevious := os.LookupEnv("ALPACA_HOME")
	os.Setenv("ALPACA_HOME", sandbox)
	return func() {
		if hadPrevious {
			os.Setenv("ALPACA_HOME", previous)
		} else {
			os.Unsetenv("ALPACA_HOME")
		}
		os.RemoveAll(sandbox)
	}, nil
}

// seedDemoSessions puts a couple of conversations in the sandbox so the saved
// chats picker has something to show.
func seedDemoSessions(store *session.Store) {
	samples := []struct {
		prompt, reply string
		age           time.Duration
	}{
		{"How do I reverse a string in Go?",
			"Convert to `[]rune` first, then swap from both ends inward.", 2 * time.Hour},
		{"Explain the difference between a slice and an array.",
			"An array has a fixed length that is part of its type. A slice is a view " +
				"onto an array: pointer, length, capacity.", 26 * time.Hour},
	}

	for _, s := range samples {
		sess := session.New("llama3.2:latest", "demo")
		sess.Append(client.Message{Role: client.RoleUser, Content: s.prompt})
		sess.Append(client.Message{Role: client.RoleAssistant, Content: s.reply})
		sess.Updated = time.Now().Add(-s.age)
		_ = store.Save(sess)
	}
}
