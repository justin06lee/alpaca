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
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	rest := fs.Args()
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
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if url, err := hosts.Reach(ctx, h.Name); err != nil {
			fmt.Printf("  added %s, but it is not answering: %v\n", h.Name, err)
		} else {
			fmt.Printf("  added %s, answering at %s\n", h.Name, url)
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

func indent(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = "  " + l
	}
	return strings.Join(lines, "\n")
}
