package self

import (
	"cmp"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/donnyhardyanto/dxlib/configuration"
)

// The endpoint rate limit (MiddlewareRequestRateLimitCheck) keys each request on the client's address. That
// address is the TCP peer, without its port. X-Forwarded-For is read only when the TCP peer is a trusted proxy,
// listed in the setting below; then the key is the right-most address of the header that is not a trusted proxy.
// A client chooses the whole header itself otherwise, and so would get a new bucket on each request (BUG-014).
//
// The setting is the list RateLimitTrustedProxiesSetting in the "system" configuration, for example in JSON:
//
//	"rate_limit": {"trusted_proxies": ["10.0.0.5", "10.1.0.0/16", "fd00::/8"]}
//
// Each entry is an IP address or a CIDR range; a single string of entries split by commas or spaces is accepted
// too. The default is an empty list: the header is never read. A deployment behind a reverse proxy MUST list the
// proxy, or every user shares one bucket, the proxy's address.
const (
	RateLimitConfigurationNameId   = "system"
	RateLimitConfigurationKey      = "rate_limit"
	RateLimitTrustedProxiesKey     = "trusted_proxies"
	RateLimitTrustedProxiesSetting = RateLimitConfigurationNameId + "." + RateLimitConfigurationKey + "." + RateLimitTrustedProxiesKey

	// rateLimitWarningInterval is how often one TCP peer address is warned about, at most.
	rateLimitWarningInterval = time.Hour
	// rateLimitWarningMaxPeers bounds the memory of the warning throttle.
	rateLimitWarningMaxPeers = 10000
	// rateLimitLoggedHeaderMax is how many characters of a header value or entry a warning carries.
	rateLimitLoggedHeaderMax = 200
)

// ParseRateLimitTrustedProxies parses the entries of RateLimitTrustedProxiesSetting: each an IP address or a CIDR
// range. An entry that is neither is an error naming it; nothing is dropped silently, since a dropped proxy would
// put every user behind it in one bucket.
func ParseRateLimitTrustedProxies(entries []string) ([]netip.Prefix, error) {
	var prefixes []netip.Prefix
	for _, entry := range entries {
		e := strings.TrimSpace(entry)
		if e == "" {
			continue
		}
		if strings.Contains(e, "/") {
			p, err := netip.ParsePrefix(e)
			if err != nil {
				return nil, fmt.Errorf("%s: entry %q is not an IP address or CIDR range: %v", RateLimitTrustedProxiesSetting, e, err)
			}
			if p.Addr().Is4In6() {
				if p.Bits() < 96 {
					return nil, fmt.Errorf("%s: entry %q is an IPv4-mapped range shorter than /96; write it as an IPv4 range", RateLimitTrustedProxiesSetting, e)
				}
				p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
			}
			prefixes = append(prefixes, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(e)
		if err != nil {
			return nil, fmt.Errorf("%s: entry %q is not an IP address or CIDR range: %v", RateLimitTrustedProxiesSetting, e, err)
		}
		a = a.Unmap().WithZone("")
		prefixes = append(prefixes, netip.PrefixFrom(a, a.BitLen()))
	}
	return prefixes, nil
}

// rateLimitTrustedProxiesFromConfiguration reads RateLimitTrustedProxiesSetting. A missing "system"
// configuration, "rate_limit" object or list is the empty default.
func rateLimitTrustedProxiesFromConfiguration() ([]netip.Prefix, error) {
	c, ok := configuration.Manager.Configurations[RateLimitConfigurationNameId]
	if !ok || c == nil || c.Data == nil {
		return nil, nil
	}
	rl, ok := (*c.Data)[RateLimitConfigurationKey]
	if !ok || rl == nil {
		return nil, nil
	}
	rlMap, ok := rl.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s.%s is a %T, not an object", RateLimitConfigurationNameId, RateLimitConfigurationKey, rl)
	}
	var entries []string
	switch v := rlMap[RateLimitTrustedProxiesKey].(type) {
	case nil:
		return nil, nil
	case string:
		entries = strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' })
	case []string:
		entries = v
	case []any:
		for i, e := range v {
			s, ok := e.(string)
			if !ok {
				return nil, fmt.Errorf("%s: entry %d is a %T, not a string", RateLimitTrustedProxiesSetting, i, e)
			}
			entries = append(entries, s)
		}
	default:
		return nil, fmt.Errorf("%s is a %T, not a list of strings", RateLimitTrustedProxiesSetting, v)
	}
	return ParseRateLimitTrustedProxies(entries)
}

// rateLimitKey is what rateLimitClientKey decides for one request.
type rateLimitKey struct {
	// Key is the rate-limit identifier: a client address without a port.
	Key string
	// Peer is the TCP peer's address without its port (the whole RemoteAddr when it does not parse); the warning
	// throttle counts per Peer.
	Peer string
	// Warning, when not empty, says why the request's X-Forwarded-For was not used; the middleware logs it at
	// most once per Peer and rateLimitWarningInterval.
	Warning string
}

// rateLimitClientKey picks the rate-limit key of a request from its TCP peer (remoteAddr, as in
// http.Request.RemoteAddr) and the X-Forwarded-For lines of its transport header. It is the one place this
// decision is made (BUG-014).
func rateLimitClientKey(remoteAddr string, forwardedFor []string, trusted []netip.Prefix) rateLimitKey {
	peer, peerOK := parseRateLimitAddress(remoteAddr)
	r := rateLimitKey{Key: remoteAddr, Peer: remoteAddr}
	if peerOK {
		r.Key = peer.String()
		r.Peer = r.Key
	}

	header := strings.Join(forwardedFor, ",")
	if strings.TrimSpace(strings.ReplaceAll(header, ",", "")) == "" {
		return r
	}
	quoted := quoteForLog(header)

	if len(trusted) == 0 {
		r.Warning = fmt.Sprintf("RATE_LIMIT_FORWARDED_FOR_IGNORED: the request from %s carries X-Forwarded-For %s, but %s is empty, "+
			"so the header is not read and the rate limit keys on the TCP peer %s. If a proxy sits in front: set %s to its address. "+
			"If not, the client sent the header itself.", r.Peer, quoted, RateLimitTrustedProxiesSetting, r.Key, RateLimitTrustedProxiesSetting)
		return r
	}
	if !peerOK || !rateLimitAddressTrusted(peer, trusted) {
		r.Warning = fmt.Sprintf("RATE_LIMIT_FORWARDED_FOR_FROM_UNTRUSTED_PEER: the request from %s carries X-Forwarded-For %s, but %s "+
			"is not in %s, so the header is ignored and the rate limit keys on the TCP peer. If %s is a proxy: add it to %s. "+
			"If not, the client sent the header itself.", r.Peer, quoted, r.Peer, RateLimitTrustedProxiesSetting, r.Peer, RateLimitTrustedProxiesSetting)
		return r
	}

	entries := strings.Split(header, ",")
	for i := len(entries) - 1; i >= 0; i-- {
		entry := strings.TrimSpace(entries[i])
		a, ok := parseRateLimitAddress(entry)
		if !ok {
			r.Warning = fmt.Sprintf("RATE_LIMIT_FORWARDED_FOR_UNPARSABLE: entry %s of X-Forwarded-For %s from the trusted proxy %s "+
				"is not an IP address, so the rate limit keys on the proxy %s and every client behind it shares one bucket. "+
				"Check what the proxy writes into X-Forwarded-For, and that %s lists only proxies.",
				quoteForLog(entry), quoted, r.Peer, r.Key, RateLimitTrustedProxiesSetting)
			return r
		}
		if rateLimitAddressTrusted(a, trusted) {
			continue
		}
		r.Key = a.String()
		return r
	}
	r.Warning = fmt.Sprintf("RATE_LIMIT_FORWARDED_FOR_ALL_TRUSTED: every address of X-Forwarded-For %s from the trusted proxy %s "+
		"is in %s, so the rate limit keys on the proxy %s and every client behind it shares one bucket. "+
		"Check that the proxy appends the client's address and that %s lists only proxies.",
		quoted, r.Peer, RateLimitTrustedProxiesSetting, r.Key, RateLimitTrustedProxiesSetting)
	return r
}

// parseRateLimitAddress parses "ip", "ip:port", "[ipv6]" or "[ipv6]:port" into an address without a port or a
// zone, IPv4-mapped IPv6 turned into IPv4, so one client has one form.
func parseRateLimitAddress(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return netip.Addr{}, false
	}
	var a netip.Addr
	if ap, err := netip.ParseAddrPort(s); err == nil {
		a = ap.Addr()
	} else if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		a, err = netip.ParseAddr(s[1 : len(s)-1])
		if err != nil {
			return netip.Addr{}, false
		}
	} else {
		a, err = netip.ParseAddr(s)
		if err != nil {
			return netip.Addr{}, false
		}
	}
	return a.Unmap().WithZone(""), true
}

