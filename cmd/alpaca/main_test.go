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

// testFlagSet is a flag set like the commands build. customUsage gives it a
// usage text of its own; without one it keeps the flag package's default, as
// status and discover do.
func testFlagSet(customUsage bool) *flag.FlagSet {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.Int("port", 8080, "port to listen on")
	if customUsage {
		fs.Usage = func() { fmt.Fprint(fs.Output(), "CUSTOM USAGE\n") }
	}
	return fs
}

// What comes back from a parse that stopped short has to tell main not to
// print again, and help has to be told apart from a mistake.
func TestParseFlagsSortsHelpFromMistakes(t *testing.T) {
	if err := parseFlagsTo(testFlagSet(true), []string{"--port", "9"}, io.Discard, io.Discard); err != nil {
		t.Errorf("valid flags: err = %v, want nil", err)
	}

	for _, arg := range []string{"--help", "-h", "-help"} {
		err := parseFlagsTo(testFlagSet(true), []string{arg}, io.Discard, io.Discard)
		if !errors.Is(err, errHelp) {
			t.Errorf("%s: err = %v, want errHelp", arg, err)
		}
		if errors.Is(err, errUsage) {
			t.Errorf("%s was classed as a usage error; asking for help is not a mistake", arg)
		}
	}

	for _, args := range [][]string{{"--nope"}, {"--port", "abc"}, {"--port"}} {
		err := parseFlagsTo(testFlagSet(true), args, io.Discard, io.Discard)
		if !errors.Is(err, errUsage) {
			t.Errorf("%v: err = %v, want errUsage", args, err)
		}
		if errors.Is(err, errHelp) {
			t.Errorf("%v was classed as a request for help", args)
		}
	}
}

// Help that was asked for is output: it goes to stdout, where it can be paged
// or searched. Usage shown because of a mistake is a diagnostic and goes to
// stderr, with the mistake named once in the flag package's own words.
func TestParseFlagsRoutesHelpAndMistakesToDifferentStreams(t *testing.T) {
	for _, tc := range []struct {
		name      string
		custom    bool
		wantUsage string
	}{
		{"a command with its own usage", true, "CUSTOM USAGE\n"},
		// The default usage lists the flags; it must not be lost by silencing
		// the flag package during the parse.
		{"a command with the default usage", false, "Usage of test:\n  -port int\n    \tport to listen on (default 8080)\n"},
	} {
		var stdout, stderr bytes.Buffer
		_ = parseFlagsTo(testFlagSet(tc.custom), []string{"--help"}, &stdout, &stderr)
		if stdout.String() != tc.wantUsage {
			t.Errorf("%s, --help: stdout = %q, want %q", tc.name, stdout.String(), tc.wantUsage)
		}
		if stderr.Len() != 0 {
			t.Errorf("%s, --help: wrote to stderr: %q", tc.name, stderr.String())
		}

		stdout.Reset()
		stderr.Reset()
		_ = parseFlagsTo(testFlagSet(tc.custom), []string{"--nope"}, &stdout, &stderr)
		if want := "flag provided but not defined: -nope\n" + tc.wantUsage; stderr.String() != want {
			t.Errorf("%s, bad flag: stderr = %q, want %q", tc.name, stderr.String(), want)
		}
		if stdout.Len() != 0 {
			t.Errorf("%s, bad flag: wrote to stdout: %q", tc.name, stdout.String())
		}

		stdout.Reset()
		stderr.Reset()
		_ = parseFlagsTo(testFlagSet(tc.custom), []string{"--port", "abc"}, &stdout, &stderr)
		if n := strings.Count(stderr.String(), `invalid value "abc" for flag -port`); n != 1 || stdout.Len() != 0 {
			t.Errorf("%s, bad value: stdout = %q, stderr = %q, want the mistake once on stderr",
				tc.name, stdout.String(), stderr.String())
		}
	}

	// A parse that succeeds prints nothing at all.
	var stdout, stderr bytes.Buffer
	if err := parseFlagsTo(testFlagSet(false), []string{"--port", "9"}, &stdout, &stderr); err != nil {
		t.Fatalf("valid flags: %v", err)
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Errorf("a clean parse printed stdout = %q, stderr = %q", stdout.String(), stderr.String())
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
		{"bad flag", parseFlagsTo(testFlagSet(true), []string{"--nope"}, io.Discard, io.Discard), 2, false},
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
// no stdin, and returns its exit code and what it wrote to each stream.
func runAlpaca(t *testing.T, bin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(), "ALPACA_HOME="+t.TempDir())
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("run alpaca %v: %v", args, err)
	}
	return cmd.ProcessState.ExitCode(), out.String(), errOut.String()
}

