package main

import (
	"strings"
	"testing"

	"github.com/justin06lee/alpaca/internal/config"
)

func TestRejectLocalMix(t *testing.T) {
	if err := rejectLocalMix(false, "box", "127.0.0.1:9", true, true); err != nil {
		t.Fatalf("remote flags were rejected: %v", err)
	}
	if err := rejectLocalMix(true, "", "", false, false); err != nil {
		t.Fatalf("plain --local was rejected: %v", err)
	}
	if err := rejectLocalMix(true, "box", "", false, false); err == nil {
		t.Fatal("--local with --profile was accepted")
	}
	if err := rejectLocalMix(true, "", "127.0.0.1:9", false, false); err == nil {
		t.Fatal("--local with --endpoint was accepted")
	}
}

func TestResolveTarget(t *testing.T) {
	t.Setenv("ALPACA_HOME", t.TempDir())

	got, err := resolveTarget("", false)
	if err != nil {
		t.Fatalf("resolve empty: %v", err)
	}
	if !got.local || !got.implicit {
		t.Fatalf("empty store = local:%v implicit:%v, want both true", got.local, got.implicit)
	}

	if _, err := config.UpdateProfiles(func(p *config.Profiles) error {
		p.Add(&config.Profile{ID: "abc123abc123", Name: "box", APIKey: "k", LAN: []string{"127.0.0.1:9"}})
		p.Add(&config.Profile{ID: "local", Name: "local", Local: true, Model: "llama3.2:latest"})
		p.Default = "box"
		return nil
	}); err != nil {
		t.Fatalf("seed profiles: %v", err)
	}

	got, err = resolveTarget("", false)
	if err != nil {
		t.Fatalf("resolve default: %v", err)
	}
	if got.local || got.profile == nil || got.profile.Name != "box" {
		t.Fatalf("default target = local:%v profile:%v, want the linked server", got.local, got.profile)
	}

	got, err = resolveTarget("local", false)
	if err != nil {
		t.Fatalf("resolve local by name: %v", err)
	}
	if !got.local || got.implicit {
		t.Fatalf("named local profile = local:%v implicit:%v, want a deliberate local target", got.local, got.implicit)
	}

	got, err = resolveTarget("", true)
	if err != nil {
		t.Fatalf("resolve --local: %v", err)
	}
	if !got.local || got.implicit {
		t.Fatalf("--local = local:%v implicit:%v, want explicit", got.local, got.implicit)
	}

	if _, err := resolveTarget("missing", false); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("missing profile error = %v, want it to name the profile", err)
	}
}

func TestEnsureLocalProfile(t *testing.T) {
	t.Setenv("ALPACA_HOME", t.TempDir())

	profiles, prof, err := ensureLocalProfile()
	if err != nil {
		t.Fatalf("ensure on empty store: %v", err)
	}
	if !prof.Local || profiles.Default != prof.Name {
		t.Fatalf("alone local profile = %+v, default %q", prof, profiles.Default)
	}

	again, prof2, err := ensureLocalProfile()
	if err != nil {
		t.Fatalf("second ensure: %v", err)
	}
	if prof2.Name != prof.Name || len(again.Entries) != 1 {
		t.Fatalf("second ensure created another profile: %+v (%d entries)", prof2, len(again.Entries))
	}
}

func TestPreferLinkedDefaultOnlyReplacesLocal(t *testing.T) {
	p := &config.Profiles{Entries: map[string]*config.Profile{}}
	p.Add(&config.Profile{Name: "local", Local: true})
	remote := &config.Profile{Name: "box", APIKey: "k"}
	p.Add(remote)
	preferLinkedDefault(p, remote)
	if p.Default != "box" {
		t.Fatalf("default = %q, linking should take over from the local daemon", p.Default)
	}

	other := &config.Profile{Name: "shed", APIKey: "k"}
	p.Add(other)
	preferLinkedDefault(p, other)
	if p.Default != "box" {
		t.Fatalf("default = %q, a later link should leave the remote default alone", p.Default)
	}
}

func TestEnsureLocalProfileDoesNotStealALinkedDefault(t *testing.T) {
	t.Setenv("ALPACA_HOME", t.TempDir())

	if _, err := config.UpdateProfiles(func(p *config.Profiles) error {
		// A linked server that happens to be named local — a hostname — must
		// keep both its name and its place as the default.
		p.Add(&config.Profile{ID: "abc123abc123", Name: "local", APIKey: "k"})
		return nil
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	profiles, prof, err := ensureLocalProfile()
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if !prof.Local || prof.Name == "local" {
		t.Fatalf("local profile = %+v, want a distinct name from the linked server", prof)
	}
	if profiles.Default != "local" {
		t.Errorf("default = %q, want the linked server left in place", profiles.Default)
	}
	if len(profiles.Entries) != 2 {
		t.Errorf("entries = %d, want the linked server and the local daemon", len(profiles.Entries))
	}
}
