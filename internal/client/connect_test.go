package client

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/justin06lee/alpaca/internal/config"
	"github.com/justin06lee/alpaca/internal/discovery"
	"github.com/justin06lee/alpaca/internal/netx"
)

const testKey = "alp_clienttestkeyclienttestkey000"

// fakeGateway serves just enough for the dialer: a health endpoint identifying
// the server, plus whatever extra routes a test needs.
func fakeGateway(t *testing.T, id string, extra http.HandlerFunc) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"ok":true,"id":%q,"name":"fake","service":"alpaca"}`, id)
	})
	if extra != nil {
		mux.HandleFunc("/", extra)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// fakeTLSGateway is the same, over TLS. The real server sniffs both protocols
// on one port, so a public endpoint always speaks TLS; tests of the public path
// have to model that.
func fakeTLSGateway(t *testing.T, id string) (endpoint, fingerprint string) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"ok":true,"id":%q,"name":"fake","service":"alpaca"}`, id)
	})
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	return hostPort(srv.URL), netx.Fingerprint(srv.Certificate().Raw)
}

// hostPort strips the scheme from an httptest URL.
func hostPort(url string) string {
	return strings.TrimPrefix(strings.TrimPrefix(url, "http://"), "https://")
}

func TestConnectPicksTheReachableEndpoint(t *testing.T) {
	live := fakeGateway(t, "server-1", nil)

	prof := &config.Profile{
		ID:     "server-1",
		Name:   "test",
		APIKey: testKey,
		// Two dead hints ahead of the live one: the race must not be derailed
		// by whichever candidate happens to be listed first.
		LAN: []string{"127.0.0.1:1", "192.0.2.1:9", hostPort(live.URL)},
	}

	c, err := Connect(context.Background(), prof, Options{SkipDiscovery: true})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if c.Route().Endpoint != hostPort(live.URL) {
		t.Errorf("connected to %q, want the live endpoint %q", c.Route().Endpoint, hostPort(live.URL))
	}
	if c.Route().Source != SourceHint {
		t.Errorf("source = %q, want hint", c.Route().Source)
	}
}

// A LAN hint captured months ago may now point at a different machine.
func TestConnectRejectsADifferentServer(t *testing.T) {
	stranger := fakeGateway(t, "someone-else", nil)

	prof := &config.Profile{
		ID:     "server-1",
		Name:   "test",
		APIKey: testKey,
		LAN:    []string{hostPort(stranger.URL)},
	}

	_, err := Connect(context.Background(), prof, Options{SkipDiscovery: true, Timeout: 3 * time.Second})
	if err == nil {
		t.Fatal("Connect succeeded against a different server, want failure")
	}
	if !strings.Contains(err.Error(), "different alpaca server") {
		t.Errorf("error = %v, want it to name the identity mismatch", err)
	}
}

func TestConnectRejectsSomethingElseListening(t *testing.T) {
	notAlpaca := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<html>router admin page</html>`)
	}))
	defer notAlpaca.Close()

	prof := &config.Profile{ID: "server-1", Name: "test", APIKey: testKey,
		LAN: []string{hostPort(notAlpaca.URL)}}

	_, err := Connect(context.Background(), prof, Options{SkipDiscovery: true, Timeout: 3 * time.Second})
	if err == nil {
		t.Fatal("Connect succeeded against a non-alpaca server")
	}
}

// The health reply comes from whatever answered at that address, before it has
// proved anything, so it must not be able to make the client read without
// bound. An oversized body is cut off and so fails to parse, however valid the
// JSON would have been had it all been read.
func TestProbeBoundsTheHealthBody(t *testing.T) {
	padding := strings.Repeat("a", 4*maxHealthBody)
	bloated := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"pad":%q,"ok":true,"id":"server-1","service":"alpaca"}`, padding)
	}))
	defer bloated.Close()

	prof := &config.Profile{ID: "server-1", Name: "test", APIKey: testKey}
	_, err := probe(context.Background(), candidate{endpoint: hostPort(bloated.URL)}, prof)
	if err == nil {
		t.Fatal("probe read a health reply far past the cap")
	}
	if !strings.Contains(err.Error(), "not an alpaca server") {
		t.Errorf("error = %v, want the reply rejected as not an alpaca server", err)
	}
}

// LAN must win when both routes work — otherwise a machine in the same room is
// reached by going out to the internet and back.
func TestConnectPrefersLANOverPublic(t *testing.T) {
	lan := fakeGateway(t, "server-1", nil)
	publicEndpoint, fingerprint := fakeTLSGateway(t, "server-1")

	prof := &config.Profile{
		ID: "server-1", Name: "test", APIKey: testKey,
		LAN:         []string{hostPort(lan.URL)},
		Public:      publicEndpoint,
		Fingerprint: fingerprint,
	}

	for i := 0; i < 5; i++ {
		c, err := Connect(context.Background(), prof, Options{SkipDiscovery: true})
		if err != nil {
			t.Fatalf("Connect: %v", err)
		}
		if c.Route().Source != SourceHint {
			t.Fatalf("attempt %d chose %s (%s), want the LAN hint", i, c.Route().Endpoint, c.Route().Source)
		}
	}
}

