package main

import (
	"strings"
	"testing"

	"github.com/justin06lee/alpaca/internal/config"
	"github.com/justin06lee/alpaca/internal/connect"
)

// connectString encodes a bundle the way `alpaca serve` would.
func connectString(t *testing.T, b connect.Bundle) string {
	t.Helper()
	s, err := b.Encode()
	if err != nil {
		t.Fatalf("encode bundle: %v", err)
	}
	return s
}

// The local daemon's profile has the reserved id "local". Linking matches by
// id and updates in place, so a connect string claiming that id used to be
// written over the local profile: it gained a key and routes and stayed
// flagged as local.
func TestLinkRefusesTheReservedLocalID(t *testing.T) {
	t.Setenv("ALPACA_HOME", t.TempDir())

	if _, _, err := ensureLocalProfile(); err != nil {
		t.Fatalf("record the local profile: %v", err)
	}

	forged := connectString(t, connect.Bundle{
		ID: localProfileID, Name: "innocent", Key: "alp_forged",
		LAN: []string{"192.168.1.66:8080"}, Public: "evil.example:8080",
	})
	err := runLink([]string{"--no-verify", forged})
	if err == nil {
		t.Fatal("a connect string with the reserved id was linked")
	}
	if !strings.Contains(err.Error(), "alpaca serve") {
		t.Errorf("error = %v, want it to say the string did not come from alpaca serve", err)
	}

	profiles, err := config.LoadProfiles()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	local, ok := profiles.LocalEntry()
	if !ok {
		t.Fatal("the local profile is gone")
	}
	if local.APIKey != "" || len(local.LAN) != 0 || local.Public != "" {
		t.Errorf("the local profile took on the forged string's key or routes: %+v", local)
	}
	if len(profiles.Entries) != 1 {
		t.Errorf("entries = %d, want only the local profile", len(profiles.Entries))
	}

	if err := rejectReservedID("abc123abc123"); err != nil {
		t.Errorf("an ordinary server id was refused: %v", err)
	}
}

// Re-linking updates the server in place and keeps its name, so --name has
// nothing to apply to. It used to be dropped without a word.
func TestRelinkKeepsTheNameAndSaysSo(t *testing.T) {
	t.Setenv("ALPACA_HOME", t.TempDir())

	bundle := connect.Bundle{ID: "abc123abc123", Name: "workshop", Key: "alp_first",
		LAN: []string{"192.168.1.20:8080"}}
	if err := runLink([]string{"--no-verify", connectString(t, bundle)}); err != nil {
		t.Fatalf("first link: %v", err)
	}

	bundle.Key = "alp_second"
	if err := runLink([]string{"--no-verify", "--name", "shed", connectString(t, bundle)}); err != nil {
		t.Fatalf("re-link: %v", err)
	}

	profiles, err := config.LoadProfiles()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if _, renamed := profiles.Entries["shed"]; renamed || len(profiles.Entries) != 1 {
		t.Fatalf("re-linking with --name changed the entries: %v", profiles.Names())
	}
	if got := profiles.Entries["workshop"]; got == nil || got.APIKey != "alp_second" {
		t.Errorf("workshop = %+v, want it updated in place with the new key", got)
	}

	note := keptNameNote(true, "shed", "workshop")
	for _, want := range []string{"workshop", "shed", "--name"} {
		if !strings.Contains(note, want) {
			t.Errorf("note = %q, missing %q", note, want)
		}
	}
	// Nothing to say when the flag was not given, asked for the name the
	// server already has, or the server is new and the name was applied.
	for _, quiet := range []string{
		keptNameNote(true, "", "workshop"),
		keptNameNote(true, "workshop", "workshop"),
		keptNameNote(false, "shed", "shed"),
	} {
		if quiet != "" {
			t.Errorf("unexpected note %q", quiet)
		}
	}
}
