package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/justin06lee/alpaca/internal/config"
)

// profiles has subcommands rather than flags, so asking it for help used to
// fall through to `unknown subcommand "--help"`.
func TestProfilesHelpIsNotAnUnknownSubcommand(t *testing.T) {
	t.Setenv("ALPACA_HOME", t.TempDir())

	for _, arg := range []string{"--help", "-h", "-help", "help"} {
		if err := runProfiles([]string{arg}); !errors.Is(err, errHelp) {
			t.Errorf("profiles %s: err = %v, want errHelp", arg, err)
		}
	}

	err := runProfiles([]string{"frobnicate"})
	if err == nil || !strings.Contains(err.Error(), "unknown subcommand") {
		t.Errorf("profiles frobnicate: err = %v, want it rejected as unknown", err)
	}
	if errors.Is(err, errHelp) {
		t.Error("an unknown subcommand was treated as a request for help")
	}
}

// The subcommands each load what they need; none of them depends on a load
// done up front on their behalf.
func TestProfilesSubcommands(t *testing.T) {
	t.Setenv("ALPACA_HOME", t.TempDir())

	if _, err := config.UpdateProfiles(func(p *config.Profiles) error {
		p.Add(&config.Profile{ID: "abc123abc123", Name: "box", APIKey: "k"})
		p.Add(&config.Profile{ID: "def456def456", Name: "shed", APIKey: "k"})
		return nil
	}); err != nil {
		t.Fatalf("seed profiles: %v", err)
	}

	for _, args := range [][]string{{"list"}, {"default"}, {"default", "shed"}, {"remove", "box"}} {
		if err := runProfiles(args); err != nil {
			t.Fatalf("profiles %v: %v", args, err)
		}
	}

	profiles, err := config.LoadProfiles()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if profiles.Default != "shed" {
		t.Errorf("default = %q, want shed", profiles.Default)
	}
	if _, ok := profiles.Entries["box"]; ok {
		t.Error("removed profile is still on disk")
	}

	if err := runProfiles([]string{"default", "nowhere"}); err == nil {
		t.Error("setting the default to a profile that does not exist succeeded")
	}
	if err := runProfiles([]string{"remove"}); err == nil {
		t.Error("remove with no name succeeded")
	}
}