// When LAN is unreachable the public route must still get its turn.
func TestConnectFallsBackToPublic(t *testing.T) {
	publicEndpoint, fingerprint := fakeTLSGateway(t, "server-1")

	prof := &config.Profile{
		ID: "server-1", Name: "test", APIKey: testKey,
		LAN:         []string{"127.0.0.1:1"}, // refused immediately
		Public:      publicEndpoint,
		Fingerprint: fingerprint,
	}

	c, err := Connect(context.Background(), prof, Options{SkipDiscovery: true})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if c.Route().Source != SourcePublic {
		t.Errorf("source = %q, want public", c.Route().Source)
	}
	if !c.Route().TLS {
		t.Error("the public route must be TLS — that traffic crosses untrusted networks")
	}
}

// The public route runs over TLS with a pinned certificate and no CA involved.
func TestConnectUsesPinnedTLSForPublic(t *testing.T) {
	publicEndpoint, fingerprint := fakeTLSGateway(t, "server-1")

	prof := &config.Profile{
		ID: "server-1", Name: "test", APIKey: testKey,
		Public:      publicEndpoint,
		Fingerprint: fingerprint,
	}

	c, err := Connect(context.Background(), prof, Options{SkipDiscovery: true})
	if err != nil {
		t.Fatalf("Connect over pinned TLS: %v", err)
	}
	if !c.Route().TLS {
		t.Error("route is not marked as TLS")
	}
	if !strings.HasPrefix(c.baseURL, "https://") {
		t.Errorf("baseURL = %q, want https", c.baseURL)
	}
}

func TestConnectFailsPinnedTLSOnWrongFingerprint(t *testing.T) {
	publicEndpoint, _ := fakeTLSGateway(t, "server-1")

	prof := &config.Profile{
		ID: "server-1", Name: "test", APIKey: testKey,
		Public:      publicEndpoint,
		Fingerprint: strings.Repeat("ab", 32), // not this server's certificate
	}

	_, err := Connect(context.Background(), prof, Options{SkipDiscovery: true, Timeout: 4 * time.Second})
	if err == nil {
		t.Fatal("Connect succeeded despite a fingerprint mismatch")
	}
}

func TestConnectErrorNamesEveryRouteTried(t *testing.T) {
	prof := &config.Profile{
		ID: "server-1", Name: "workshop", APIKey: testKey,
		LAN:    []string{"127.0.0.1:1", "127.0.0.1:2"},
		Public: "127.0.0.1:3",
	}

	_, err := Connect(context.Background(), prof, Options{SkipDiscovery: true, Timeout: 4 * time.Second})
	if err == nil {
		t.Fatal("Connect succeeded with no reachable routes")
	}
	for _, want := range []string{"workshop", "127.0.0.1:1", "127.0.0.1:2", "127.0.0.1:3", "alpaca serve"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error message is missing %q:\n%s", want, err)
		}
	}
}

// blackHole accepts connections and never answers them, the way a firewall
// that drops rather than rejects looks from the client.
func blackHole(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	var (
		mu    sync.Mutex
		conns []net.Conn
	)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range conns {
			conn.Close()
		}
	})
	return ln.Addr().String()
}

// When the overall deadline cuts a probe off, its failure and the cancelled
// race are ready at the same instant. The failure used to be dropped on a coin
// toss, leaving "no routes to try" for a profile that plainly had one.
func TestConnectTimeoutStillNamesTheRouteTried(t *testing.T) {
	endpoint := blackHole(t)
	prof := &config.Profile{ID: "server-1", Name: "workshop", APIKey: testKey,
		LAN: []string{endpoint}}

	// Repeated, because the old behaviour was right about half the time.
	for i := 0; i < 20; i++ {
		_, err := Connect(context.Background(), prof, Options{SkipDiscovery: true, Timeout: 50 * time.Millisecond})
		if err == nil {
			t.Fatal("Connect succeeded against a listener that never answers")
		}
		if strings.Contains(err.Error(), "no routes to try") {
			t.Fatalf("attempt %d claimed there was nothing to try:\n%s", i, err)
		}
		if !strings.Contains(err.Error(), endpoint) {
			t.Fatalf("attempt %d did not name the route that timed out:\n%s", i, err)
		}
	}
}

