package discovery

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/libp2p/zeroconf/v2"
)

func TestFromEntryParsesTXTRecords(t *testing.T) {
	entry := &zeroconf.ServiceEntry{
		Port: 8080,
		Text: []string{"v=1", "id=abc123", "name=workshop", "fp=deadbeef", "junk-without-equals"},
	}
	entry.Instance = "workshop"
	entry.AddrIPv4 = append(entry.AddrIPv4, parseIP(t, "192.168.1.20"))
	entry.AddrIPv6 = append(entry.AddrIPv6,
		parseIP(t, "fe80::1"),                // link-local: unusable without a zone
		parseIP(t, "2001:db8:1234:5678::30"), // global: fine
	)

	got := fromEntry(entry)

	if got.ID != "abc123" || got.Name != "workshop" || got.Fingerprint != "deadbeef" {
		t.Errorf("parsed = %+v, want the TXT values", got)
	}
	// IPv4 first, link-local v6 dropped.
	want := []string{"192.168.1.20:8080", "[2001:db8:1234:5678::30]:8080"}
	if len(got.Endpoints) != len(want) {
		t.Fatalf("endpoints = %v, want %v", got.Endpoints, want)
	}
	for i := range want {
		if got.Endpoints[i] != want[i] {
			t.Errorf("endpoints = %v, want %v", got.Endpoints, want)
		}
	}
}

func TestFromEntryIgnoresForeignServices(t *testing.T) {
	entry := &zeroconf.ServiceEntry{Port: 80, Text: []string{"something=else"}}
	entry.AddrIPv4 = append(entry.AddrIPv4, parseIP(t, "10.0.0.1"))

	// No id means it is not an alpaca server; browse() drops these.
	if got := fromEntry(entry); got.ID != "" {
		t.Errorf("ID = %q, want empty for a non-alpaca service", got.ID)
	}
}

// mDNS answers are unauthenticated, and `alpaca discover` prints these fields
// to a terminal. Anyone on the LAN could otherwise clear the screen or draw a
// convincing extra line of output.
func TestFromEntryStripsControlCharacters(t *testing.T) {
	entry := &zeroconf.ServiceEntry{
		Port: 8080,
		Text: []string{
			"id=abc\x1b]0;retitled\x07123",
			"name=box\x1b[2J\x1b[H\nother-box  deadbeef  (linked as \"home\")",
			"fp=dead\r\nbeef\u009b31m\x00",
		},
	}
	entry.Instance = "ignored"
	entry.AddrIPv4 = append(entry.AddrIPv4, parseIP(t, "192.168.1.20"))

	got := fromEntry(entry)

	for field, value := range map[string]string{"id": got.ID, "name": got.Name, "fingerprint": got.Fingerprint} {
		if strings.ContainsFunc(value, unicode.IsControl) {
			t.Errorf("%s still carries control characters: %q", field, value)
		}
	}
	// Only the control characters go; the rest is left for the user to see.
	if want := `box[2J[Hother-box  deadbeef  (linked as "home")`; got.Name != want {
		t.Errorf("name = %q, want %q", got.Name, want)
	}
	if want := "abc]0;retitled123"; got.ID != want {
		t.Errorf("id = %q, want %q", got.ID, want)
	}
	if want := "deadbeef31m"; got.Fingerprint != want {
		t.Errorf("fingerprint = %q, want %q", got.Fingerprint, want)
	}

	// Bidirectional controls are format characters, not control characters,
	// but on a terminal they reorder what surrounds them: with an override in
	// the right place, one name reads as another.
	bidi := []rune{0x061C, 0x200E, 0x200F, 0x202A, 0x202B, 0x202C, 0x202D, 0x202E, 0x2066, 0x2067, 0x2068, 0x2069}
	for _, r := range bidi {
		entry := &zeroconf.ServiceEntry{Port: 8080, Text: []string{
			"id=ab" + string(r) + "c",
			"name=work" + string(r) + "shop",
			"fp=de" + string(r) + "ad",
		}}
		entry.Instance = "ignored"

		got := fromEntry(entry)
		if got.ID != "abc" || got.Name != "workshop" || got.Fingerprint != "dead" {
			t.Errorf("%U survived: id %+q, name %+q, fingerprint %+q", r, got.ID, got.Name, got.Fingerprint)
		}
	}
	// With no name in TXT, the instance name is what gets shown.
	fallback := &zeroconf.ServiceEntry{Port: 8080, Text: []string{"id=abc"}}
	fallback.Instance = "work\u202eshop"
	if got := fromEntry(fallback); got.Name != "workshop" {
		t.Errorf("instance name kept a bidi override: %+q", got.Name)
	}

	// The zero-width joiners sit in the same Unicode category, and names in
	// several scripts are not spelled correctly without them.
	for _, r := range []rune{0x200C, 0x200D} {
		entry := &zeroconf.ServiceEntry{Port: 8080, Text: []string{"id=abc", "name=a" + string(r) + "b"}}
		if got, want := fromEntry(entry).Name, "a"+string(r)+"b"; got != want {
			t.Errorf("%U was stripped from a name: got %+q, want %+q", r, got, want)
		}
	}
}

