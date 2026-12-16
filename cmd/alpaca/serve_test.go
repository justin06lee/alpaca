package main

import (
	"errors"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/justin06lee/alpaca/internal/connect"
)

func TestCertHostsAlwaysCoverLoopback(t *testing.T) {
	hosts := certHosts("")
	for _, want := range []string{"localhost", "127.0.0.1", "::1"} {
		found := false
		for _, h := range hosts {
			if h == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("certHosts is missing %q", want)
		}
	}
}

func TestCertHostsIncludeThePublicHost(t *testing.T) {
	hosts := certHosts("example.com:8080")
	found := false
	for _, h := range hosts {
		if h == "example.com" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("certHosts(%q) did not include the public host: %v", "example.com:8080", hosts)
	}

	// A public address without a port must not sneak in malformed.
	for _, h := range certHosts("no-port-here") {
		if h == "no-port-here" {
			t.Error("certHosts accepted a public address that is not host:port")
		}
	}
}

func TestCertHostsHostnameGetsLocalSuffixOnce(t *testing.T) {
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		t.Skip("no hostname on this machine")
	}
	var locals int
	for _, h := range certHosts("") {
		if h == strings.TrimSuffix(hostname, ".local")+".local" || h == hostname+".local" {
			locals++
		}
	}
	if strings.HasSuffix(hostname, ".local") && locals > 1 {
		t.Errorf("a .local hostname was suffixed again: %v", certHosts(""))
	}
}

func TestTrimHintsCapsTheList(t *testing.T) {
	long := []string{"a:1", "b:1", "c:1", "d:1", "e:1", "f:1"}
	if got := trimHints(long); len(got) != maxLANHints {
		t.Errorf("trimHints kept %d hints, want %d", len(got), maxLANHints)
	}
	short := []string{"a:1"}
	if got := trimHints(short); len(got) != 1 {
		t.Errorf("trimHints shortened an already-short list: %v", got)
	}
}

func TestBuildSearchOffByDefault(t *testing.T) {
	// Off by default means off until installed: a fresh home has none.
	t.Setenv("ALPACA_HOME", t.TempDir())
	provider, note, err := buildSearch("", "ignored", &ownSearch{})
	if err != nil {
		t.Fatalf("buildSearch: %v", err)
	}
	if provider != nil {
		t.Error("no --search flag still produced a provider")
	}
	if !strings.Contains(note, "off") {
		t.Errorf("note = %q, want it to say search is off", note)
	}
}

func TestBuildSearchRejectsUnknownKinds(t *testing.T) {
	if _, _, err := buildSearch("bing", "", &ownSearch{}); err == nil || !strings.Contains(err.Error(), "searxng") {
		t.Errorf("err = %v, want a rejection naming the supported provider", err)
	}
}

// An instance that is not answering yet is a warning, not a refusal to start.
func TestBuildSearchToleratesAnUnreachableInstance(t *testing.T) {
	provider, note, err := buildSearch("searxng", "http://127.0.0.1:1", &ownSearch{})
	if err != nil {
		t.Fatalf("buildSearch treated an unreachable instance as fatal: %v", err)
	}
	if provider == nil {
		t.Fatal("no provider despite a valid configuration")
	}
	if !strings.Contains(note, "not responding") {
		t.Errorf("note = %q, want it to flag the instance as not responding yet", note)
	}
}

func TestShortenErrorKeepsTheBannerReadable(t *testing.T) {
	long := errors.New(strings.Repeat("x", 200) + "\nsecond line")
	got := shortenError(long)
	if len(got) > 120 {
		t.Errorf("shortened error is still %d characters", len(got))
	}
	if strings.Contains(got, "\n") {
		t.Errorf("shortened error still spans lines: %q", got)
	}
	if !strings.HasPrefix(got, "unavailable: ") {
		t.Errorf("shortened error lost its prefix: %q", got)
	}

	// Router and SOAP error text is not always ASCII. The cut used to land
	// wherever byte 90 fell, which for these is the middle of a character.
	for _, text := range []string{
		strings.Repeat("é", 200),       // two bytes each
		"x" + strings.Repeat("é", 200), // the same, shifted onto odd offsets
		strings.Repeat("路由器", 60),      // three bytes each
		"xx" + strings.Repeat("🦙", 60), // four bytes each
	} {
		got := shortenError(errors.New(text))
		if !utf8.ValidString(got) {
			t.Errorf("shortenError cut a character in half: %q", got)
		}
		if len(got) > 120 {
			t.Errorf("shortened error is still %d bytes: %q", len(got), got)
		}
		if !strings.HasSuffix(got, "…") {
			t.Errorf("shortened error does not show it was cut: %q", got)
		}
	}

	multi := errors.New("first line\nsecond line")
	if got := shortenError(multi); !strings.Contains(got, "first line") || strings.Contains(got, "second") {
		t.Errorf("shortenError kept the wrong line: %q", got)
	}
}

