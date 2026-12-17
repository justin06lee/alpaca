package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/justin06lee/alpaca/internal/client"
	"github.com/justin06lee/alpaca/internal/config"
	"github.com/justin06lee/alpaca/internal/discovery"
	"github.com/justin06lee/alpaca/internal/engine"
	"github.com/justin06lee/alpaca/internal/models"
)

// runAsk answers a single prompt and prints it to stdout.
//
// Output is plain text with no terminal styling so it composes with pipes:
// `alpaca ask "..." | pbcopy` and `... > notes.md` both do the obvious thing.
func runAsk(args []string) error {
	fs := flag.NewFlagSet("ask", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), strings.TrimLeft(`
alpaca ask — one-shot question, answer printed to stdout

  alpaca ask "why is the sky blue?"
  cat error.log | alpaca ask "what went wrong here?"

  --local          use the models on this machine
  --ollama URL     use an Ollama daemon's models instead of alpaca's engine
  --profile NAME   which linked server to use
  --model NAME     model to use (default: the server's first, or the local one)
  --system TEXT    system prompt
  --temperature N  sampling temperature
  --set KEY=VALUE  a llama.cpp setting for this run, like --set ctx=32768
                   (repeatable; alpaca config lists them)

With nothing linked, ask uses the models on this machine.

`, "\n"))
	}
	local := fs.Bool("local", false, "")
	ollamaURL := fs.String("ollama", "", "")
	profileName := fs.String("profile", "", "")
	model := fs.String("model", "", "")
	system := fs.String("system", "", "")
	temperature := fs.Float64("temperature", -1, "")
	sets := setFlag{}
	fs.Var(sets, "set", "")
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	prompt, err := readPrompt(fs.Args())
	if err != nil {
		return err
	}

	wantLocal := wantsLocal(*local, *ollamaURL)
	if err := rejectLocalMix(wantLocal, *profileName, "", false, false); err != nil {
		return err
	}

	target, c, stop, err := connectNow(*profileName, wantLocal, *ollamaURL, *model, buildVersion(), client.Options{}, sets)
	if err != nil {
		return err
	}
	defer stop()

	chosen := *model
	if chosen == "" && target.profile != nil {
		chosen = target.profile.Model
	}
	if chosen == "" {
		ctx, cancel := contextWithTimeout(15 * time.Second)
		models, err := c.Models(ctx)
		cancel()
		if err != nil {
			return err
		}
		if len(models) == 0 {
			if target.local {
				return errors.New(noLocalModels(*ollamaURL != ""))
			}
			return errors.New("the server has no models installed")
		}
		chosen = models[0].ID
	}

	messages := []client.Message{}
	if *system != "" {
		messages = append(messages, client.Message{Role: client.RoleSystem, Content: *system})
	}
	messages = append(messages, client.Message{Role: client.RoleUser, Content: prompt})

	req := client.ChatRequest{Model: chosen, Messages: messages}
	if *temperature >= 0 {
		req.Temperature = temperature
	}

	// No timeout on the whole generation: a long answer is not an error.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	return printReply(os.Stdout, func(onChunk func(client.Chunk) error) error {
		return c.Chat(ctx, req, onChunk)
	})
}

// printReply writes a streamed reply to w as it arrives, then ends the line.
//
// The newline is only owed when something was printed. A call that fails
// before the first token used to leave a lone newline behind: an empty line
// for whatever was reading the pipe, and a one-byte file after
// `alpaca ask … > out.txt`. A reply that breaks off partway still has its
// line ended, so the error that follows starts on its own.
func printReply(w io.Writer, chat func(onChunk func(client.Chunk) error) error) error {
	wrote := false
	err := chat(func(ch client.Chunk) error {
		if ch.Content != "" {
			fmt.Fprint(w, ch.Content)
			wrote = true
		}
		return nil
	})
	if wrote {
		fmt.Fprintln(w)
	}
	return err
}

func readPrompt(args []string) (string, error) {
	inline := strings.TrimSpace(strings.Join(args, " "))

	var piped string
	if stat, err := os.Stdin.Stat(); err == nil && stat.Mode()&os.ModeCharDevice == 0 {
		data, err := io.ReadAll(io.LimitReader(os.Stdin, 8<<20))
		if err != nil {
			return "", fmt.Errorf("read stdin: %w", err)
		}
		piped = strings.TrimSpace(string(data))
	}

	switch {
	case inline != "" && piped != "":
		// Both given: the argument is the instruction, stdin is the material.
		return inline + "\n\n" + piped, nil
	case inline != "":
		return inline, nil
	case piped != "":
		return piped, nil
	default:
		return "", errors.New("no prompt given — try `alpaca ask \"your question\"`")
	}
}

