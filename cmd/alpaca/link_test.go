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
