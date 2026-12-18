package main

import (
	"context"
	"flag"
	"fmt"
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
  alpaca computer add CODE     add a hollow host from its connect code
  alpaca computer scan         look for hollow hosts on your networks
  alpaca computer rm NAME      forget a host

In a chat, the composer's computer control gives the model a desk: a small
Linux VM with a screen, Chromium and a terminal. It is not this machine.
Under the ask permission mode each action on the desk waits for your yes;
under auto edits they just happen.

Desks run on a hollow host (github.com/justin06lee/hollow): any Linux
machine with KVM, or a Mac. Nothing else is installed here: alpaca talks to
the host itself. On the host, hollow connect prints the connect code that
alpaca computer add takes. /computer add CODE does the same from a chat.

  --name NAME   with add: call the host this instead of the name in its code

`, "\n"))
	}
	name := fs.String("name", "", "")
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
		h, err := hosts.Add(strings.TrimSpace(rest[1]), *name)
		if err != nil {
			return err
		}
		fmt.Printf("  added %s\n", h.Name)
		// Ask it something real: an address on file says nothing about
		// whether a hollow answers there.
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if c, err := computer.New(""); err == nil {
			if status, _, err := c.Status(ctx); err == nil {
				fmt.Println(indent(hostLines(status, h.Name)))
			}
		}
		fmt.Println("  In a chat, switch the computer on in the composer's controls, or type /computer.")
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
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		found := hosts.Scan(ctx, computer.HollowPort)
		if len(found) == 0 {
			fmt.Println("  no hollow host answered on your Tailscale or makima networks, or on this machine")
			return nil
		}
		for _, f := range found {
			state := "not added: run hollow connect there, then alpaca computer add CODE"
			if f.Registered {
				state = "added"
			}
			fmt.Printf("  %-16s %s  (hollow %s, via %s) — %s\n", f.Name, f.URL, f.Version, f.Via, state)
		}
		return nil
	}
	fs.Usage()
	return errUsage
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