// Asking for help is not a failure, and a mistyped flag is reported once.
// Both went through main's generic error path: --help printed the usage and
// then "alpaca: flag: help requested" with exit 1, and a bad flag was printed
// by the flag package and again by main.
//
// The stream matters as much as the exit code. Help that was asked for is the
// command's output and belongs on stdout, where `alpaca serve --help | less`
// can show it; usage printed because of a mistake belongs on stderr.
func TestHelpSucceedsAndBadFlagsAreReportedOnce(t *testing.T) {
	bin := buildAlpaca(t)

	// wantUsage is a line only that command's usage text has, so the right
	// text on the wrong stream cannot pass. status and discover have no usage
	// of their own and print the flag package's default.
	commands := []struct{ name, wantUsage string }{
		{"serve", "alpaca serve — "},
		{"chat", "alpaca chat — "},
		{"link", "alpaca link — "},
		{"ask", "alpaca ask — "},
		{"models", "alpaca models — "},
		{"status", "Usage of status:"},
		{"discover", "Usage of discover:"},
	}
	for _, command := range commands {
		for _, arg := range []string{"--help", "-h"} {
			code, stdout, stderr := runAlpaca(t, bin, command.name, arg)
			if code != 0 {
				t.Errorf("alpaca %s %s exited %d, want 0", command.name, arg, code)
			}
			if !strings.Contains(stdout, command.wantUsage) {
				t.Errorf("alpaca %s %s did not print its usage on stdout:\n%s", command.name, arg, stdout)
			}
			if stderr != "" {
				t.Errorf("alpaca %s %s wrote to stderr:\n%s", command.name, arg, stderr)
			}
		}

		code, stdout, stderr := runAlpaca(t, bin, command.name, "--definitely-not-a-flag")
		if code != 2 {
			t.Errorf("alpaca %s with an unknown flag exited %d, want 2", command.name, code)
		}
		if n := strings.Count(stderr, "flag provided but not defined: -definitely-not-a-flag"); n != 1 {
			t.Errorf("alpaca %s reported the unknown flag %d times, want once:\n%s", command.name, n, stderr)
		}
		if !strings.Contains(stderr, command.wantUsage) {
			t.Errorf("alpaca %s with an unknown flag did not print its usage on stderr:\n%s", command.name, stderr)
		}
		if stdout != "" {
			t.Errorf("alpaca %s with an unknown flag wrote to stdout:\n%s", command.name, stdout)
		}
	}

	// The default usage has to list the flags, not just its heading.
	if _, stdout, _ := runAlpaca(t, bin, "discover", "--help"); !strings.Contains(stdout, "-timeout") {
		t.Errorf("alpaca discover --help lost the flag listing:\n%s", stdout)
	}

	// profiles has subcommands instead of flags, so only its help applies.
	for _, arg := range []string{"--help", "-h", "help"} {
		code, stdout, stderr := runAlpaca(t, bin, "profiles", arg)
		if code != 0 {
			t.Errorf("alpaca profiles %s exited %d, want 0", arg, code)
		}
		if !strings.Contains(stdout, "alpaca profiles remove") {
			t.Errorf("alpaca profiles %s did not print its usage on stdout:\n%s", arg, stdout)
		}
		if stderr != "" {
			t.Errorf("alpaca profiles %s wrote to stderr:\n%s", arg, stderr)
		}
	}

	// Its mistakes are usage errors too: reported once with the usage, exit 2.
	for _, args := range [][]string{{"profiles", "frobnicate"}, {"profiles", "remove"}} {
		code, stdout, stderr := runAlpaca(t, bin, args...)
		if code != 2 {
			t.Errorf("alpaca %v exited %d, want 2", args, code)
		}
		if strings.Count(stderr, "alpaca: ") != 1 || !strings.Contains(stderr, "alpaca profiles remove NAME") {
			t.Errorf("alpaca %v was not reported once with the usage on stderr:\n%s", args, stderr)
		}
		if stdout != "" {
			t.Errorf("alpaca %v wrote to stdout:\n%s", args, stdout)
		}
	}
	// A profile that does not exist is a failure, not a misuse.
	code, stdout, stderr := runAlpaca(t, bin, "profiles", "remove", "nowhere")
	if code != 1 || !strings.Contains(stderr, `alpaca: no profile named "nowhere"`) || strings.Contains(stderr, "alpaca profiles remove NAME") {
		t.Errorf("removing a missing profile: exit %d, want 1 and the plain error:\n%s", code, stderr)
	}
	if stdout != "" {
		t.Errorf("removing a missing profile wrote to stdout:\n%s", stdout)
	}

	// The top level follows the same rule.
	for _, arg := range []string{"help", "--help", "-h"} {
		code, stdout, stderr := runAlpaca(t, bin, arg)
		if code != 0 {
			t.Errorf("alpaca %s exited %d, want 0", arg, code)
		}
		if !strings.Contains(stdout, "alpaca serve") || !strings.Contains(stdout, "FROM ANYWHERE ELSE") {
			t.Errorf("alpaca %s did not print the usage on stdout:\n%s", arg, stdout)
		}
		if stderr != "" {
			t.Errorf("alpaca %s wrote to stderr:\n%s", arg, stderr)
		}
	}

	code, stdout, stderr = runAlpaca(t, bin, "frobnicate")
	if code != 2 {
		t.Errorf("an unknown command exited %d, want 2", code)
	}
	if strings.Count(stderr, `alpaca: unknown command "frobnicate"`) != 1 || !strings.Contains(stderr, "FROM ANYWHERE ELSE") {
		t.Errorf("an unknown command was not reported once with the usage on stderr:\n%s", stderr)
	}
	if stdout != "" {
		t.Errorf("an unknown command wrote to stdout:\n%s", stdout)
	}

	// Bare, with no terminal on either end: the interface cannot open, so the
	// usage is an explanation of a failure and stays on stderr.
	code, stdout, stderr = runAlpaca(t, bin)
	if code != 2 || stdout != "" || !strings.Contains(stderr, "FROM ANYWHERE ELSE") {
		t.Errorf("bare alpaca without a terminal: exit %d, stdout %q, stderr:\n%s", code, stdout, stderr)
	}
}
