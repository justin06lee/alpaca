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
	"github.com/justin06lee/alpaca/internal/ollama"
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

  --local          talk to the ollama daemon on this machine
  --ollama URL     daemon address for --local (default http://127.0.0.1:11434)
  --profile NAME   which linked server to use
  --model NAME     model to use (default: the server's first, or the local one)
  --system TEXT    system prompt
  --temperature N  sampling temperature

With nothing linked, ask uses the local daemon on its own.

`, "\n"))
	}
	local := fs.Bool("local", false, "")
	ollamaURL := fs.String("ollama", "", "")
	profileName := fs.String("profile", "", "")
	model := fs.String("model", "", "")
	system := fs.String("system", "", "")
	temperature := fs.Float64("temperature", -1, "")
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

	target, c, stop, err := connectNow(*profileName, wantLocal, *ollamaURL, *model, buildVersion(), client.Options{})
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
				return errors.New("ollama has no models installed — run `ollama pull llama3.2`")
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

  --local          list models installed in the local ollama daemon
  --ollama URL     daemon address for --local (default http://127.0.0.1:11434)
  --profile NAME   which linked server to use

With nothing linked, models uses the local daemon on its own.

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

	target, c, stop, err := connectNow(*profileName, wantLocal, *ollamaURL, "", buildVersion(), client.Options{})
	if err != nil {
		return err
	}
	defer stop()

	ctx, cancel := contextWithTimeout(20 * time.Second)
	defer cancel()

	models, err := c.Models(ctx)
	if err != nil {
		return err
	}
	if len(models) == 0 {
		if target.local {
			fmt.Println("no models installed — run `ollama pull llama3.2`")
		} else {
			fmt.Println("no models installed — run `ollama pull llama3.2` on the server")
		}
		return nil
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "MODEL\tPARAMS\tQUANT\tSIZE")
	for _, m := range models {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", m.ID, dash(m.ParameterSize), dash(m.Quantization), client.HumanBytes(m.Size))
	}
	return w.Flush()
}

func runStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	printLocalOllama()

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
			// The local daemon is reported separately. Dialling this profile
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
		fmt.Fprintf(w, "    ollama %s · %d models · alpaca %s\n",
			dash(s.info.Ollama.Version), s.info.Models, dash(s.info.Version))
	}
	fmt.Fprintln(w)
}

// printLocalOllama reports the daemon on the default port. A custom address
// is a per-command --ollama flag, not something status can see.
func printLocalOllama() {
	ctx, cancel := contextWithTimeout(3 * time.Second)
	defer cancel()

	fmt.Println("local ollama")
	version, models, err := client.ProbeOllama(ctx, "")
	if err != nil {
		fmt.Printf("    not running at %s\n\n", ollama.DefaultHost)
		return
	}
	fmt.Printf("    %s · ollama %s · %d models\n\n", ollama.DefaultHost, dash(version), len(models))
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
