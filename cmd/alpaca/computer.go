package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/justin06lee/alpaca/internal/computer"
)

// runComputer shows and sets up the model's computer: the hollow hosts its
// desks run on.
func runComputer(args []string) error {
	fs := flag.NewFlagSet("computer", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), strings.TrimLeft(`
alpaca computer — the model's own computer

  alpaca computer              the hosts alpaca knows, and the desks running
  alpaca computer scan         the machines on your tailnet, and which run hollow
  alpaca computer add NAME     add one of them: its connect code is fetched over ssh,
                               and hollow is installed there first if it has none
  alpaca computer add here     run desks on this machine: alpaca fetches hollow and
                               runs it while a chat is open
  alpaca computer add CODE     add a host from a connect code you have
  alpaca computer use NAME     start the model's desks on this host
  alpaca computer rm NAME      forget a host

In a chat, the composer's computer control gives the model a desk: a small
Linux VM with a screen, Chromium and a terminal. It is not this machine.
Under the ask permission mode each action on the desk waits for your yes;
under auto edits they just happen.

Desks run on a hollow host (github.com/justin06lee/hollow): any Linux
machine with KVM, or a Mac. Nothing else is installed here: alpaca talks to
the host itself. In a chat, /computer lists the same machines to pick from.
Where ssh cannot fetch a code, hollow connect on the host prints one.

  --name NAME   with add: call the host this instead of the name in its code
  --yes         with add: set a machine up without asking first

`, "\n"))
	}
	name := fs.String("name", "", "")
	yes := fs.Bool("yes", false, "")
	// --name reads the same before or after the code.
	flags, rest := separateFlags(fs, args)
	if err := parseFlags(fs, flags); err != nil {
		return err
	}
	if len(rest) == 0 {
		return computerStatus()
	}
	hosts, err := computer.OpenHosts()
	if err != nil {
		return err
	}
	switch rest[0] {
	case "add":
		if len(rest) != 2 {
			fs.Usage()
			return errUsage
		}
		return computerAdd(strings.TrimSpace(rest[1]), *name, *yes)
	case "use":
		if len(rest) != 2 {
			fs.Usage()
			return errUsage
		}
		c, err := computer.New("")
		if err != nil {
			return err
		}
		if err := c.Choose(rest[1]); err != nil {
			return err
		}
		fmt.Printf("  the model's desks start on %s\n", rest[1])
		return nil
	case "rm", "remove", "forget":
		if len(rest) != 2 {
			fs.Usage()
			return errUsage
		}
		if err := hosts.Remove(rest[1]); err != nil {
			return err
		}
		fmt.Printf("  forgot %s\n", rest[1])
		return nil
	case "scan":
		c, err := computer.New("")
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		devices := c.Devices(ctx)
		if len(devices) == 0 {
			fmt.Println("  no machines found: Tailscale is not running here, and no hollow answered on this machine")
			return nil
		}
		for _, d := range devices {
			name := d.Name
			if d.Self {
				name += " (this machine)"
			}
			fmt.Printf("  %-34s %s\n", name, deviceState(d, c.Chosen()))
		}
		return nil
	}
	fs.Usage()
	return errUsage
}

// deviceState is one machine's line in alpaca computer scan.
func deviceState(d computer.Device, chosen string) string {
	switch {
	case d.Host != "" && d.Host == chosen:
		return "added, and where desks start"
	case d.Host != "":
		return "added"
	case d.Running():
		return "runs hollow — alpaca computer add " + d.Name
	case !d.Online:
		return "offline"
	}
	return "no hollow yet"
}

