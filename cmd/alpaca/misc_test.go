package main

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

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

// Getting the command line wrong is a usage error like a bad flag is: exit 2,
// reported once together with the usage. A well-formed command that names a
// profile which does not exist is an ordinary failure and stays exit 1.
func TestProfilesMistakesAreUsageErrors(t *testing.T) {
	t.Setenv("ALPACA_HOME", t.TempDir())

	for _, args := range [][]string{{"frobnicate"}, {"remove"}, {"rm"}} {
		err := runProfiles(args)
		if !errors.Is(err, errUsage) {
			t.Errorf("profiles %v: err = %v, want a usage error", args, err)
		}
		if code, report := exitStatus(err); code != 2 || report {
			t.Errorf("profiles %v: exit %d, printed again by main = %v; want 2 and false", args, code, report)
		}
	}

	for _, args := range [][]string{{"remove", "nowhere"}, {"default", "nowhere"}} {
		err := runProfiles(args)
		if err == nil || !strings.Contains(err.Error(), `no profile named "nowhere"`) {
			t.Errorf("profiles %v: err = %v, want it to name the missing profile", args, err)
		}
		if code, report := exitStatus(err); code != 1 || !report {
			t.Errorf("profiles %v: exit %d, printed by main = %v; want 1 and true", args, code, report)
		}
	}

	var out bytes.Buffer
	err := profilesMistake(&out, `unknown subcommand "frobnicate"`)
	if !errors.Is(err, errUsage) || !strings.Contains(err.Error(), "frobnicate") {
		t.Errorf("profilesMistake error = %v, want a usage error naming the mistake", err)
	}
	if !strings.HasPrefix(out.String(), "alpaca: unknown subcommand \"frobnicate\"\n\nalpaca profiles — ") {
		t.Errorf("profilesMistake printed %q, want the mistake and then the usage", out.String())
	}
	if n := strings.Count(out.String(), "frobnicate"); n != 1 {
		t.Errorf("the mistake was printed %d times, want once:\n%s", n, out.String())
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

// statusGateway is the least a linked server must do for `alpaca status`:
// identify itself and describe itself. onHealth, when set, runs before the
// health reply.
func statusGateway(t *testing.T, id string, onHealth func()) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if onHealth != nil {
			onHealth()
		}
		fmt.Fprintf(w, `{"ok":true,"id":%q,"name":"fake","service":"alpaca"}`, id)
	})
	mux.HandleFunc("/api/info", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"id":%q,"name":"fake","version":"1.0","models":3,"ollama":{"version":"0.32.5"}}`, id)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

// seedServers saves one profile per name, each with a single LAN hint, and
// returns the store. The server id is the name.
func seedServers(t *testing.T, endpoints map[string]string, def string) *config.Profiles {
	t.Helper()
	profiles, err := config.UpdateProfiles(func(p *config.Profiles) error {
		for name, endpoint := range endpoints {
			p.Add(&config.Profile{ID: name, Name: name, APIKey: "k", LAN: []string{endpoint}})
		}
		p.Default = def
		return nil
	})
	if err != nil {
		t.Fatalf("seed profiles: %v", err)
	}
	return profiles
}

// Servers are probed together and still listed in name order, each with its
// own answer, whichever of them happened to finish first.
func TestReportServersKeepsNameOrder(t *testing.T) {
	t.Setenv("ALPACA_HOME", t.TempDir())

	alpha := statusGateway(t, "alpha", nil)
	gamma := statusGateway(t, "gamma", nil)
	seedServers(t, map[string]string{
		"alpha": alpha,
		"beta":  "127.0.0.1:1", // refused: nothing listens there
		"gamma": gamma,
	}, "gamma")
	// The local daemon is reported elsewhere and is not a server to dial.
	if _, _, err := ensureLocalProfile(); err != nil {
		t.Fatalf("record the local profile: %v", err)
	}
	profiles, err := config.LoadProfiles()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}

	var out bytes.Buffer
	count := reportServers(&out, profiles, 5*time.Second, client.Options{SkipDiscovery: true})
	if count != 3 {
		t.Errorf("reported %d servers, want the 3 linked ones and not the local daemon", count)
	}

	want := "  alpha\n" +
		"    " + alpha + " via hint (http, LATENCY)\n" +
		"    ollama 0.32.5 · 3 models · alpaca 1.0\n" +
		"\n" +
		"  beta\n" +
		"    unreachable\n" +
		"    could not reach \"beta\" on any known route:\n" +
		"    - 127.0.0.1:1 (hint): REASON\n" +
		"    \n" +
		"    Check that `alpaca serve` is running on the other machine. If it moved to a " +
		"different network, re-run `alpaca link` there with a fresh connect string.\n" +
		"\n" +
		"* gamma\n" +
		"    " + gamma + " via hint (http, LATENCY)\n" +
		"    ollama 0.32.5 · 3 models · alpaca 1.0\n" +
		"\n"
	got := regexp.MustCompile(`\(http, [^)]*\)`).ReplaceAllString(out.String(), "(http, LATENCY)")
	got = regexp.MustCompile(`\(hint\): .*`).ReplaceAllString(got, "(hint): REASON")
	if got != want {
		t.Errorf("status listing changed.\n--- got ---\n%s--- want ---\n%s", got, want)
	}

	// The winning routes are remembered, for the servers that had one.
	reloaded, err := config.LoadProfiles()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	for name, endpoint := range map[string]string{"alpha": alpha, "beta": "", "gamma": gamma} {
		if got := reloaded.Entries[name].LastGood; got != endpoint {
			t.Errorf("%s: LastGood = %q, want %q", name, got, endpoint)
		}
	}
}

// Each server holds its health reply until all of them have been asked. Only
// probing them at the same time gets any of them to answer: one after another,
// the first would wait out its budget for a second probe that has not begun.
func TestProbeServersDialsThemTogether(t *testing.T) {
	t.Setenv("ALPACA_HOME", t.TempDir())

	names := []string{"alpha", "beta", "gamma"}
	var arrived sync.WaitGroup
	arrived.Add(len(names))
	everyone := make(chan struct{})
	go func() {
		arrived.Wait()
		close(everyone)
	}()
	giveUp := make(chan struct{})

	endpoints := map[string]string{}
	for _, name := range names {
		var once sync.Once
		endpoints[name] = statusGateway(t, name, func() {
			once.Do(arrived.Done)
			select {
			case <-everyone:
			case <-giveUp:
			}
		})
	}
	// Let a blocked handler go when the test ends, so a failure reports
	// instead of hanging. Registered after the servers so it runs before
	// their shutdown, which waits for handlers to return.
	t.Cleanup(func() { close(giveUp) })
	profiles := seedServers(t, endpoints, "alpha")

	statuses := probeServers(profiles, names, 3*time.Second, client.Options{SkipDiscovery: true})
	if len(statuses) != len(names) {
		t.Fatalf("got %d statuses for %d servers", len(statuses), len(names))
	}
	for i, status := range statuses {
		if status.name != names[i] {
			t.Errorf("status %d is for %q, want %q: the order was not kept", i, status.name, names[i])
		}
		if status.err != nil {
			t.Errorf("%s: %v\n(its probe did not overlap with the others)", status.name, status.err)
		}
	}
}