// "No routes to try" is only true when nothing was launched. A route that was
// launched and never reported has to read as tried.
func TestConnectionErrorTellsUntriedFromUnanswered(t *testing.T) {
	prof := &config.Profile{Name: "workshop"}

	none := connectionError(prof, nil, 0).Error()
	if !strings.Contains(none, "no routes to try") {
		t.Errorf("nothing launched: %q, want it to say there were no routes", none)
	}

	silent := connectionError(prof, nil, 2).Error()
	if strings.Contains(silent, "no routes to try") {
		t.Errorf("two routes launched, none reported: %q claims there was nothing to try", silent)
	}
	for _, want := range []string{"workshop", "tried 2 routes", "alpaca serve"} {
		if !strings.Contains(silent, want) {
			t.Errorf("two routes launched, none reported: %q is missing %q", silent, want)
		}
	}
	if one := connectionError(prof, nil, 1).Error(); !strings.Contains(one, "tried 1 route ") {
		t.Errorf("one route launched: %q, want the singular", one)
	}
}

func TestForceEndpointSkipsTheRace(t *testing.T) {
	live := fakeGateway(t, "server-1", nil)
	other := fakeGateway(t, "server-1", nil)

	prof := &config.Profile{ID: "server-1", Name: "test", APIKey: testKey,
		LAN: []string{hostPort(other.URL)}}

	c, err := Connect(context.Background(), prof, Options{ForceEndpoint: hostPort(live.URL)})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if c.Route().Endpoint != hostPort(live.URL) {
		t.Errorf("endpoint = %q, want the forced one", c.Route().Endpoint)
	}
}

// --endpoint picks the address; it must not also waive the trust boundary. A
// forced public address or hostname without --tls used to be probed, and then
// used, over plain HTTP, carrying the API key across the internet in cleartext.
func TestForcedEndpointHonoursTheTrustBoundary(t *testing.T) {
	cases := []struct {
		endpoint string
		forceTLS bool
		wantTLS  bool
	}{
		{"203.0.113.9:8080", false, true},      // public v4
		{"[2001:db8::1]:8080", false, true},    // public v6
		{"home.example.com:8080", false, true}, // hostname: could resolve anywhere
		{"192.168.1.20:8080", false, false},    // private v4
		{"127.0.0.1:8080", false, false},       // loopback
		{"192.168.1.20:8080", true, true},      // --tls wins everywhere
		{"127.0.0.1:8080", true, true},
		{"203.0.113.9:8080", true, true},
	}
	for _, tc := range cases {
		got := forcedCandidate(Options{ForceEndpoint: tc.endpoint, ForceTLS: tc.forceTLS})
		if got.tls != tc.wantTLS {
			t.Errorf("forced %s (ForceTLS=%v): tls = %v, want %v", tc.endpoint, tc.forceTLS, got.tls, tc.wantTLS)
		}
		if got.endpoint != tc.endpoint || got.delay != 0 {
			t.Errorf("forced %s: candidate = %+v, want that endpoint with no delay", tc.endpoint, got)
		}
	}
}

func TestRememberRoutePersistsTheWinner(t *testing.T) {
	t.Setenv("ALPACA_HOME", t.TempDir())
	live := fakeGateway(t, "server-1", nil)

	profiles, err := config.LoadProfiles()
	if err != nil {
		t.Fatalf("LoadProfiles: %v", err)
	}
	name := profiles.Add(&config.Profile{
		ID: "server-1", Name: "test", APIKey: testKey,
		LAN: []string{hostPort(live.URL)},
	})
	if err := profiles.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}

	c, err := Connect(context.Background(), profiles.Entries[name], Options{SkipDiscovery: true})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if err := c.RememberRoute(profiles); err != nil {
		t.Fatalf("RememberRoute: %v", err)
	}

	// Reload from disk to prove it was actually written.
	reloaded, err := config.LoadProfiles()
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := reloaded.Entries[name].LastGood; got != hostPort(live.URL) {
		t.Errorf("LastGood = %q, want %q", got, hostPort(live.URL))
	}
}

// The cached route is tried with no delay, so a working cache should win.
func TestCachedRouteIsPreferred(t *testing.T) {
	cached := fakeGateway(t, "server-1", nil)

	prof := &config.Profile{
		ID: "server-1", Name: "test", APIKey: testKey,
		LastGood: hostPort(cached.URL),
		LAN:      []string{"127.0.0.1:1"},
	}

	c, err := Connect(context.Background(), prof, Options{SkipDiscovery: true})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if c.Route().Source != SourceCached {
		t.Errorf("source = %q, want cached", c.Route().Source)
	}
}

