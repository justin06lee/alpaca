package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// /dev/null is a character device, which a file-mode sniff happily calls a
// terminal. Anything launched with its stdio redirected there would then be
// handed a TUI it has no way to draw.
func TestIsTerminalRejectsDevNull(t *testing.T) {
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("open %s: %v", os.DevNull, err)
	}
	defer f.Close()

	if isTerminal(f) {
		t.Error("isTerminal(/dev/null) = true, which would start the tui with nowhere to draw")
	}
}

func quietFlagSet() *flag.FlagSet {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Int("port", 8080, "")
	return fs
}

// The flag package has already printed the usage text or the mistake by the
// time Parse returns, so what comes back has to tell main not to print again.
func TestParseFlagsSortsHelpFromMistakes(t *testing.T) {
	if err := parseFlags(quietFlagSet(), []string{"--port", "9"}); err != nil {
		t.Errorf("valid flags: err = %v, want nil", err)
	}

	for _, arg := range []string{"--help", "-h", "-help"} {
		err := parseFlags(quietFlagSet(), []string{arg})
		if !errors.Is(err, errHelp) {
			t.Errorf("%s: err = %v, want errHelp", arg, err)
		}
		if errors.Is(err, errUsage) {
			t.Errorf("%s was classed as a usage error; asking for help is not a mistake", arg)
		}
	}

	for _, args := range [][]string{{"--nope"}, {"--port", "abc"}, {"--port"}} {
		err := parseFlags(quietFlagSet(), args)
		if !errors.Is(err, errUsage) {
			t.Errorf("%v: err = %v, want errUsage", args, err)
		}
		if errors.Is(err, errHelp) {
			t.Errorf("%v was classed as a request for help", args)
		}
	}
}

func TestExitStatus(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantCode   int
		wantReport bool
	}{
		{"success", nil, 0, false},
		{"help", errHelp, 0, false},
		{"wrapped help", fmt.Errorf("serve: %w", errHelp), 0, false},
		{"bad flag", parseFlags(quietFlagSet(), []string{"--nope"}), 2, false},
		{"ordinary failure", errors.New("cannot reach ollama"), 1, true},
	}
	for _, tc := range cases {
		code, report := exitStatus(tc.err)
		if code != tc.wantCode || report != tc.wantReport {
			t.Errorf("%s: exitStatus = (%d, %v), want (%d, %v)", tc.name, code, report, tc.wantCode, tc.wantReport)
		}
	}
}

// buildAlpaca compiles the command into the test's temp directory, for the
// checks that are about the process as a whole: exit codes and what reaches
// stderr. Nothing is installed.
func buildAlpaca(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("builds the binary; skipped in -short mode")
	}
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool on PATH to build the binary with")
	}
	bin := filepath.Join(t.TempDir(), "alpaca")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command(goTool, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

// runAlpaca runs the built binary against a throwaway config directory, with
// no stdin, and returns its exit code and stderr.
func runAlpaca(t *testing.T, bin string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(), "ALPACA_HOME="+t.TempDir())
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("run alpaca %v: %v", args, err)
	}
	return cmd.ProcessState.ExitCode(), stderr.String()
}

// Asking for help is not a failure, and a mistyped flag is reported once.
// Both went through main's generic error path: --help printed the usage and
// then "alpaca: flag: help requested" with exit 1, and a bad flag was printed
// by the flag package and again by main.
func TestHelpSucceedsAndBadFlagsAreReportedOnce(t *testing.T) {
	bin := buildAlpaca(t)

	// profiles has subcommands instead of flags, so only its help applies.
	for _, arg := range []string{"--help", "-h", "help"} {
		code, stderr := runAlpaca(t, bin, "profiles", arg)
		if code != 0 {
			t.Errorf("alpaca profiles %s exited %d, want 0", arg, code)
		}
		if strings.Contains(stderr, "unknown subcommand") || !strings.Contains(stderr, "alpaca profiles remove") {
			t.Errorf("alpaca profiles %s did not print its usage:\n%s", arg, stderr)
		}
	}

	for _, command := range []string{"serve", "chat", "link", "ask", "models", "status", "discover"} {
		code, stderr := runAlpaca(t, bin, command, "--help")
		if code != 0 {
			t.Errorf("alpaca %s --help exited %d, want 0", command, code)
		}
		if strings.Contains(stderr, "alpaca: ") || strings.Contains(stderr, "help requested") {
			t.Errorf("alpaca %s --help reported an error after the usage text:\n%s", command, stderr)
		}
		if strings.TrimSpace(stderr) == "" {
			t.Errorf("alpaca %s --help printed no usage text", command)
		}

		code, stderr = runAlpaca(t, bin, command, "--definitely-not-a-flag")
		if code != 2 {
			t.Errorf("alpaca %s with an unknown flag exited %d, want 2", command, code)
		}
		if n := strings.Count(stderr, "flag provided but not defined"); n != 1 {
			t.Errorf("alpaca %s reported the unknown flag %d times, want once:\n%s", command, n, stderr)
		}
	}
}