func runModels(args []string) error {
	fs := flag.NewFlagSet("models", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), strings.TrimLeft(`
alpaca models — list models the target can run

  --local          list the models installed on this machine
  --ollama URL     list an Ollama daemon's models instead
  --profile NAME   which linked server to use

With nothing linked, models lists this machine's.

`, "\n"))
	}
	local := fs.Bool("local", false, "")
	ollamaURL := fs.String("ollama", "", "")
	profileName := fs.String("profile", "", "")
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	wantLocal := wantsLocal(*local, *ollamaURL)
	if err := rejectLocalMix(wantLocal, *profileName, "", false, false); err != nil {
		return err
	}

	t, err := resolveTarget(*profileName, wantLocal)
	if err != nil {
		return err
	}
	if t.local && *ollamaURL == "" {
		// The store is files on disk: listing it needs no engine running,
		// or even installed.
		return listStore(os.Stdout)
	}

	target, c, stop, err := connectNow(*profileName, wantLocal, *ollamaURL, "", buildVersion(), client.Options{}, nil)
	if err != nil {
		return err
	}
	defer stop()

	ctx, cancel := contextWithTimeout(20 * time.Second)
	defer cancel()

	list, err := c.Models(ctx)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		if target.local {
			fmt.Println(noLocalModels(true))
		} else {
			fmt.Println("no models installed — run `alpaca install --profile " + target.profile.Name + " llama3.2` from here")
		}
		return nil
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "MODEL\tPARAMS\tQUANT\tSIZE")
	for _, m := range list {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", m.ID, dash(m.ParameterSize), dash(m.Quantization), client.HumanBytes(m.Size))
	}
	return w.Flush()
}

// noLocalModels says how to get a first model.
func noLocalModels(viaOllama bool) string {
	if viaOllama {
		return "ollama has no models installed — run `ollama pull llama3.2`"
	}
	return "no models installed — run `alpaca install llama3.2`, or `alpaca install --from-ollama` to use the ones Ollama already has"
}

// listStore prints the models installed on this machine.
func listStore(out io.Writer) error {
	store, err := models.OpenDefault()
	if err != nil {
		return err
	}
	list, err := store.List()
	if err != nil {
		return err
	}
	if len(list) == 0 {
		fmt.Fprintln(out, noLocalModels(false))
		return nil
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "MODEL\tPARAMS\tQUANT\tSIZE\tKIND\tFROM")
	for _, m := range list {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", m.Name, dash(m.ParameterSize), dash(m.Quantization),
			client.HumanBytes(m.Size), m.Kind, sourceLabel(m))
	}
	return w.Flush()
}

// sourceLabel is where an installed model came from, in a word or two.
func sourceLabel(m *models.Model) string {
	kind, _, _ := strings.Cut(m.Source, ":")
	label := map[string]string{"ollama": "ollama", "hf": "hugging face", "file": "file"}[kind]
	if label == "" {
		label = "url"
	}
	if m.Linked {
		label += " (linked)"
	}
	return label
}

func runStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	printThisMachine(os.Stdout)

	profiles, err := config.LoadProfiles()
	if err != nil {
		return err
	}

	if reportServers(os.Stdout, profiles, statusBudget, client.Options{}) == 0 {
		fmt.Println("no remote servers linked.")
		fmt.Println("Run `alpaca serve` on the machine with the model, then paste what it prints:")
		fmt.Println("  alpaca link alpaca1:...")
	}
	return nil
}

// statusBudget is how long `alpaca status` gives each linked server to answer.
const statusBudget = 8 * time.Second

// serverStatus is what one linked server answered.
type serverStatus struct {
	name   string
	client *client.Client // nil when the server is unreachable
	info   *client.Info   // nil when it connected but would not describe itself
	err    error
}