// --public is checked before anything starts. It used to be noticed only when
// the connect string was built, by which point the port was bound, mDNS was
// announcing, and the router had been asked for a forward.
func TestValidatePublic(t *testing.T) {
	for _, ok := range []string{
		"", // not given
		"1.2.3.4:8080",
		"[2001:db8::1]:8443",
		"home.example.com:8080",
		"home.example.com:65535",
	} {
		if err := validatePublic(ok); err != nil {
			t.Errorf("validatePublic(%q) = %v, want it accepted", ok, err)
		}
	}

	for _, bad := range []string{
		"example.com",             // no port
		":8080",                   // no host
		"host:0",                  // not a usable port
		"host:port",               // not a number
		"host:65536",              // out of range
		"host:-1",                 // a sign is not a port
		"2001:db8::1:8443",        // IPv6 without brackets
		"http://example.com:8080", // a URL, not an address
		"user@example.com:8080",   // URL syntax the connect string refuses
		"example.com:8080/path",   //
		"home example.com:8080",   // whitespace
		"home.example.com:8080\n", //
	} {
		err := validatePublic(bad)
		if err == nil {
			t.Errorf("validatePublic(%q) accepted a malformed address", bad)
			continue
		}
		if !strings.Contains(err.Error(), "HOST:PORT") {
			t.Errorf("validatePublic(%q) = %v, want it to show the expected shape", bad, err)
		}
	}
}

// Anything validatePublic lets through must also be acceptable to the connect
// string, or the late failure it exists to prevent comes straight back.
func TestValidatePublicAgreesWithTheConnectString(t *testing.T) {
	for _, addr := range []string{
		"1.2.3.4:8080", "[2001:db8::1]:8443", "home.example.com:8080",
		"example.com", ":8080", "host:0", "host:port", "user@example.com:8080",
		"example.com:8080/path", "home example.com:8080", "back\\slash:80", "q?x:80", "h#x:80",
	} {
		_, encodeErr := connect.Bundle{ID: "abc123abc123", Key: "k", Public: addr}.Encode()
		if validErr := validatePublic(addr); (validErr == nil) != (encodeErr == nil) {
			t.Errorf("%q: validatePublic = %v but the connect string says %v", addr, validErr, encodeErr)
		}
	}
}

// With --port 0 the system picks the port, so what gets advertised has to come
// from the listener. The flag's value would announce port 0 everywhere.
func TestListenerPortIsTheOneActuallyBound(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	got := listenerPort(ln, 0)
	if got == 0 {
		t.Fatal("listenerPort returned the requested 0 instead of the port the system chose")
	}
	_, want, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatalf("split %s: %v", ln.Addr(), err)
	}
	if strconv.Itoa(got) != want {
		t.Errorf("listenerPort = %d, want %s", got, want)
	}

	// A listener with no TCP port to read falls back to what was asked for.
	if got := listenerPort(notTCP{ln}, 8080); got != 8080 {
		t.Errorf("listenerPort on a non-TCP listener = %d, want the requested 8080", got)
	}
}

type notTCP struct{ net.Listener }

func (notTCP) Addr() net.Addr { return &net.UnixAddr{Name: "alpaca.sock", Net: "unix"} }

// "Already in use" is recognised from the error's value, by really colliding
// with a bound port, instead of from the English text of the message.
func TestAddrInUse(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer held.Close()

	second, err := net.Listen("tcp", held.Addr().String())
	if err == nil {
		second.Close()
		t.Skip("this system allowed the same address to be bound twice")
	}
	if !addrInUse(err) {
		t.Errorf("addrInUse(%v) = false for a port that is held", err)
	}
	// The value, not the wording: the same error as another locale would
	// phrase it.
	if !addrInUse(reworded{err}) {
		t.Errorf("addrInUse only recognised %v by its English text", err)
	}

	if addrInUse(nil) {
		t.Error("addrInUse(nil) = true")
	}
	// Some other reason a listen fails is not a port collision.
	_, err = net.Listen("tcp", "256.256.256.256:0")
	if err == nil {
		t.Fatal("listening on an impossible address succeeded")
	}
	if addrInUse(err) {
		t.Errorf("addrInUse(%v) = true for an unrelated listen failure", err)
	}
}

// reworded keeps an error's chain and replaces its message.
type reworded struct{ cause error }

func (r reworded) Error() string { return "adresse déjà utilisée" }
func (r reworded) Unwrap() error { return r.cause }

