package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/justin06lee/alpaca/internal/client"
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

// fakeChat stands in for a streamed reply: it delivers the tokens, then ends
// with err.
func fakeChat(err error, tokens ...string) func(func(client.Chunk) error) error {
	return func(onChunk func(client.Chunk) error) error {
		for _, tok := range tokens {
			if cbErr := onChunk(client.Chunk{Content: tok}); cbErr != nil {
				return cbErr
			}
		}
		if err != nil {
			return err
		}
		return onChunk(client.Chunk{Done: true})
	}
}

// ask's output is meant for pipes and redirects, so a call that produced
// nothing must write nothing. It used to end the line regardless.
func TestPrintReplyOnlyEndsALineItStarted(t *testing.T) {
	refused := errors.New("the server rejected this API key")

	var out bytes.Buffer
	if err := printReply(&out, fakeChat(nil, "Hel", "lo")); err != nil {
		t.Fatalf("printReply: %v", err)
	}
	if out.String() != "Hello\n" {
		t.Errorf("a complete reply printed %q, want %q", out.String(), "Hello\n")
	}

	out.Reset()
	if err := printReply(&out, fakeChat(refused)); !errors.Is(err, refused) {
		t.Errorf("err = %v, want the chat's error passed through", err)
	}
	if out.Len() != 0 {
		t.Errorf("a call that failed before any output still wrote %q", out.String())
	}

	// Cut off partway: the line is ended so the error starts on its own.
	out.Reset()
	if err := printReply(&out, fakeChat(refused, "half a sen")); !errors.Is(err, refused) {
		t.Errorf("err = %v, want the chat's error passed through", err)
	}
	if out.String() != "half a sen\n" {
		t.Errorf("a reply cut off partway printed %q, want its line ended", out.String())
	}

	// Frames with no content, such as usage or a search notice, print nothing.
	out.Reset()
	quiet := func(onChunk func(client.Chunk) error) error {
		_ = onChunk(client.Chunk{Event: "search", Detail: "llamas"})
		_ = onChunk(client.Chunk{Usage: &client.Usage{TotalTokens: 3}})
		return onChunk(client.Chunk{Done: true})
	}
	if err := printReply(&out, quiet); err != nil {
		t.Fatalf("printReply: %v", err)
	}
	if out.Len() != 0 {
		t.Errorf("a reply with no content wrote %q", out.String())
	}
}
