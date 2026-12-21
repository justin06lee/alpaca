package main

import (
	"errors"
	"strings"
	"testing"
)

func TestComputerAddTakesItsNameBeforeOrAfterTheCode(t *testing.T) {
	t.Setenv("ALPACA_HOME", t.TempDir())
	for _, args := range [][]string{
		{"add", "not-a-code", "--name", "box"},
		{"--name", "box", "add", "not-a-code"},
		{"add", "--name=box", "not-a-code"},
	} {
		// The code is bad, so the host is refused, but as a bad code, not
		// as a mistake on the command line.
		if err := runComputer(args); err == nil || errors.Is(err, errUsage) {
			t.Errorf("%v: %v", args, err)
		}
	}
	if err := runComputer([]string{"add"}); !errors.Is(err, errUsage) {
		t.Errorf("add with no code: %v", err)
	}
	if err := runComputer([]string{"rm", "nobody"}); err == nil || errors.Is(err, errUsage) {
		t.Errorf("rm of a host that is not there: %v", err)
	}
}

func TestHostLinesPicksOneHost(t *testing.T) {
	status := "charizard — unreachable: connection refused\n" +
		"tenet — hollow v0.3.0 at http://100.1.1.1:7070 · 16 cpu\n" +
		"  linux image: ready\n" +
		"tenet2 — unreachable: no route"
	if got := hostLines(status, "tenet"); got != "tenet — hollow v0.3.0 at http://100.1.1.1:7070 · 16 cpu\n  linux image: ready" {
		t.Errorf("got %q", got)
	}
	if got := hostLines(status, "nobody"); got != "" {
		t.Errorf("a host that is not listed: %q", got)
	}
}

func TestComputerAddNeverSetsAMachineUpUnasked(t *testing.T) {
	t.Setenv("ALPACA_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir()) // no tailscale: "here" is all there is
	// A test has no terminal, which is the case that matters: a script, or
	// an agent over ssh.
	err := runComputer([]string{"add", "here"})
	if err == nil || errors.Is(err, errUsage) {
		t.Fatalf("add here with nobody to ask: %v", err)
	}
	if msg := err.Error(); !strings.Contains(msg, "nothing was set up") && !strings.Contains(msg, "cannot run desks") {
		t.Errorf("err = %v", err)
	}
}
