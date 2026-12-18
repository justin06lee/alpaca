// Command alpaca self-hosts an LLM behind a networked API and chats with it.
//
// One binary plays every part. `alpaca install` fetches models, `alpaca chat`
// runs them on this machine with llama.cpp, and `alpaca serve` publishes them
// so other machines can chat with them too.
package main

import (
	"errors"
	"flag"
	"fmt"
	"github.com/justin06lee/alpaca/internal/computer"
	"io"
	"os"
	"runtime/debug"
	"strings"

	"golang.org/x/term"
)

// version is overridden at build time with -ldflags "-X main.version=…".
var version = ""

// isTerminal reports whether f is an interactive terminal.
//
// It must be the real ioctl rather than a file-mode sniff: /dev/null is a
// character device, so os.ModeCharDevice happily calls it a terminal, and
// anything launched with its stdio redirected there would be handed the TUI.
func isTerminal(f *os.File) bool {
	return term.IsTerminal(int(f.Fd()))
}

func main() {
	computer.UserAgent = "alpaca/" + buildVersion()
	rest := os.Args[1:]

	var command string
	var args []string
	if len(rest) > 0 {
		command, args = rest[0], rest[1:]
	} else if isTerminal(os.Stdin) && isTerminal(os.Stdout) {
		// Booted bare from a terminal: the TUI is what that means.
		command = "chat"
	} else {
		// A pipe, a redirect, or anything else without a terminal on both
		// ends. The interface needs one, so say how this works instead of
		// painting a screen into something that cannot show it.
		usage(os.Stderr)
		os.Exit(2)
	}

	var err error
	switch command {
	case "serve":
		err = runServe(args)
	case "chat":
		err = runChat(args)
	case "link":
		err = runLink(args)
	case "ask":
		err = runAsk(args)
	case "run":
		err = runRun(args)
	case "models":
		err = runModels(args)
	case "install", "pull":
		err = runInstall(args)
	case "remove", "rm":
		err = runRemove(args)
	case "config":
		err = runConfig(args)
	case "computer":
		err = runComputer(args)
	case "show":
		err = runShow(args)
	case "status":
		err = runStatus(args)
	case "profiles":
		err = runProfiles(args)
	case "discover":
		err = runDiscover(args)
	case "version", "--version", "-v":
		fmt.Println("alpaca " + buildVersion())
		return
	case "help", "--help", "-h":
		// Help that was asked for is the command's output, so it goes where
		// output goes and can be paged or searched. Usage shown because of a
		// mistake, as below, is a diagnostic and stays on stderr.
		usage(os.Stdout)
		return
	default:
		fmt.Fprintf(os.Stderr, "alpaca: unknown command %q\n\n", command)
		usage(os.Stderr)
		os.Exit(2)
	}

	code, report := exitStatus(err)
	if report {
		// Errors are written for a person reading a terminal, so they get a
		// bare message rather than a Go-style wrapped chain prefix.
		fmt.Fprintln(os.Stderr, "alpaca: "+err.Error())
	}
	if code != 0 {
		os.Exit(code)
	}
}

// errHelp is returned by a command whose usage text was asked for and has
// been printed. That is the command doing what it was told, not a failure.
var errHelp = errors.New("help requested")

// errUsage marks a mistake on the command line that has already been reported
// to the user, so main must not print it a second time.
var errUsage = errors.New("usage error")

// parseFlags parses a subcommand's flags and sorts the two ways that can stop
// short into the sentinels above.
func parseFlags(fs *flag.FlagSet, args []string) error {
	return parseFlagsTo(fs, args, os.Stdout, os.Stderr)
}

// parseFlagsTo is parseFlags with the two streams named.
//
// Every flag set uses ContinueOnError, under which the flag package prints as
// it parses: the usage text for --help, and the offending flag plus the usage
// text for a mistake, all to one stream. Passing its error straight up made
// main print it again, and leaving the printing to it put help that was asked
// for on stderr, where `alpaca serve --help | less` showed nothing.
//
// So the package is kept quiet and the printing is done here, where the
// reason is known: requested help is output and goes to stdout; a mistake is a
// diagnostic and goes to stderr, once, in the flag package's own words.
func parseFlagsTo(fs *flag.FlagSet, args []string, stdout, stderr io.Writer) error {
	fs.SetOutput(io.Discard)
	err := fs.Parse(args)
	switch {
	case err == nil:
		fs.SetOutput(stderr)
		return nil
	case errors.Is(err, flag.ErrHelp):
		fs.SetOutput(stdout)
		fs.Usage()
		return errHelp
	default:
		fs.SetOutput(stderr)
		fmt.Fprintln(stderr, err)
		fs.Usage()
		return fmt.Errorf("%w: %w", errUsage, err)
	}
}

// exitStatus turns a command's result into the process exit code, and says
// whether the error still needs printing. Help is success; a usage error is 2,
// the code an unknown command already gets; anything else is 1.
func exitStatus(err error) (code int, report bool) {
	switch {
	case err == nil, errors.Is(err, errHelp):
		return 0, false
	case errors.Is(err, errUsage):
		return 2, false
	default:
		return 1, true
	}
}

func buildVersion() string {
	if version != "" {
		return version
	}
	// A `go install`-ed binary has no ldflags, but does carry VCS metadata.
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				rev := setting.Value
				if len(rev) > 12 {
					rev = rev[:12]
				}
				return "dev (" + rev + ")"
			}
		}
	}
	return "dev"
}

func usage(w io.Writer) {
	fmt.Fprint(w, strings.TrimLeft(`
alpaca — self-host a model, use it everywhere

ON THIS MACHINE
  alpaca run qwen3-8b          install a model if it is missing, then chat
                               (names: https://justin06lee.github.io/alpaca)
  alpaca install qwen3-8b      get a model (the catalogue, hf:owner/repo,
                               a URL, a .gguf file or the Ollama library)
                               and the engine to run it
  alpaca chat                  chat with the models here when nothing is linked
  alpaca chat --local          use them even if a remote server is linked
  alpaca serve                 publish them and print a connect string

FROM ANYWHERE ELSE
  alpaca link <connect-string> save the server (paste what serve printed)
  alpaca chat                  open the chat interface against the linked server
  alpaca ask "question"        one-shot answer, prints to stdout

A bare "alpaca" is the same as "alpaca chat".

OTHER
  alpaca models                list models (this machine, or the linked server)
  alpaca remove NAME           uninstall a model
  alpaca show NAME             everything about a model: header, tensors, how it runs
  alpaca config                llama.cpp's settings, for every model or one
                               (alpaca config set ctx 32768 --model NAME)
  alpaca computer              the model's own computer: desks on your hollow
                               host (alpaca computer add CODE; see --help)
  alpaca status                show the engine, the models, and which servers are reachable
  alpaca profiles              manage saved servers
  alpaca discover              find alpaca servers on this network
  alpaca version

Nothing leaves this machine unless you ask for it: an install downloads from
the source you name, and web search runs only if a server enables it.

Run any command with --help for its options.
`, "\n"))
}
