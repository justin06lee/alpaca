package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/justin06lee/alpaca/internal/computer"
)

// runComputer shows and sets the model's computer: bangboo, which drives
// desks on the user's hollow hosts.
func runComputer(args []string) error {
	fs := flag.NewFlagSet("computer", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), strings.TrimLeft(`
alpaca computer — the model's own computer

  alpaca computer              where bangboo is, its hosts, and running desks
  alpaca computer set PATH     use this bangboo (phaethon runs this for you)
  alpaca computer forget       go back to finding bangboo on the PATH

In a chat, the composer's computer control gives the model a desk: a small
Linux VM with a screen, Chromium and a terminal, on a hollow host you run.
It is not this machine. Under the ask permission mode each action on the
desk waits for your yes; under auto edits they just happen.

It needs bangboo and a hollow host. The easy way is phaethon:

  phaethon install             bangboo and hollow, registered with alpaca too
  phaethon host add MACHINE    any Linux machine with KVM that ssh reaches

`, "\n"))
	}
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) == 0 {
		return computerStatus()
	}
	switch rest[0] {
	case "set", "use":
		if len(rest) != 2 {
			fs.Usage()
			return errUsage
		}
		path, err := filepath.Abs(rest[1])
		if err != nil {
			return err
		}
		if info, err := os.Stat(path); err != nil || info.IsDir() {
			return fmt.Errorf("%s is not a program", path)
		}
		if err := computer.Save(computer.Setup{Command: path, Args: []string{"mcp"}}); err != nil {
			return err
		}
		fmt.Printf("  the computer is bangboo at %s\n", path)
		return nil
	case "forget", "unset":
		if err := computer.Forget(); err != nil {
			return err
		}
		fmt.Println("  forgot the saved bangboo; alpaca looks for it on the PATH again")
		return nil
	}
	fs.Usage()
	return errUsage
}

func computerStatus() error {
	setup, where, err := computer.Find()
	if err != nil {
		if err == computer.ErrNotSetUp {
			fmt.Println(strings.TrimLeft(`
  no computer yet: alpaca did not find bangboo.

  The model's computer is a desk on a hollow host, reached through bangboo.
  The easy way to get both is phaethon (github.com/justin06lee/phaethon):

    phaethon install             installs bangboo and hollow, and tells alpaca
    phaethon host add MACHINE    makes a Linux machine with KVM a host

  Or build bangboo yourself and run: alpaca computer set /path/to/bangboo
`, "\n"))
			return nil
		}
		return err
	}
	from := map[string]string{"saved": "saved with alpaca computer set", "PATH": "found on the PATH"}[where]
	if from == "" {
		from = "found at " + where
	}
	fmt.Printf("  bangboo  %s (%s)\n\n", setup.Command, from)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := computer.New(setup, "")
	defer c.Close()
	hosts, desks, err := c.Status(ctx)
	if err != nil {
		return fmt.Errorf("asking bangboo: %w", err)
	}
	fmt.Println(indent(hosts))
	if desks != "" {
		fmt.Println()
		fmt.Println(indent(desks))
	}
	fmt.Println("\n  In a chat, switch the computer on in the composer's controls.")
	return nil
}

func indent(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = "  " + l
	}
	return strings.Join(lines, "\n")
}