// A stale cache must not be fatal — the other routes still race.
func TestStaleCacheFallsThroughToHints(t *testing.T) {
	live := fakeGateway(t, "server-1", nil)

	prof := &config.Profile{
		ID: "server-1", Name: "test", APIKey: testKey,
		LastGood: "127.0.0.1:1", // machine moved networks since last time
		LAN:      []string{hostPort(live.URL)},
	}

	c, err := Connect(context.Background(), prof, Options{SkipDiscovery: true})
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if c.Route().Endpoint != hostPort(live.URL) {
		t.Errorf("endpoint = %q, want the live hint", c.Route().Endpoint)
	}
}

// Hints are read from a file on disk and plain HTTP carries the API key, so a
// hint that is not verifiably private must be upgraded to TLS, never probed in
// cleartext.
func TestStaticCandidatesUpgradeUntrustedHintsToTLS(t *testing.T) {
	prof := &config.Profile{
		Name:        "trust",
		ID:          "id123",
		Fingerprint: strings.Repeat("ab", 32),
		LAN: []string{
			"192.168.1.20:8080",  // private v4 — plain is fine
			"127.0.0.1:9999",     // loopback — never leaves the machine
			"203.0.113.9:8080",   // global v4 — must be TLS
			"[2001:db8::1]:8080", // global v6 — must be TLS
			"evil.example:8080",  // hostname — could resolve anywhere, must be TLS
		},
	}

	wantTLS := map[string]bool{
		"192.168.1.20:8080":  false,
		"127.0.0.1:9999":     false,
		"203.0.113.9:8080":   true,
		"[2001:db8::1]:8080": true,
		"evil.example:8080":  true,
	}

	cands := staticCandidates(prof, Options{})
	if len(cands) != len(wantTLS) {
		t.Fatalf("got %d candidates, want %d", len(cands), len(wantTLS))
	}
	for _, c := range cands {
		want, ok := wantTLS[c.endpoint]
		if !ok {
			t.Errorf("unexpected candidate %s", c.endpoint)
			continue
		}
		if c.tls != want {
			t.Errorf("candidate %s tls = %v, want %v", c.endpoint, c.tls, want)
		}
	}
}

// Discovered addresses are claims from the network, so when the profile holds a
// pin every discovered route must require the server to prove itself over TLS.
func TestDiscoveredCandidatesArePinnedToTLS(t *testing.T) {
	prof := &config.Profile{ID: "id123", Fingerprint: strings.Repeat("ab", 32)}
	found := &discovery.Result{
		ID:        "id123",
		Endpoints: []string{"192.168.1.20:8080", "[2001:db8::1]:8080"},
	}

	cands := discoveredCandidates(found, prof, Options{})
	if len(cands) != 2 {
		t.Fatalf("got %d candidates, want 2", len(cands))
	}
	for _, c := range cands {
		if !c.tls {
			t.Errorf("discovered candidate %s is plain HTTP; an impersonator answering "+
				"mDNS would be handed the API key", c.endpoint)
		}
	}
}

// A TXT fingerprint that contradicts the pin is a non-starter; the answer as a
// whole is skipped. The openssl colon format must not defeat the comparison.
func TestDiscoveredCandidatesSkipMismatchedFingerprint(t *testing.T) {
	prof := &config.Profile{ID: "id123", Fingerprint: strings.Repeat("ab", 32)}

	mismatched := &discovery.Result{
		ID:          "id123",
		Fingerprint: strings.Repeat("cd", 32),
		Endpoints:   []string{"192.168.1.20:8080"},
	}
	if cands := discoveredCandidates(mismatched, prof, Options{}); len(cands) != 0 {
		t.Errorf("mismatched fingerprint produced %d candidates, want 0", len(cands))
	}

	// Same fingerprint in openssl's colon-separated uppercase form is a match.
	colons := strings.ToUpper(strings.Repeat("AB:", 31) + "AB")
	matching := &discovery.Result{
		ID:          "id123",
		Fingerprint: colons,
		Endpoints:   []string{"192.168.1.20:8080"},
	}
	if cands := discoveredCandidates(matching, prof, Options{}); len(cands) != 1 {
		t.Errorf("matching (colon-format) fingerprint produced %d candidates, want 1", len(cands))
	}
}

// Without a pin there is nothing to verify a certificate against, but a
// discovered global address still must not carry the key in cleartext.
func TestDiscoveredCandidatesWithoutPinStillProtectGlobalRoutes(t *testing.T) {
	prof := &config.Profile{ID: "id123"}
	found := &discovery.Result{
		ID:        "id123",
		Endpoints: []string{"192.168.1.20:8080", "[2001:db8::1]:8080"},
	}

	cands := discoveredCandidates(found, prof, Options{})
	if len(cands) != 2 {
		t.Fatalf("got %d candidates, want 2", len(cands))
	}
	for _, c := range cands {
		wantTLS := c.endpoint == "[2001:db8::1]:8080"
		if c.tls != wantTLS {
			t.Errorf("candidate %s tls = %v, want %v", c.endpoint, c.tls, wantTLS)
		}
	}
}