// computerAdd adds a host from a connect code, or from the name of a machine
// on the tailnet that runs hollow, whose code is fetched over ssh. The first
// host added is where desks start.
func computerAdd(what, name string, yes bool) error {
	c, err := computer.New("")
	if err != nil {
		return err
	}
	var added string
	if strings.HasPrefix(what, "hollow1-") {
		hosts, err := computer.OpenHosts()
		if err != nil {
			return err
		}
		h, err := hosts.Add(what, name)
		if err != nil {
			return err
		}
		added = h.Name
		if c, err = computer.New(""); err != nil {
			return err
		}
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		var device *computer.Device
		here := strings.EqualFold(what, "here")
		for _, d := range c.Devices(ctx) {
			if strings.EqualFold(d.Name, what) || (here && d.Self) {
				device = &d
				break
			}
		}
		if device == nil && here {
			// Not on a tailnet: this machine is still this machine.
			device = &computer.Device{Name: "this machine", Self: true, Online: true}
		}
		switch {
		case device == nil:
			return fmt.Errorf("%q is not a connect code, and no machine on your tailnet is called that: alpaca computer scan lists them", what)
		case device.Host != "":
			return fmt.Errorf("%s is already added, as %s", device.Name, device.Host)
		case device.Running():
			fmt.Printf("  asking %s for its connect code over ssh\n", device.Name)
			if added, err = c.Connect(ctx, *device); err != nil {
				return err
			}
		default:
			// No hollow there yet: set it up, once the user has heard
			// what that means.
			note, ok := computer.SetUpNote(*device)
			if !ok {
				return errors.New(note)
			}
			fmt.Printf("  %s.\n", note)
			// Never unasked: with nobody at a terminal to say yes, it
			// takes --yes.
			switch {
			case yes:
			case !isTerminal(os.Stdin) || !isTerminal(os.Stderr):
				return errors.New("nothing was set up: there is no terminal here to ask on; pass --yes to go ahead")
			default:
				fmt.Fprint(os.Stderr, "  go ahead? [y/N] ")
				var answer string
				fmt.Scanln(&answer)
				if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(answer)), "y") {
					return nil
				}
			}
			defer c.Close()
			sctx, stop := context.WithTimeout(context.Background(), time.Hour)
			defer stop()
			last := ""
			added, err = c.SetUp(sctx, *device, func(s computer.Step) {
				line := s.Text
				if s.Frac >= 0 {
					line = fmt.Sprintf("%s (%d%%)", s.Text, int(s.Frac*100))
				}
				if line != last {
					last = line
					fmt.Println("  " + line)
				}
			})
			if err != nil {
				return err
			}
		}
	}
	fmt.Printf("  added %s\n", added)
	if c.Chosen() == "" {
		_ = c.Choose(added)
	}
	// Ask it something real: an address on file says nothing about
	// whether a hollow answers there.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if status, _, err := c.Status(ctx); err == nil {
		fmt.Println(indent(hostLines(status, added)))
	}
	fmt.Println("  In a chat, pick it in the composer's computer control, or type /computer.")
	return nil
}

func computerStatus() error {
	c, err := computer.New("")
	if err != nil {
		return err
	}
	if !c.Ready() {
		fmt.Println(strings.TrimLeft(`
  no computer yet: alpaca knows no hollow host.

  The model's computer is a desk, a small Linux VM, on a hollow host: any
  Linux machine with KVM, or a Mac, running hollow
  (github.com/justin06lee/hollow). On that machine:

    hollow connect               prints its connect code

  and here:

    alpaca computer add CODE     or /computer add CODE in a chat
    alpaca computer scan         finds hosts on your networks
`, "\n"))
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	hosts, desks, err := c.Status(ctx)
	if err != nil {
		return err
	}
	fmt.Println(indent(hosts))
	if desks != "" {
		fmt.Println()
		fmt.Println(indent(desks))
	}
	fmt.Println("\n  In a chat, switch the computer on in the composer's controls, or type /computer.")
	return nil
}

// hostLines picks one host's lines out of the status of them all: the line
// that starts with its name, and the indented ones under it.
func hostLines(status, name string) string {
	var out []string
	in := false
	for _, line := range strings.Split(status, "\n") {
		switch {
		case strings.HasPrefix(line, name+" "):
			in = true
		case !strings.HasPrefix(line, " "):
			in = false
		}
		if in {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

func indent(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = "  " + l
	}
	return strings.Join(lines, "\n")
}
