package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/justin06lee/alpaca/internal/catalog"
	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/engine"
	"github.com/justin06lee/alpaca/internal/models"
	"github.com/justin06lee/alpaca/internal/searxng"
	"github.com/justin06lee/alpaca/internal/settings"
)

func installUsage(w io.Writer) {
	fmt.Fprint(w, strings.TrimLeft(`
alpaca install — get a model, or the engine that runs them

  alpaca install engine                      llama.cpp, which runs the models
  alpaca install search                      web search: a private SearXNG on
                                             this machine, started when needed
  alpaca install llama3.2                    from Ollama's library, or linked
                                             straight from ~/.ollama if it is there
  alpaca install nanbeige/Nanbeige4.3-3B:bf16
  alpaca install hf:bartowski/Qwen3-8B-GGUF  from Hugging Face (picks Q4_K_M)
  alpaca install hf:owner/repo:Q8_0          a specific quantization
  alpaca install https://host/model.gguf     any GGUF file on the web
  alpaca install ./model.gguf                a GGUF file on this machine
  alpaca install --from-ollama               every model Ollama has on this machine

  --name NAME      install under this name instead
  --profile NAME   install on that linked server instead of this machine
  --from-ollama    link every model in Ollama's store (OLLAMA_MODELS or
                   ~/.ollama/models); nothing is downloaded or copied
  --no-engine      do not fetch the engine along with a first model

Models already on this machine are hard-linked, so they take no extra space
and keep working if Ollama is uninstalled. Downloads resume where they
stopped and are checked against the source's SHA-256. Set HF_TOKEN for
gated Hugging Face repositories; it is sent to Hugging Face only.

`, "\n"))
}