// With no name in TXT the instance name is shown instead, and it is just as
// much the sender's to choose.
func TestFromEntrySanitizesTheInstanceNameFallback(t *testing.T) {
	entry := &zeroconf.ServiceEntry{Port: 8080, Text: []string{"id=abc123"}}
	entry.Instance = "work\x1b[31mshop\n"
	entry.AddrIPv4 = append(entry.AddrIPv4, parseIP(t, "192.168.1.20"))

	if got := fromEntry(entry); got.Name != "work[31mshop" {
		t.Errorf("name = %q, want the instance name without control characters", got.Name)
	}
}

func TestFromEntryCapsFieldLengths(t *testing.T) {
	entry := &zeroconf.ServiceEntry{
		Port: 8080,
		Text: []string{
			"id=" + strings.Repeat("a", 500),
			"name=" + strings.Repeat("é", 500),
			"fp=" + strings.Repeat("f", 500),
		},
	}
	entry.AddrIPv4 = append(entry.AddrIPv4, parseIP(t, "192.168.1.20"))

	got := fromEntry(entry)

	if n := utf8.RuneCountInString(got.ID); n != maxIDLen {
		t.Errorf("id is %d characters, want it capped at %d", n, maxIDLen)
	}
	if n := utf8.RuneCountInString(got.Name); n != maxNameLen {
		t.Errorf("name is %d characters, want it capped at %d", n, maxNameLen)
	}
	if !utf8.ValidString(got.Name) {
		t.Errorf("name was cut mid-character: %q", got.Name)
	}
	if n := utf8.RuneCountInString(got.Fingerprint); n != maxFingerprintLen {
		t.Errorf("fingerprint is %d characters, want it capped at %d", n, maxFingerprintLen)
	}
}

// answer is a usable alpaca answer carrying the given id.
func answer(t *testing.T, id string) *zeroconf.ServiceEntry {
	t.Helper()
	entry := &zeroconf.ServiceEntry{Port: 8080, Text: []string{"id=" + id}}
	entry.AddrIPv4 = append(entry.AddrIPv4, parseIP(t, "192.168.1.20"))
	return entry
}

// queued returns a closed channel holding one alpaca answer per id, as the
// resolver leaves it at the end of a scan.
func queued(t *testing.T, ids ...string) chan *zeroconf.ServiceEntry {
	t.Helper()
	entries := make(chan *zeroconf.ServiceEntry, len(ids))
	for _, id := range ids {
		entries <- answer(t, id)
	}
	close(entries)
	return entries
}

// finishes fails the test, rather than hanging it, if run does not return.
func finishes(t *testing.T, run func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		run()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("deliver is still waiting on a channel nobody will close")
	}
}

// "Returning false from onResult stops the scan." Answers already in flight
// still have to be read, or the resolver blocks on its send — but they used to
// be handed to onResult as well, after it had said stop.
func TestDeliverStopsCallingBackOnceToldToStop(t *testing.T) {
	entries := queued(t, "one", "two", "three")

	var delivered []string
	stops := 0
	finishes(t, func() {
		deliver(entries, nil, func(r Result) bool {
			delivered = append(delivered, r.ID)
			return false
		}, func() { stops++ })
	})

	if len(delivered) != 1 || delivered[0] != "one" {
		t.Errorf("delivered %v, want only the answer that ended the scan", delivered)
	}
	if stops != 1 {
		t.Errorf("stop called %d times, want 1", stops)
	}
	if left := len(entries); left != 0 {
		t.Errorf("%d answers were left unread; the resolver would block sending them", left)
	}
}

