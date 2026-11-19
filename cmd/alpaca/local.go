package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/config"
	"github.com/justin06lee/alpaca/internal/ollama"
)

// localProfileID is the stable id of the on-this-machine profile. Ids minted
// for a real server are 12 hex characters, so this cannot collide with one.
const localProfileID = "local"

// wantsLocal reports whether the flags ask for the daemon on this machine.
// A bare --ollama URL is that request: there is nothing else it could mean.
func wantsLocal(local bool, ollamaURL string) bool {
	return local || ollamaURL != ""
}

// rejectLocalMix reports flags that only make sense for a linked server when
// the invocation is aimed at the local daemon.
func rejectLocalMix(wantLocal bool, profile, endpoint string, forceTLS, noDiscovery bool) error {
	if !wantLocal {
		return nil
	}
	switch {
	case profile != "":
		return errors.New("--local uses the ollama daemon on this machine; --profile selects a linked server — pass one of them")
	case endpoint != "" || forceTLS || noDiscovery:
		return errors.New("--local uses the ollama daemon on this machine, so --endpoint, --tls, and --no-discovery do not apply")
	default:
		return nil
	}
}

// target is where a client command will send its prompts.
type target struct {
	profiles *config.Profiles
	profile  *config.Profile
	local    bool
	// implicit is a local target chosen because nothing is linked yet, rather
	// than because the user passed --local. A failure then has to mention
	// linking too, or it reads as "you must install ollama" to someone who
	// was trying to reach another machine.
	implicit bool
}

// resolveTarget decides between a linked server and the local daemon.
//
// It does not touch the network. prepare does, and only for a local target,
// so a remote chat never waits on a daemon this machine may not have.
func resolveTarget(profileName string, wantLocal bool) (*target, error) {
	profiles, err := config.LoadProfiles()
	if err != nil {
		return nil, err
	}
	if wantLocal {
		return &target{profiles: profiles, local: true}, nil
	}
	if profileName != "" {
		prof, err := profiles.Get(profileName)
		if err != nil {
			return nil, err
		}
		return &target{profiles: profiles, profile: prof, local: prof.Local}, nil
	}
	if len(profiles.Entries) == 0 {
		return &target{profiles: profiles, local: true, implicit: true}, nil
	}
	prof, err := profiles.Get("")
	if err != nil {
		return nil, err
	}
	return &target{profiles: profiles, profile: prof, local: prof.Local}, nil
}

// prepare confirms a local daemon is actually up and records the profile that
// remembers which model was picked. A remote target is already complete.
func (t *target) prepare(ollamaURL string) error {
	if !t.local {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if _, _, err := client.ProbeOllama(ctx, ollamaURL); err != nil {
		return explainLocal(err, t.implicit)
	}

	profiles, prof, err := ensureLocalProfile()
	if err != nil {
		return err
	}
	t.profiles = profiles
	t.profile = prof
	return nil
}

// dial opens the connection. For a local target the gateway lives in this
// process; stop shuts it down. For a linked server stop is a no-op.
func (t *target) dial(ctx context.Context, ollamaURL, model, version string, opts client.Options) (*client.Client, func(), error) {
	if !t.local {
		c, err := client.Connect(ctx, t.profile, opts)
		if err != nil {
			return nil, nil, err
		}
		if err := c.RememberRoute(t.profiles); err != nil {
			return nil, nil, err
		}
		return c, func() {}, nil
	}

	def := model
	if def == "" && t.profile != nil {
		def = t.profile.Model
	}
	c, stop, err := client.NewLocal(ctx, client.LocalOptions{
		OllamaURL: ollamaURL,
		Model:     def,
		Version:   version,
		Profile:   t.profile,
	})
	if err != nil {
		return nil, nil, explainLocal(err, t.implicit)
	}
	if stop == nil {
		stop = func() {}
	}
	return c, stop, nil
}

// connectNow resolves, prepares, and dials. The one-shot commands use it; the
// chat interface dials later, behind its opening animation.
func connectNow(profileName string, wantLocal bool, ollamaURL, model, version string, opts client.Options) (*target, *client.Client, func(), error) {
	t, err := resolveTarget(profileName, wantLocal)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := t.prepare(ollamaURL); err != nil {
		return nil, nil, nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, stop, err := t.dial(ctx, ollamaURL, model, version, opts)
	if err != nil {
		return nil, nil, nil, err
	}
	return t, c, stop, nil
}

func explainLocal(err error, implicit bool) error {
	if err == nil || !implicit {
		return err
	}
	return fmt.Errorf("%w\n\nNothing is linked yet either. To use a model on another machine, run `alpaca serve` there and `alpaca link` the connect string it prints.", err)
}

func warnNoModels(models []ollama.Model) {
	if len(models) == 0 {
		fmt.Fprintln(os.Stderr, "warning: ollama has no models installed — run `ollama pull llama3.2` first")
	}
}

// preferLinkedDefault points the default at a server that was just linked when
// the current default is only the local daemon.
//
// Chatting locally records a profile so the model choice sticks, and the first
// profile becomes the default. Without this, the next plain `alpaca chat`
// after `alpaca link` would keep talking to localhost and the connect string
// the user just pasted would look like it did nothing.
func preferLinkedDefault(p *config.Profiles, linked *config.Profile) {
	if p == nil || linked == nil || p.Default == "" || p.Default == linked.Name {
		return
	}
	cur := p.Entries[p.Default]
	if cur != nil && cur.Local {
		p.Default = linked.Name
	}
}

// ensureLocalProfile returns the profile that remembers local model choices,
// creating it the first time a local chat succeeds.
//
// It must not become the default when a linked server already is: `--local`
// is an opt-in beside that server, and stealing the default would make the
// next plain `alpaca chat` ignore the machine the user went to the trouble
// of linking.
func ensureLocalProfile() (*config.Profiles, *config.Profile, error) {
	profiles, err := config.LoadProfiles()
	if err != nil {
		return nil, nil, err
	}
	if prof, ok := profiles.LocalEntry(); ok {
		return profiles, prof, nil
	}

	profiles, err = config.UpdateProfiles(func(p *config.Profiles) error {
		if _, ok := p.LocalEntry(); ok {
			return nil
		}
		p.Add(&config.Profile{ID: localProfileID, Name: "local", Local: true})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	prof, ok := profiles.LocalEntry()
	if !ok {
		return nil, nil, errors.New("local profile was not recorded")
	}
	return profiles, prof, nil
}

// localGate shuts an in-process gateway down when the command returns.
//
// The chat interface dials from a goroutine while the opening plays, and the
// user can quit before that dial finishes. Hold and Close therefore tolerate
// either order: a gateway that comes up after the command has already decided
// to leave is shut down immediately, instead of being orphaned.
type localGate struct {
	mu     sync.Mutex
	stop   func()
	closed bool
}

func (g *localGate) Hold(stop func()) {
	if stop == nil {
		return
	}
	g.mu.Lock()
	closed := g.closed
	if !closed {
		g.stop = stop
	}
	g.mu.Unlock()
	if closed {
		stop()
	}
}

func (g *localGate) Close() {
	g.mu.Lock()
	g.closed = true
	stop := g.stop
	g.stop = nil
	g.mu.Unlock()
	if stop != nil {
		stop()
	}
}