func runInstall(args []string) error {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	fs.Usage = func() { installUsage(fs.Output()) }
	name := fs.String("name", "", "")
	profileName := fs.String("profile", "", "")
	fromOllama := fs.Bool("from-ollama", false, "")
	noEngine := fs.Bool("no-engine", false, "")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	refs := fs.Args()
	if *fromOllama {
		if len(refs) > 0 || *name != "" {
			return usageMistake(fs, "--from-ollama installs everything Ollama has; it takes no model names")
		}
	} else if len(refs) == 0 {
		return usageMistake(fs, "name a model to install, or `engine`")
	}
	if *name != "" && len(refs) > 1 {
		return usageMistake(fs, "--name only works with a single model")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *profileName != "" {
		if *fromOllama || *name != "" {
			return usageMistake(fs, "--from-ollama and --name only work on this machine")
		}
		return installRemote(ctx, *profileName, refs)
	}

	store, err := models.OpenDefault()
	if err != nil {
		return err
	}
	if *fromOllama {
		return importOllama(ctx, store, *noEngine)
	}

	var failed []string
	installedModel := false
	for _, ref := range refs {
		if strings.EqualFold(ref, "engine") || strings.EqualFold(ref, "llama.cpp") {
			if err := installEngine(ctx); err != nil {
				return err
			}
			continue
		}
		if isSearchRef(ref) {
			if err := installSearch(ctx); err != nil {
				return err
			}
			continue
		}
		m, already, err := installOne(ctx, store, ref, *name)
		if err != nil {
			if ctx.Err() != nil {
				return errors.New("install interrupted — run it again to resume")
			}
			fmt.Fprintf(os.Stderr, "alpaca: %s: %v\n", ref, err)
			failed = append(failed, ref)
			continue
		}
		installedModel = true
		if !already {
			reportInstalled(m)
		}
	}
	if installedModel && !*noEngine {
		if err := ensureEngine(ctx); err != nil {
			return err
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("could not install %s", strings.Join(failed, ", "))
	}
	return nil
}

func usageMistake(fs *flag.FlagSet, msg string) error {
	fmt.Fprintln(os.Stderr, msg)
	fmt.Fprintln(os.Stderr)
	fs.SetOutput(os.Stderr)
	fs.Usage()
	return fmt.Errorf("%w: %s", errUsage, msg)
}

func installOne(ctx context.Context, store *models.Store, ref, name string) (*models.Model, bool, error) {
	if name == "" {
		if install, as, size, ok := fromCatalog(ctx, ref); ok {
			if !fitsHere(as, size) {
				return nil, false, errNotFitting
			}
			fmt.Printf("installing %s  %s\n", as, stylesFor(os.Stdout).muted.Render("from "+install))
			ref, name = install, as
		} else {
			fmt.Printf("installing %s\n", ref)
		}
	} else {
		fmt.Printf("installing %s\n", ref)
	}
	p := newProgressPrinter(os.Stdout)
	m, err := store.Install(ctx, ref, models.InstallOptions{
		Name:       name,
		Progress:   p.report,
		UserAgent:  "alpaca/" + buildVersion(),
		AllowFiles: true,
	})
	p.finish(err)
	return m, p.upToDate, err
}

func reportInstalled(m *models.Model) {
	detail := []string{}
	if m.ParameterSize != "" {
		detail = append(detail, m.ParameterSize)
	}
	if m.Quantization != "" {
		detail = append(detail, m.Quantization)
	}
	detail = append(detail, client.HumanBytes(m.Size))
	if m.Kind == models.KindEmbedding {
		detail = append(detail, "embedding")
	}
	line := fmt.Sprintf("installed %s · %s", m.Name, strings.Join(detail, " · "))
	if m.Linked {
		line += " · linked, no extra disk used"
	}
	fmt.Println(line)
}

// ensureEngine fetches the engine after a first model, so one command gets
// someone from nothing to chatting. It was a download they asked for; the
// engine is what makes it usable.
func ensureEngine(ctx context.Context) error {
	if _, _, err := engine.Locate(); err == nil {
		return nil
	}
	fmt.Printf("the engine is not installed yet — fetching llama.cpp %s (%s) to run it\n", engine.Release, engine.Build)
	return installEngine(ctx)
}

func installEngine(ctx context.Context) error {
	if engine.Installed() {
		binary, _, _ := engine.Locate()
		fmt.Printf("llama.cpp %s is already installed (%s)\n", engine.Build, binary)
		return nil
	}
	fmt.Printf("installing llama.cpp %s (%s)\n", engine.Release, engine.Build)
	p := newProgressPrinter(os.Stdout)
	binary, err := engine.Install(ctx, "alpaca/"+buildVersion(), p.report)
	p.finish(err)
	if err != nil {
		if ctx.Err() != nil {
			return errors.New("install interrupted — run it again to resume")
		}
		return fmt.Errorf("install the engine: %w", err)
	}
	version, err := engine.BinaryVersion(binary)
	if err != nil {
		return fmt.Errorf("the engine installed but does not run: %w", err)
	}
	fmt.Printf("installed llama.cpp %s · %s\n", version, binary)
	if custom := os.Getenv("ALPACA_ENGINE"); custom != "" {
		fmt.Printf("note: ALPACA_ENGINE=%s is set, and takes precedence over this install\n", custom)
	}
	return nil
}

// isSearchRef reports a request for web search rather than a model.
func isSearchRef(ref string) bool {
	switch strings.ToLower(ref) {
	case "search", "web-search", "websearch", "searxng":
		return true
	}
	return false
}

func installSearch(ctx context.Context) error {
	if searxng.Installed() {
		fmt.Println("web search is already installed")
		return nil
	}
	fmt.Println("installing web search: uv, a Python of its own, and SearXNG — a few hundred MB, a few minutes")
	p := newProgressPrinter(os.Stdout)
	err := searxng.Install(ctx, "alpaca/"+buildVersion(), p.report)
	p.finish(err)
	if err != nil {
		if ctx.Err() != nil {
			return errors.New("install interrupted — run it again to continue")
		}
		return fmt.Errorf("install web search: %w", err)
	}
	dir, _ := searxng.Dir()
	fmt.Printf("installed web search · %s\n", dir)
	fmt.Println("alpaca serve and alpaca chat use it from now on; it starts on the first search")
	return nil
}

// importOllama links every model in Ollama's store.
func importOllama(ctx context.Context, store *models.Store, noEngine bool) error {
	dir := models.OllamaDir()
	found, err := models.ListOllama(dir)
	if err != nil {
		return err
	}
	if len(found) == 0 {
		fmt.Printf("no Ollama models found in %s\n", dir)
		return nil
	}
	fmt.Printf("found %d model(s) in %s\n", len(found), dir)
	imported := 0
	for i, om := range found {
		if !om.Supported {
			fmt.Printf("[%d/%d] skipping %s: %s\n", i+1, len(found), om.Name, om.Reason)
			continue
		}
		fmt.Printf("[%d/%d] %s\n", i+1, len(found), om.Name)
		p := newProgressPrinter(os.Stdout)
		m, err := store.Install(ctx, om.Name, models.InstallOptions{
			Progress:  p.report,
			UserAgent: "alpaca/" + buildVersion(),
			Offline:   true,
			OllamaDir: dir,
		})
		p.finish(err)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			fmt.Printf("      could not import %s: %v\n", om.Name, err)
			continue
		}
		imported++
		if !p.upToDate {
			reportInstalled(m)
		}
	}
	if imported > 0 && !noEngine {
		return ensureEngine(ctx)
	}
	return nil
}

// installRemote has a linked server install the models itself.
func installRemote(ctx context.Context, profileName string, refs []string) error {
	t, err := resolveTarget(profileName, false)
	if err != nil {
		return err
	}
	dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	c, stop, err := t.dial(dialCtx, "", "", buildVersion(), client.Options{})
	cancel()
	if err != nil {
		return err
	}
	defer stop()
	for _, ref := range refs {
		fmt.Printf("installing %s on %s\n", ref, profileName)
		p := newProgressPrinter(os.Stdout)
		m, err := c.Pull(ctx, ref, func(pp client.PullProgress) {
			p.report(models.Progress{Status: pp.Status, File: pp.File, Completed: pp.Completed, Total: pp.Total})
		})
		p.finish(err)
		if err != nil {
			return fmt.Errorf("%s: %w", ref, err)
		}
		line := fmt.Sprintf("installed %s on %s · %s", m.Name, profileName, client.HumanBytes(m.Size))
		if m.Linked {
			line += " · linked, no extra disk used"
		}
		fmt.Println(line)
	}
	return nil
}

func runRemove(args []string) error {
	fs := flag.NewFlagSet("remove", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), strings.TrimLeft(`
alpaca remove — uninstall models

  alpaca remove llama3.2 hf.co/bartowski/Qwen3-8B-GGUF:Q4_K_M

  --profile NAME   remove from that linked server instead of this machine

A model linked from Ollama's store is only unlinked; Ollama keeps its copy.

`, "\n"))
	}
	profileName := fs.String("profile", "", "")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return usageMistake(fs, "name a model to remove")
	}

	if *profileName != "" {
		t, err := resolveTarget(*profileName, false)
		if err != nil {
			return err
		}
		ctx, cancel := contextWithTimeout(30 * time.Second)
		defer cancel()
		c, stop, err := t.dial(ctx, "", "", buildVersion(), client.Options{})
		if err != nil {
			return err
		}
		defer stop()
		for _, name := range fs.Args() {
			if err := c.RemoveModel(ctx, name); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			fmt.Printf("removed %s from %s\n", name, *profileName)
		}
		return nil
	}

	store, err := models.OpenDefault()
	if err != nil {
		return err
	}
	for _, name := range fs.Args() {
		if isSearchRef(name) {
			if err := searxng.Remove(); err != nil {
				return err
			}
			fmt.Println("removed web search")
			continue
		}
		m, err := store.Remove(name)
		if err != nil {
			return err
		}
		forgetLocalSettings(m.Name)
		if m.Linked {
			fmt.Printf("removed %s (the original file it was linked from is untouched)\n", m.Name)
		} else {
			fmt.Printf("removed %s, freeing %s\n", m.Name, client.HumanBytes(m.Size))
		}
	}
	return nil
}

