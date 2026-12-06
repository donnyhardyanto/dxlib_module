package self

import (
	"fmt"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/donnyhardyanto/dxlib/utils"
)

func mustTrustedProxies(t *testing.T, entries ...string) []netip.Prefix {
	t.Helper()
	p, err := ParseRateLimitTrustedProxies(entries)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// BUG-014: the one function that picks the rate-limit key.
func TestRateLimitClientKey(t *testing.T) {
	proxies := mustTrustedProxies(t, "10.0.0.0/8", "fd00::/8")
	const (
		noWarning    = ""
		emptyList    = "RATE_LIMIT_FORWARDED_FOR_IGNORED"
		untrusted    = "RATE_LIMIT_FORWARDED_FOR_FROM_UNTRUSTED_PEER"
		allTrusted   = "RATE_LIMIT_FORWARDED_FOR_ALL_TRUSTED"
		unparsable   = "RATE_LIMIT_FORWARDED_FOR_UNPARSABLE"
		untrustedTCP = "198.51.100.7:40001"
		proxyTCP     = "10.0.0.2:40001"
	)
	for _, tc := range []struct {
		name         string
		remoteAddr   string
		forwardedFor []string
		trusted      []netip.Prefix
		wantKey      string
		wantWarning  string
	}{
		{"no header, port dropped", untrustedTCP, nil, nil, "198.51.100.7", noWarning},
		{"no header, other port same key", "198.51.100.7:52000", nil, proxies, "198.51.100.7", noWarning},
		{"no header, IPv6 with port", "[2001:db8::7]:443", nil, nil, "2001:db8::7", noWarning},
		{"no header, IPv6 with zone", "[fe80::1%eth0]:443", nil, nil, "fe80::1", noWarning},
		{"no header, IPv4-mapped IPv6", "[::ffff:198.51.100.7]:443", nil, nil, "198.51.100.7", noWarning},
		{"no header, address without port", "198.51.100.7", nil, nil, "198.51.100.7", noWarning},
		{"no header, address that does not parse", "@", nil, nil, "@", noWarning},
		{"empty header line", untrustedTCP, []string{" "}, proxies, "198.51.100.7", noWarning},

		{"header, empty list", untrustedTCP, []string{"203.0.113.5"}, nil, "198.51.100.7", emptyList},
		{"header, empty list, from a proxy address", proxyTCP, []string{"203.0.113.5"}, nil, "10.0.0.2", emptyList},
		{"header, untrusted peer", untrustedTCP, []string{"203.0.113.5"}, proxies, "198.51.100.7", untrusted},
		{"header, untrusted IPv6 peer", "[2001:db8::7]:443", []string{"203.0.113.5"}, proxies, "2001:db8::7", untrusted},
		{"header, peer that does not parse", "@", []string{"203.0.113.5"}, proxies, "@", untrusted},

		{"trusted proxy, 1 entry", proxyTCP, []string{"203.0.113.5"}, proxies, "203.0.113.5", noWarning},
		{"trusted proxy, 2 entries, inner proxy trusted", proxyTCP, []string{"203.0.113.5, 10.0.0.3"}, proxies, "203.0.113.5", noWarning},
		{"trusted proxy, 3 entries", proxyTCP, []string{"198.51.100.1, 203.0.113.5, 10.0.0.3"}, proxies, "203.0.113.5", noWarning},
		{"trusted proxy, forged first entry", proxyTCP, []string{"192.0.2.99, 203.0.113.5"}, proxies, "203.0.113.5", noWarning},
		{"trusted proxy, forged trusted-looking first entry", proxyTCP, []string{"10.9.9.9, 203.0.113.5"}, proxies, "203.0.113.5", noWarning},
		{"trusted proxy, two header lines", proxyTCP, []string{"192.0.2.99", "203.0.113.5"}, proxies, "203.0.113.5", noWarning},
		{"trusted proxy, garbage left of the client", proxyTCP, []string{"garbage, 203.0.113.5"}, proxies, "203.0.113.5", noWarning},
		{"trusted proxy, entry with port", proxyTCP, []string{"203.0.113.5:4711"}, proxies, "203.0.113.5", noWarning},
		{"trusted proxy, IPv6 entry", proxyTCP, []string{"2001:db8::1"}, proxies, "2001:db8::1", noWarning},
		{"trusted proxy, bracketed IPv6 entry with port", proxyTCP, []string{"[2001:db8::1]:80"}, proxies, "2001:db8::1", noWarning},
		{"trusted IPv6 proxy", "[fd00::2]:443", []string{"2001:db8::1, fd00::3"}, proxies, "2001:db8::1", noWarning},
		{"trusted proxy written IPv4-mapped", "[::ffff:10.0.0.2]:443", []string{"203.0.113.5"}, proxies, "203.0.113.5", noWarning},

		{"trusted proxy, all entries trusted", proxyTCP, []string{"10.0.0.3, 10.0.0.4"}, proxies, "10.0.0.2", allTrusted},
		{"trusted proxy, garbage value", proxyTCP, []string{"not-an-ip"}, proxies, "10.0.0.2", unparsable},
		{"trusted proxy, empty entry", proxyTCP, []string{"203.0.113.5,,"}, proxies, "10.0.0.2", unparsable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := rateLimitClientKey(tc.remoteAddr, tc.forwardedFor, tc.trusted)
			if got.Key != tc.wantKey {
				t.Errorf("key %q, want %q", got.Key, tc.wantKey)
			}
			if tc.wantWarning == noWarning {
				if got.Warning != "" {
					t.Errorf("unexpected warning: %s", got.Warning)
				}
				return
			}
			if !strings.HasPrefix(got.Warning, tc.wantWarning+":") {
				t.Errorf("warning %q, want one starting with %s", got.Warning, tc.wantWarning)
			}
			if !strings.Contains(got.Warning, RateLimitTrustedProxiesSetting) {
				t.Errorf("warning does not name %s: %s", RateLimitTrustedProxiesSetting, got.Warning)
			}
		})
	}
}