// reportServers prints the status of every linked server to w, in name order,
// and returns how many there were.
//
// The servers are probed together, and each one's block is printed as soon as
// it and every block before it is ready. A server that answers at once is on
// screen at once, even while a later one is still running out its budget.
func reportServers(w io.Writer, profiles *config.Profiles, budget time.Duration, opts client.Options) int {
	var servers []*config.Profile
	for _, name := range profiles.Names() {
		profile := profiles.Entries[name]
		if profile.Local {
			// This machine is reported separately. Dialling this profile
			// as if it were a linked server would look for a route it has
			// never had.
			continue
		}
		servers = append(servers, profile)
	}

	for _, pending := range probeServers(servers, budget, opts) {
		status := <-pending
		status.write(w, status.name == profiles.Default)
		if status.client != nil {
			// Deliberately here and not in the probe: this takes the on-disk
			// lock, so it runs one server at a time. Later probes may still be
			// in flight, which is safe because it writes only this server's
			// entry and each probe was handed its own entry before it began.
			_ = status.client.RememberRoute(profiles)
		}
	}
	return len(servers)
}

// probeServers dials the servers all at once and returns one channel per
// server, in the order given, each delivering that server's answer when it is
// in.
//
// One after another, every unreachable server cost its whole budget before
// the next was even tried: three of them made `alpaca status` take 24 seconds
// to say so. Together they take as long as the slowest.
//
// The goroutines are given the profiles themselves, never the store they came
// from, so nothing here reads the shared map while the caller is using it.
func probeServers(servers []*config.Profile, budget time.Duration, opts client.Options) []<-chan serverStatus {
	pending := make([]<-chan serverStatus, len(servers))
	for i, profile := range servers {
		// Buffered, so a probe never waits on the reader to finish.
		answer := make(chan serverStatus, 1)
		pending[i] = answer
		go func() {
			ctx, cancel := contextWithTimeout(budget)
			defer cancel()

			status := serverStatus{name: profile.Name}
			status.client, status.err = client.Connect(ctx, profile, opts)
			if status.err == nil {
				// Best effort: a server that connects but will not describe
				// itself is still reachable.
				status.info, _ = status.client.Info(ctx)
			}
			answer <- status
		}()
	}
	return pending
}

// write prints one server's entry in the status listing.
func (s serverStatus) write(w io.Writer, isDefault bool) {
	marker := "  "
	if isDefault {
		marker = "* "
	}
	fmt.Fprintf(w, "%s%s\n", marker, s.name)

	if s.err != nil {
		fmt.Fprintf(w, "    unreachable\n")
		// The full route-by-route breakdown is long; indent it so the
		// listing stays scannable.
		for _, line := range strings.Split(s.err.Error(), "\n") {
			fmt.Fprintf(w, "    %s\n", strings.TrimSpace(line))
		}
		fmt.Fprintln(w)
		return
	}

	fmt.Fprintf(w, "    %s\n", s.client.Route().Describe())
	if s.info != nil {
		fmt.Fprintf(w, "    %s %s · %d models · alpaca %s\n",
			s.info.BackendName(), dash(s.info.BackendVersion()), s.info.Models, dash(s.info.Version))
	}
	fmt.Fprintln(w)
}

// printThisMachine reports the engine and the models installed here, and
// any Ollama models that could be brought over without a download.
func printThisMachine(w io.Writer) {
	fmt.Fprintln(w, "this machine")
	if binary, source, err := engine.Locate(); err != nil {
		fmt.Fprintln(w, "    engine  not installed — run `alpaca install engine`")
	} else {
		version, verr := engine.BinaryVersion(binary)
		if verr != nil {
			version = "does not run: " + verr.Error()
		}
		where := binary
		if source != "installed" {
			where += " (from " + source + ")"
		}
		fmt.Fprintf(w, "    engine  llama.cpp %s · %s\n", version, where)
	}

	store, err := models.OpenDefault()
	if err != nil {
		fmt.Fprintf(w, "    models  %v\n\n", err)
		return
	}
	list, _ := store.List()
	installed := map[string]bool{}
	for _, m := range list {
		installed[m.Name] = true
	}
	fmt.Fprintf(w, "    models  %d installed in %s\n", len(list), store.Dir())

	dir := models.OllamaDir()
	if found, err := models.ListOllama(dir); err == nil {
		waiting := 0
		for _, om := range found {
			if om.Supported && !installed[om.Name] {
				waiting++
			}
		}
		if waiting > 0 {
			fmt.Fprintf(w, "    ollama  %d more in %s — `alpaca install --from-ollama` links them, no download\n", waiting, dir)
		}
	}
	fmt.Fprintln(w)
}