// forgetLocalSettings drops a removed model's own settings on this machine.
// Failing to is not worth failing the removal over.
func forgetLocalSettings(name string) {
	st, err := settings.OpenDefault()
	if err != nil {
		return
	}
	_, _ = st.Update(func(f *settings.File) error {
		f.ForgetModel(name)
		return nil
	})
}

// fromCatalog looks a bare name up in alpaca's model catalogue. A name the
// catalogue does not have, or a catalogue that cannot be reached, leaves the
// reference to install as it is — from the Ollama library, for a bare name.
func fromCatalog(ctx context.Context, ref string) (install, name string, size int64, ok bool) {
	if !catalog.Candidate(ref) {
		return "", "", 0, false
	}
	c, err := catalog.Load(ctx, "alpaca/"+buildVersion())
	if err != nil {
		return "", "", 0, false
	}
	e, quant, found := c.Find(ref)
	if !found {
		return "", "", 0, false
	}
	for _, q := range e.Quants {
		if q.Quant == quant {
			size = q.Size
		}
	}
	return e.Ref(quant), e.InstallName(quant), size, true
}

// errNotFitting is an install the user turned down for being too big.
var errNotFitting = errors.New("not installed: too big for this machine's memory")

// fitsHere checks a model's size against this machine's memory before
// downloading it. A model larger than the memory cannot run here, and the
// download alone can be a hundred gigabytes: on a terminal the user says
// whether to go ahead; anywhere else a warning is printed and it goes ahead.
func fitsHere(name string, size int64) bool {
	ram := machineMemory()
	if ram <= 0 || size <= 0 || size < ram*9/10 {
		return true
	}
	st := stylesFor(os.Stderr)
	fmt.Fprintf(os.Stderr, "%s %s is %s, and this machine has %s of memory: it will not fit, and runs very slowly if at all.\n",
		st.bad.Render("!"), name, client.HumanBytes(size), client.HumanBytes(ram))
	fmt.Fprintf(os.Stderr, "  A smaller quantization or a smaller model will run: see %s\n", st.muted.Render("https://justin06lee.github.io/alpaca"))
	if !isTerminal(os.Stdin) || !isTerminal(os.Stderr) {
		return true
	}
	fmt.Fprint(os.Stderr, "  download it anyway? [y/N] ")
	var answer string
	fmt.Scanln(&answer)
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(answer)), "y")
}