// The ordinary end of a scan: the resolver closes the channel, and that alone
// is enough.
func TestDeliverKeepsGoingWhileAsked(t *testing.T) {
	entries := queued(t, "one", "two", "three")

	var delivered []string
	finishes(t, func() {
		deliver(entries, nil, func(r Result) bool {
			delivered = append(delivered, r.ID)
			return true
		}, func() { t.Error("stop called although onResult never asked for it") })
	})

	if len(delivered) != 3 {
		t.Errorf("delivered %v, want all three answers", delivered)
	}
}

// A scan that fails before it starts — no interface can join the multicast
// group — never closes the channel. deliver used to wait on it forever, so
// `alpaca discover` hung instead of printing the error.
func TestDeliverReturnsOnQuitWhenTheChannelIsNeverClosed(t *testing.T) {
	entries := make(chan *zeroconf.ServiceEntry, 8) // never closed
	quit := make(chan struct{})
	close(quit)

	finishes(t, func() {
		deliver(entries, quit, func(Result) bool {
			t.Error("onResult called although nothing was found")
			return true
		}, func() {})
	})
}

// Quitting must not cost the answers that made it into the buffer just before
// the scan ended. Repeated because, with both channels ready, which one deliver
// sees first is down to chance.
func TestDeliverDrainsBufferedAnswersBeforeQuitting(t *testing.T) {
	for i := 0; i < 50; i++ {
		entries := make(chan *zeroconf.ServiceEntry, 8) // never closed
		for _, id := range []string{"one", "two", "three"} {
			entries <- answer(t, id)
		}
		quit := make(chan struct{})
		close(quit)

		var delivered []string
		finishes(t, func() {
			deliver(entries, quit, func(r Result) bool {
				delivered = append(delivered, r.ID)
				return true
			}, func() {})
		})

		if len(delivered) != 3 || delivered[0] != "one" || delivered[2] != "three" {
			t.Fatalf("delivered %v, want all three buffered answers in order", delivered)
		}
	}
}

// The stop still holds on the way out: buffered answers are read, not
// delivered.
func TestDeliverHonoursTheStopWhileDrainingOnQuit(t *testing.T) {
	entries := make(chan *zeroconf.ServiceEntry, 8) // never closed
	for _, id := range []string{"one", "two", "three"} {
		entries <- answer(t, id)
	}
	quit := make(chan struct{})
	close(quit)

	var delivered []string
	finishes(t, func() {
		deliver(entries, quit, func(r Result) bool {
			delivered = append(delivered, r.ID)
			return false
		}, func() {})
	})

	if len(delivered) != 1 {
		t.Errorf("delivered %v, want only the answer that ended the scan", delivered)
	}
	if left := len(entries); left != 0 {
		t.Errorf("%d answers were left unread", left)
	}
}

// A genuine advertise-then-discover round trip over the loopback/local
// interfaces. Skipped when the environment blocks multicast, which is common in
// containers and locked-down CI.
func TestAdvertiseAndFind(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping multicast test in short mode")
	}

	const id = "testserver01"
	ad, err := Advertise(id, "test-instance", 18080, "fingerprint123")
	if err != nil {
		t.Skipf("cannot advertise on this network: %v", err)
	}
	defer ad.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()

	got, err := Find(ctx, id)
	if err != nil {
		t.Skipf("multicast discovery unavailable in this environment: %v", err)
	}

	if got.ID != id {
		t.Errorf("ID = %q, want %q", got.ID, id)
	}
	if got.Fingerprint != "fingerprint123" {
		t.Errorf("fingerprint = %q, want it carried in TXT", got.Fingerprint)
	}
	if len(got.Endpoints) == 0 {
		t.Error("no endpoints discovered")
	}
	t.Logf("discovered %s (%s) at %v", got.Name, got.ID, got.Endpoints)
}

// Find must not return some other alpaca server that happens to be on the
// network.
func TestFindIgnoresOtherServers(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping multicast test in short mode")
	}

	ad, err := Advertise("otherserver99", "other-instance", 18081, "fp")
	if err != nil {
		t.Skipf("cannot advertise on this network: %v", err)
	}
	defer ad.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	if got, err := Find(ctx, "theonewewant"); err == nil {
		t.Errorf("Find returned %+v for an id that was never advertised", got)
	}
}

func parseIP(t *testing.T, s string) net.IP {
	t.Helper()
	ip := net.ParseIP(s)
	if ip == nil {
		t.Fatalf("bad test IP %q", s)
	}
	return ip
}