func rateLimitAddressTrusted(a netip.Addr, trusted []netip.Prefix) bool {
	for _, p := range trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// quoteForLog cuts a client-sent value to rateLimitLoggedHeaderMax characters on a character boundary and quotes
// it, so a CR, LF or other control character cannot start a forged log line.
func quoteForLog(s string) string {
	if utf8.RuneCountInString(s) > rateLimitLoggedHeaderMax {
		n := 0
		for i := range s {
			if n == rateLimitLoggedHeaderMax {
				return fmt.Sprintf("%q (cut at %d characters)", s[:i], rateLimitLoggedHeaderMax)
			}
			n++
		}
	}
	return fmt.Sprintf("%q", s)
}

// rateLimitWarningThrottle lets one warning per peer address through each rateLimitWarningInterval, so a client
// that sends the header on every request gives one log line per hour, not one per request.
type rateLimitWarningThrottle struct {
	// interval is rateLimitWarningInterval when it is 0.
	interval time.Duration
	mu       sync.Mutex
	last     map[string]time.Time
	now      func() time.Time
}

func (t *rateLimitWarningThrottle) allow(peer string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	if t.now != nil {
		now = t.now()
	}
	if t.last == nil {
		t.last = map[string]time.Time{}
	}
	interval := cmp.Or(t.interval, rateLimitWarningInterval)
	if last, ok := t.last[peer]; ok && now.Sub(last) < interval {
		return false
	}
	if len(t.last) >= rateLimitWarningMaxPeers {
		for p, at := range t.last {
			if now.Sub(at) >= interval {
				delete(t.last, p)
			}
		}
		if len(t.last) >= rateLimitWarningMaxPeers {
			// More peers than the bound warned within one interval: start afresh rather than grow without end.
			clear(t.last)
		}
	}
	t.last[peer] = now
	return true
}

var rateLimitWarnings = &rateLimitWarningThrottle{}