// With an empty list the warning names the setting and says what to do.
func TestRateLimitWarningSaysWhatToDo(t *testing.T) {
	got := rateLimitClientKey("198.51.100.7:1", []string{"203.0.113.5"}, nil)
	want := "If a proxy sits in front: set " + RateLimitTrustedProxiesSetting + " to its address."
	if !strings.Contains(got.Warning, want) {
		t.Fatalf("warning %q does not say %q", got.Warning, want)
	}
}

// A warning carries at most 200 characters of the header, quoted, so it cannot hold a whole header nor forge a log
// line.
func TestRateLimitWarningCutsAndQuotesTheHeader(t *testing.T) {
	long := strings.Repeat("é", 150) + strings.Repeat("x", 150) + "TAIL"
	got := rateLimitClientKey("198.51.100.7:1", []string{long}, nil)
	if strings.Contains(got.Warning, "TAIL") || strings.Contains(got.Warning, strings.Repeat("x", 51)) {
		t.Fatalf("the warning holds more than 200 characters of the header: %s", got.Warning)
	}
	if !strings.Contains(got.Warning, strings.Repeat("é", 150)+strings.Repeat("x", 50)+`" (cut at 200 characters)`) {
		t.Fatalf("the warning does not carry the first 200 characters: %s", got.Warning)
	}

	forged := rateLimitClientKey("198.51.100.7:1", []string{"1.2.3.4\r\nFAKE LOG LINE"}, nil)
	if strings.ContainsAny(forged.Warning, "\r\n") {
		t.Fatalf("the warning holds a raw line break: %q", forged.Warning)
	}
}

func TestParseRateLimitTrustedProxies(t *testing.T) {
	got, err := ParseRateLimitTrustedProxies([]string{" 10.0.0.5 ", "10.1.2.3/16", "fd00::/8", "::ffff:192.0.2.0/120", "", "fe80::1%eth0"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"10.0.0.5/32", "10.1.0.0/16", "fd00::/8", "192.0.2.0/24", "fe80::1/128"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i].String() != want[i] {
			t.Errorf("entry %d: %s, want %s", i, got[i], want[i])
		}
	}

	for _, bad := range []string{"proxy.example", "10.0.0.0/33", "10.0.0.256", "::ffff:0.0.0.0/64"} {
		if _, err := ParseRateLimitTrustedProxies([]string{"10.0.0.5", bad}); err == nil || !strings.Contains(err.Error(), bad) {
			t.Errorf("entry %q: error %v, want one naming the entry", bad, err)
		}
	}
}

func TestRateLimitTrustedProxiesFromConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name    string
		data    utils.JSON
		want    string
		wantErr string
	}{
		{"no rate_limit", utils.JSON{}, "[]", ""},
		{"no trusted_proxies", utils.JSON{"rate_limit": utils.JSON{}}, "[]", ""},
		{"list", utils.JSON{"rate_limit": utils.JSON{"trusted_proxies": []any{"10.0.0.5", "fd00::/8"}}}, "[10.0.0.5/32 fd00::/8]", ""},
		{"string list", utils.JSON{"rate_limit": utils.JSON{"trusted_proxies": []string{"10.0.0.5"}}}, "[10.0.0.5/32]", ""},
		{"one string", utils.JSON{"rate_limit": utils.JSON{"trusted_proxies": "10.0.0.5, 10.1.0.0/16"}}, "[10.0.0.5/32 10.1.0.0/16]", ""},
		{"bad entry", utils.JSON{"rate_limit": utils.JSON{"trusted_proxies": []any{"10.0.0.5", "proxy"}}}, "", `entry "proxy"`},
		{"entry not a string", utils.JSON{"rate_limit": utils.JSON{"trusted_proxies": []any{10}}}, "", "entry 0 is a int"},
		{"not a list", utils.JSON{"rate_limit": utils.JSON{"trusted_proxies": 10}}, "", "not a list of strings"},
		{"rate_limit not an object", utils.JSON{"rate_limit": "10.0.0.5"}, "", "not an object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setSystemConfiguration(t, tc.data)
			got, err := rateLimitTrustedProxiesFromConfiguration()
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error %v, want one holding %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if s := fmt.Sprint(got); s != tc.want {
				t.Fatalf("got %s, want %s", s, tc.want)
			}
		})
	}
}

// An invalid setting refuses the request with an error naming the entry, before the limiter is reached, rather than
// dropping the entry and putting every user behind that proxy in one bucket.
func TestRateLimitInvalidTrustedProxiesRefusesTheRequest(t *testing.T) {
	setSystemConfiguration(t, utils.JSON{"rate_limit": utils.JSON{"trusted_proxies": []any{"proxy.example"}}})
	aepr, rec := rateLimitedRequest("login", "198.51.100.7:1", "203.0.113.5")
	err := (&DxmSelf{}).MiddlewareRequestRateLimitCheck(aepr)
	if err == nil || !strings.Contains(err.Error(), "proxy.example") || rec.Code != http.StatusInternalServerError {
		t.Fatalf("error %v, status %d; want 500 naming the entry", err, rec.Code)
	}
}

// One warning per peer address and hour, not one per request.
func TestRateLimitWarningThrottle(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	th := &rateLimitWarningThrottle{now: func() time.Time { return now }}
	if !th.allow("198.51.100.7") {
		t.Fatal("first warning held back")
	}
	if th.allow("198.51.100.7") {
		t.Fatal("second warning within the hour let through")
	}
	if !th.allow("198.51.100.8") {
		t.Fatal("another address held back")
	}
	now = now.Add(59 * time.Minute)
	if th.allow("198.51.100.7") {
		t.Fatal("warning after 59 minutes let through")
	}
	now = now.Add(time.Minute)
	if !th.allow("198.51.100.7") {
		t.Fatal("warning after an hour held back")
	}

	// The memory stays bounded.
	for i := 0; i < rateLimitWarningMaxPeers+10; i++ {
		th.allow(fmt.Sprintf("peer-%d", i))
	}
	if n := len(th.last); n > rateLimitWarningMaxPeers {
		t.Fatalf("the throttle holds %d peers, more than %d", n, rateLimitWarningMaxPeers)
	}
}