// Both ways out of serve wait here for the router to be told the forward is
// gone, and neither may hang on a router that never answers.
func TestWaitForRelease(t *testing.T) {
	if !waitForRelease(nil, time.Hour) {
		t.Error("no port forward to release was reported as a timeout")
	}

	released := make(chan struct{})
	close(released)
	if !waitForRelease(released, time.Hour) {
		t.Error("a forward already released was reported as a timeout")
	}

	later := make(chan struct{})
	go func() {
		time.Sleep(20 * time.Millisecond)
		close(later)
	}()
	if !waitForRelease(later, 10*time.Second) {
		t.Error("a release that arrived inside the limit was reported as a timeout")
	}

	start := time.Now()
	if waitForRelease(make(chan struct{}), 30*time.Millisecond) {
		t.Error("a release that never came was reported as done")
	}
	if waited := time.Since(start); waited > 5*time.Second {
		t.Errorf("gave up after %s, far past the limit", waited)
	}
}

// --search-url without --search looks like it should point search at that
// instance. It does not, and the server used to say nothing.
func TestIgnoredSearchFlagsWarnWithoutSearch(t *testing.T) {
	cases := []struct {
		name  string
		kind  string
		given []string
		want  string // "" means no warning
	}{
		{"nothing search-related", "", []string{"port", "name"}, ""},
		{"search on, tuned", "searxng", []string{"search", "search-url", "search-rounds"}, ""},
		{"url alone", "", []string{"search-url"},
			"warning: --search-url has no effect without --search searxng"},
		// Results and rounds tune alpaca's own search too, so only the url
		// is idle without --search searxng.
		{"url and rounds", "", []string{"port", "search-rounds", "search-url"},
			"warning: --search-url has no effect without --search searxng"},
		{"results and rounds", "", []string{"search-results", "search-rounds"}, ""},
		// buildSearch treats a blank --search as off, so this is the same mistake.
		{"blank search", "  ", []string{"search", "search-url"},
			"warning: --search-url has no effect without --search searxng"},
	}
	for _, tc := range cases {
		if got := ignoredSearchFlags(tc.kind, tc.given); got != tc.want {
			t.Errorf("%s: warning = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The note is printed whenever part of the identity was minted, which is not
// only a first run: a server.json missing its key gets just the key replaced.
func TestFreshIdentityNoteDoesNotClaimAFirstRun(t *testing.T) {
	if strings.Contains(freshIdentityNote, "first run") {
		t.Errorf("note = %q, which is false when only a lost key was re-minted", freshIdentityNote)
	}
	if !strings.Contains(freshIdentityNote, "saved") {
		t.Errorf("note = %q, want it to say the identity persists", freshIdentityNote)
	}
}

// --port is checked with the other flags, before the daemon is probed or an
// identity is written, not left for net.Listen to refuse later.
func TestValidatePort(t *testing.T) {
	for _, ok := range []int{0, 1, 80, 8080, 65535} {
		if err := validatePort(ok); err != nil {
			t.Errorf("validatePort(%d) = %v, want it accepted", ok, err)
		}
	}
	for _, bad := range []int{-1, -8080, 65536, 70000, 1 << 20} {
		err := validatePort(bad)
		if err == nil {
			t.Errorf("validatePort(%d) accepted a port that cannot exist", bad)
			continue
		}
		for _, want := range []string{"--port", "0 to 65535", strconv.Itoa(bad)} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("validatePort(%d) = %v, missing %q", bad, err, want)
			}
		}
	}
}

// The flag checks run before serve touches anything. The daemon address here
// refuses connections, so a check that ran late would surface as "cannot
// reach ollama" instead of naming the flag.
func TestServeChecksItsFlagsBeforeStarting(t *testing.T) {
	bin := buildAlpaca(t)

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--port", "70000"}, "alpaca: --port wants a number from 0 to 65535"},
		{[]string{"--port", "-1"}, "alpaca: --port wants a number from 0 to 65535"},
		{[]string{"--public", "example.com"}, "alpaca: --public wants HOST:PORT"},
	} {
		args := append([]string{"serve", "--ollama", "http://127.0.0.1:1"}, tc.args...)
		code, stdout, stderr := runAlpaca(t, bin, args...)
		if code != 1 {
			t.Errorf("alpaca %v exited %d, want 1", args, code)
		}
		if !strings.Contains(stderr, tc.want) {
			t.Errorf("alpaca %v: stderr = %q, want %q", args, stderr, tc.want)
		}
		if strings.Contains(stderr, "ollama") || stdout != "" {
			t.Errorf("alpaca %v got as far as starting up:\nstdout: %s\nstderr: %s", args, stdout, stderr)
		}
	}
}
