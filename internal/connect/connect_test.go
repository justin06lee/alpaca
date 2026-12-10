package connect

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func sample() Bundle {
	return Bundle{
		ID:          "a1b2c3d4e5f6",
		Name:        "workshop",
		Key:         "alp_0123456789abcdefghijklmnopqrstuv",
		Fingerprint: "aa:bb:cc",
		LAN:         []string{"192.168.1.20:8080", "10.0.0.5:8080"},
		Public:      "203.0.113.9:8080",
	}
}

func TestRoundTrip(t *testing.T) {
	want := sample()
	encoded, err := want.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if !strings.HasPrefix(encoded, Scheme+":") {
		t.Fatalf("encoded string %q lacks the %q prefix", encoded, Scheme)
	}

	got, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if got.ID != want.ID || got.Key != want.Key || got.Fingerprint != want.Fingerprint {
		t.Errorf("identity fields did not survive round trip: %+v", got)
	}
	if got.Public != want.Public || len(got.LAN) != len(want.LAN) || got.LAN[0] != want.LAN[0] {
		t.Errorf("endpoints did not survive round trip: %+v", got)
	}
}

// A connect string is copied by hand out of a terminal, so it arrives wrapped,
// indented, or padded with stray spaces. All of those must still decode.
func TestDecodeToleratesWhitespace(t *testing.T) {
	encoded, err := sample().Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}

	mangled := []string{
		"  " + encoded + "  ",
		encoded[:20] + "\n" + encoded[20:],
		encoded[:15] + " \t\r\n " + encoded[15:],
		"\n" + encoded + "\n",
	}
	for _, in := range mangled {
		got, err := Decode(in)
		if err != nil {
			t.Errorf("Decode(%q): %v", in, err)
			continue
		}
		if got.ID != sample().ID {
			t.Errorf("Decode(%q) returned wrong bundle %+v", in, got)
		}
	}
}

func TestDecodeRejectsBadInput(t *testing.T) {
	valid, err := sample().Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}

	cases := []struct {
		name string
		in   string
	}{
		{"empty", ""},
		{"whitespace only", "   \n  "},
		{"no scheme", "justsomerandomtext"},
		{"wrong scheme", "alpaca99:" + strings.TrimPrefix(valid, Scheme+":")},
		{"corrupt payload", Scheme + ":!!!not-base64!!!"},
		{"truncated payload", valid[:len(valid)-12]},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Decode(tc.in); err == nil {
				t.Fatalf("Decode(%q) succeeded, want error", tc.in)
			}
		})
	}
}

func TestEncodeRequiresEssentials(t *testing.T) {
	cases := map[string]Bundle{
		"no id":        {Key: "k", LAN: []string{"h:1"}},
		"no key":       {ID: "i", LAN: []string{"h:1"}},
		"no endpoints": {ID: "i", Key: "k"},
	}
	for name, b := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := b.Encode(); err == nil {
				t.Fatalf("Encode(%+v) succeeded, want error", b)
			}
		})
	}
}

// encodeUnchecked builds a connect string without Encode's validation, the way
// a hand-assembled or damaged one would arrive at Decode.
func encodeUnchecked(t *testing.T, b Bundle) string {
	t.Helper()
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return Scheme + ":" + base64.RawURLEncoding.EncodeToString(raw)
}

// An endpoint that is not host:port used to be accepted, saved into the
// profile by `alpaca link`, and only fail later as an opaque dial error.
func TestMalformedEndpointsAreRejected(t *testing.T) {
	bad := []struct {
		name     string
		endpoint string
	}{
		{"no port", "example.com"},
		{"bare ip", "192.168.1.20"},
		{"empty host", ":8080"},
		{"empty port", "host:"},
		{"empty string", ""},
		{"port zero", "host:0"},
		{"port too large", "host:65536"},
		{"negative port", "host:-1"},
		{"signed port", "host:+8080"},
		{"named port", "host:http"},
		{"url instead of address", "http://host:8080"},
		{"trailing path", "host:8080/v1"},
		{"unbracketed ipv6", "fd00::1:8080"},
		{"inner space", "ho st:8080"},
		{"trailing newline", "host:8080\n"},
		{"tab", "host\t:8080"},
		{"control character", "host\x1b[31m:8080"},
		{"nul", "host\x00:8080"},
		// URL syntax in the host would redirect the request the client builds.
		{"userinfo", "trusted.example@evil.example:8080"},
		{"path in host", "host/path:8080"},
		{"query in host", "host?x=1:8080"},
		{"fragment in host", "host#frag:8080"},
		{"backslash in host", `host\evil.example:8080`},
		{"userinfo before ipv6", "[user@fd00::1]:8080"},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			asLAN := sample()
			asLAN.LAN = []string{"192.168.1.20:8080", tc.endpoint}
			asPublic := sample()
			asPublic.Public = tc.endpoint

			for where, b := range map[string]Bundle{"lan": asLAN, "public": asPublic} {
				// An empty public endpoint just means there is none.
				if where == "public" && tc.endpoint == "" {
					continue
				}
				if _, err := b.Encode(); err == nil {
					t.Errorf("Encode accepted %s endpoint %q", where, tc.endpoint)
				}
				_, err := Decode(encodeUnchecked(t, b))
				if err == nil {
					t.Errorf("Decode accepted %s endpoint %q", where, tc.endpoint)
					continue
				}
				// %q, so the user can see which endpoint — and any invisible
				// character in it.
				if !strings.Contains(err.Error(), fmt.Sprintf("%q", tc.endpoint)) {
					t.Errorf("error %q does not name the %s endpoint %q", err, where, tc.endpoint)
				}
			}
		})
	}
}

func TestWellFormedEndpointsAreAccepted(t *testing.T) {
	good := []string{
		"192.168.1.20:8080",
		"100.64.0.7:8080",
		"workshop.local:8080",
		"example.com:443",
		"localhost:1",
		"host:65535",
		"[fd00::1]:8080",
		"[::1]:8080",
		"[fe80::1%en0]:8080",
		"my-box_2.lan:8080",
	}
	for _, endpoint := range good {
		t.Run(endpoint, func(t *testing.T) {
			asLAN := Bundle{ID: "i", Key: "k", LAN: []string{endpoint}}
			asPublic := Bundle{ID: "i", Key: "k", Public: endpoint}

			for where, b := range map[string]Bundle{"lan": asLAN, "public": asPublic} {
				encoded, err := b.Encode()
				if err != nil {
					t.Errorf("Encode rejected %s endpoint %q: %v", where, endpoint, err)
					continue
				}
				if _, err := Decode(encoded); err != nil {
					t.Errorf("Decode rejected %s endpoint %q: %v", where, endpoint, err)
				}
			}
		})
	}
}