func runProfiles(args []string) error {
	if len(args) == 0 {
		return listProfiles()
	}

	switch args[0] {
	case "help", "--help", "-help", "-h":
		// profiles takes subcommands rather than flags, so there is no flag
		// set to notice a request for help; without this it was answered with
		// `unknown subcommand "--help"`.
		profilesUsage(os.Stdout)
		return errHelp

	case "list":
		return listProfiles()

	case "remove", "rm":
		if len(args) < 2 {
			return profilesMistake(os.Stderr, "profiles "+args[0]+" needs the name of the profile to remove")
		}
		if _, err := config.UpdateProfiles(func(p *config.Profiles) error {
			if !p.Remove(args[1]) {
				return fmt.Errorf("no profile named %q", args[1])
			}
			return nil
		}); err != nil {
			return err
		}
		fmt.Printf("removed %q\n", args[1])
		return nil

	case "default":
		if len(args) < 2 {
			profiles, err := config.LoadProfiles()
			if err != nil {
				return err
			}
			fmt.Println(profiles.Default)
			return nil
		}
		if _, err := config.UpdateProfiles(func(p *config.Profiles) error {
			if _, ok := p.Entries[args[1]]; !ok {
				return fmt.Errorf("no profile named %q", args[1])
			}
			p.Default = args[1]
			return nil
		}); err != nil {
			return err
		}
		fmt.Printf("default is now %q\n", args[1])
		return nil

	default:
		return profilesMistake(os.Stderr, fmt.Sprintf("unknown subcommand %q", args[0]))
	}
}

// profilesMistake reports a misuse of `alpaca profiles` the way a bad flag is
// reported everywhere else: what was wrong and then the usage, on w, with an
// error that main turns into exit 2 without printing it a second time.
//
// It is for the command line being wrong. A name that is well-formed but
// matches no profile is an ordinary failure and does not come through here.
func profilesMistake(w io.Writer, message string) error {
	fmt.Fprintf(w, "alpaca: %s\n\n", message)
	profilesUsage(w)
	return fmt.Errorf("%w: %s", errUsage, message)
}

func profilesUsage(w io.Writer) {
	fmt.Fprint(w, strings.TrimLeft(`
alpaca profiles — manage saved servers

  alpaca profiles                 list them; * marks the default
  alpaca profiles list            the same
  alpaca profiles remove NAME     forget a server (also: rm)
  alpaca profiles default         print the default server's name
  alpaca profiles default NAME    make NAME the default

`, "\n"))
}

func listProfiles() error {
	profiles, err := config.LoadProfiles()
	if err != nil {
		return err
	}
	if len(profiles.Entries) == 0 {
		fmt.Println("no servers linked yet.")
		fmt.Println("On this machine: `alpaca chat --local`.")
		fmt.Println("From another machine: `alpaca serve`, then `alpaca link` the connect string.")
		return nil
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "\tNAME\tMODEL\tLAST GOOD\tPUBLIC")
	for _, name := range profiles.Names() {
		p := profiles.Entries[name]
		marker := ""
		if name == profiles.Default {
			marker = "*"
		}
		last := dash(p.LastGood)
		if p.Local {
			last = "this machine"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", marker, name, dash(p.Model), last, dash(p.Public))
	}
	return w.Flush()
}

func runDiscover(args []string) error {
	fs := flag.NewFlagSet("discover", flag.ContinueOnError)
	timeout := fs.Duration("timeout", 3*time.Second, "how long to scan")
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	fmt.Printf("scanning the local network for %s…\n\n", *timeout)
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	found, err := discovery.List(ctx)
	if err != nil {
		return err
	}
	if len(found) == 0 {
		fmt.Println("no alpaca servers found.")
		fmt.Println("Make sure `alpaca serve` is running and that this machine is on the same network.")
		return nil
	}

	profiles, _ := config.LoadProfiles()
	for _, result := range found {
		linked := ""
		if profiles != nil {
			if p, ok := profiles.ByID(result.ID); ok {
				linked = fmt.Sprintf("  (linked as %q)", p.Name)
			}
		}
		fmt.Printf("%s  %s%s\n", result.Name, result.ID, linked)
		for _, endpoint := range result.Endpoints {
			fmt.Printf("    %s\n", endpoint)
		}
		if linked == "" {
			fmt.Println("    not linked — you still need the connect string for its API key")
		}
		fmt.Println()
	}
	return nil
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
