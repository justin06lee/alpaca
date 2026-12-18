package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"

	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/models"
)

func runUsage(w io.Writer) {
	fmt.Fprint(w, strings.TrimLeft(`
alpaca run — install a model if it is missing, then chat with it

  alpaca run qwen3-8b                    open the chat on it
  alpaca run qwen3-8b "why is the sky blue?"
                                         answer once and exit
  alpaca run qwen3-8b:q8_0               a quantization other than the default

NAME is a name from the catalogue (https://justin06lee.github.io/alpaca),
or anything alpaca install takes: hf.co/owner/repo:Q4_K_M, a URL, a file,
or a name from the Ollama library.

  --set KEY=VALUE      a llama.cpp setting for this run (repeatable)
  --local              this machine, even when a server is linked
  --profile NAME       install and run on a linked server
  --permissions MODE   what the model may do before asking (see chat --help)
  --yolo               nothing asks
  --no-tools           only talk

`, "\n"))
}

func runRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.Usage = func() { runUsage(fs.Output()) }
	local := fs.Bool("local", false, "")
	profileName := fs.String("profile", "", "")
	permissions := fs.String("permissions", "", "")
	yolo := fs.Bool("yolo", false, "")
	noTools := fs.Bool("no-tools", false, "")
	sets := setFlag{}
	fs.Var(sets, "set", "")
	flags, pos := separateFlags(fs, args)
	if err := parseFlags(fs, flags); err != nil {
		return err
	}
	if len(pos) == 0 {
		return usageMistake(fs, "name a model: alpaca run qwen3-8b")
	}
	if *local && *profileName != "" {
		return usageMistake(fs, "--local and --profile pick different machines; use one")
	}
	ref, prompt := pos[0], strings.Join(pos[1:], " ")

	t, err := resolveTarget(*profileName, *local)
	if err != nil {
		return err
	}
	if _, err := sessionFor(sets, t, ""); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	name, err := ensureInstalled(ctx, t, ref)
	stop()
	if err != nil {
		return err
	}

	// Hand over to chat or ask, with the same choices.
	pass := []string{"--model", name}
	if t.local {
		pass = append(pass, "--local")
	} else {
		pass = append(pass, "--profile", t.profile.Name)
	}
	keys := make([]string, 0, len(sets))
	for k := range sets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		pass = append(pass, "--set", k+"="+sets[k])
	}
	if prompt != "" {
		return runAsk(append(pass, "--", prompt))
	}
	if *permissions != "" {
		pass = append(pass, "--permissions", *permissions)
	}
	if *yolo {
		pass = append(pass, "--yolo")
	}
	if *noTools {
		pass = append(pass, "--no-tools")
	}
	return runChat(pass)
}

// ensureInstalled finds ref among the target's models, installing it when it
// is not there, and returns its installed name.
func ensureInstalled(ctx context.Context, t *target, ref string) (string, error) {
	if !t.local {
		return ensureRemote(ctx, t, ref)
	}
	store, err := models.OpenDefault()
	if err != nil {
		return "", err
	}
	if m, err := store.Get(ref); err == nil {
		return m.Name, ensureEngine(ctx)
	}
	// Installed earlier under its catalogue name, like qwen3-8b for
	// qwen3-8b:q4_k_m when that is the default.
	if _, as, _, ok := fromCatalog(ctx, ref); ok {
		if m, err := store.Get(as); err == nil {
			return m.Name, ensureEngine(ctx)
		}
	}
	m, _, err := installOne(ctx, store, ref, "")
	if err != nil {
		if ctx.Err() != nil {
			return "", errors.New("install interrupted — run it again to resume")
		}
		return "", err
	}
	reportInstalled(m)
	if err := ensureEngine(ctx); err != nil {
		return "", err
	}
	fmt.Println()
	return m.Name, nil
}

func ensureRemote(ctx context.Context, t *target, ref string) (string, error) {
	c, stop, err := t.dial(ctx, "", "", buildVersion(), client.Options{})
	if err != nil {
		return "", err
	}
	defer stop()
	list, err := c.Models(ctx)
	if err != nil {
		return "", err
	}
	for _, m := range list {
		if m.ID == ref || strings.EqualFold(m.ID, ref) || m.ID == ref+":latest" {
			return m.ID, nil
		}
	}
	fmt.Printf("installing %s on %s\n", ref, t.profile.Name)
	p := newProgressPrinter(os.Stdout)
	m, err := c.Pull(ctx, ref, func(pp client.PullProgress) {
		p.report(models.Progress{Status: pp.Status, File: pp.File, Completed: pp.Completed, Total: pp.Total})
	})
	p.finish(err)
	if err != nil {
		return "", err
	}
	fmt.Printf("  %s %s is ready on %s\n\n", stylesFor(os.Stdout).accent.Render("✓"), m.Name, t.profile.Name)
	return m.Name, nil
}
