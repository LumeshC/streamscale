// Package netguard is StreamScale's outbound-destination policy for URL
// extraction (Phase 7). It is shared by analytics-api (syntax and IP-literal
// checks at submission) and egress-proxy (authoritative check on every dialed
// IP). The Python worker mirrors the URL rules for redirect hops.
package netguard

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

// DefaultMaxURLLength bounds submitted and redirected URLs.
const DefaultMaxURLLength = 2048

// blockedV4 and blockedV6 list destinations extraction must never reach:
// loopback, private, link-local (incl. cloud metadata 169.254.169.254),
// CGNAT, multicast, reserved, documentation and benchmarking ranges. ::/96 holds ::, ::1 and
// the deprecated IPv4-compatible addresses (::7f00:1 is 127.0.0.1).
var blockedV4 = mustPrefixes(
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
	"172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16",
	"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
	"255.255.255.255/32",
)

var blockedV6 = mustPrefixes(
	"::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32",
	"2002::/16", "fc00::/7", "fe80::/10", "fec0::/10", "ff00::/8",
)

// nat64 is the well-known NAT64 prefix; the embedded IPv4 decides.
var nat64 = netip.MustParsePrefix("64:ff9b::/96")

func mustPrefixes(ss ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(ss))
	for i, s := range ss {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

// Policy decides which destinations are allowed.
type Policy struct {
	// AllowedPorts; empty means {80, 443}.
	AllowedPorts map[int]bool
	// AllowPrefixes is a TEST-ONLY exception list (exact fixture addresses).
	AllowPrefixes []netip.Prefix
	// MaxURLLength; 0 means DefaultMaxURLLength.
	MaxURLLength int
}

// DefaultPolicy allows ports 80 and 443 and has no exceptions.
func DefaultPolicy() Policy {
	return Policy{AllowedPorts: map[int]bool{80: true, 443: true}}
}

// ParsePorts parses "80,443".
func ParsePorts(ss []string) (map[int]bool, error) {
	out := map[int]bool{}
	for _, s := range ss {
		p, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil || p < 1 || p > 65535 {
			return nil, fmt.Errorf("invalid port %q", s)
		}
		out[p] = true
	}
	return out, nil
}

// ParsePrefixes parses CIDRs or bare addresses (treated as /32 or /128).
func ParsePrefixes(ss []string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, s := range ss {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if !strings.Contains(s, "/") {
			a, err := netip.ParseAddr(s)
			if err != nil {
				return nil, fmt.Errorf("invalid address %q", s)
			}
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
			continue
		}
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, fmt.Errorf("invalid prefix %q", s)
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

func (p Policy) ports() map[int]bool {
	if len(p.AllowedPorts) == 0 {
		return map[int]bool{80: true, 443: true}
	}
	return p.AllowedPorts
}

func (p Policy) maxLen() int {
	if p.MaxURLLength <= 0 {
		return DefaultMaxURLLength
	}
	return p.MaxURLLength
}

// PortAllowed reports whether port is allowed.
func (p Policy) PortAllowed(port int) bool { return p.ports()[port] }

// AddrAllowed is the authoritative IP check (used on every dial).
func (p Policy) AddrAllowed(a netip.Addr) bool {
	a = a.Unmap()
	for _, pr := range p.AllowPrefixes {
		if pr.Contains(a) {
			return true
		}
	}
	return !IsBlockedAddr(a)
}

// IsBlockedAddr reports whether a is in a blocked range. IPv4-mapped IPv6 is
// unmapped first; NAT64 addresses are judged by their embedded IPv4.
func IsBlockedAddr(a netip.Addr) bool {
	if !a.IsValid() {
		return true
	}
	a = a.Unmap()
	if a.Is4() {
		for _, p := range blockedV4 {
			if p.Contains(a) {
				return true
			}
		}
		return false
	}
	if a.Zone() != "" {
		return true
	}
	if nat64.Contains(a) {
		b := a.As16()
		return IsBlockedAddr(netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}))
	}
	for _, p := range blockedV6 {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// Reason codes returned in *Error.
const (
	ReasonTooLong         = "too_long"
	ReasonUnparseable     = "unparseable"
	ReasonScheme          = "scheme_not_allowed"
	ReasonNoHost          = "missing_host"
	ReasonUserinfo        = "credentials_in_url"
	ReasonPort            = "port_not_allowed"
	ReasonBlockedIP       = "blocked_destination"
	ReasonNumericHost     = "non_canonical_numeric_host"
	ReasonInternalHost    = "internal_hostname"
	ReasonInvalidHostname = "invalid_hostname"
)

// Error is a URL policy violation. Message never includes the URL itself
// (it may contain credentials).
type Error struct{ Reason string }

func (e *Error) Error() string { return "url rejected: " + e.Reason }

func reject(reason string) error { return &Error{Reason: reason} }

// ReasonOf returns the policy reason, or "" if err is not a policy error.
func ReasonOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Reason
	}
	return ""
}

var internalSuffixes = []string{".localhost", ".local", ".internal", ".home.arpa", ".localdomain"}

// CheckHost validates a hostname or IP literal (no port, no brackets) and
// returns its normalized ASCII form.
func (p Policy) CheckHost(host string) (string, error) {
	if host == "" {
		return "", reject(ReasonNoHost)
	}
	if a, err := netip.ParseAddr(host); err == nil {
		if !p.AddrAllowed(a) {
			return "", reject(ReasonBlockedIP)
		}
		return a.Unmap().String(), nil
	}
	ascii, err := idna.Lookup.ToASCII(strings.TrimSuffix(host, "."))
	if err != nil || ascii == "" {
		return "", reject(ReasonInvalidHostname)
	}
	ascii = strings.ToLower(ascii)
	labels := strings.Split(ascii, ".")
	last := labels[len(labels)-1]
	// No real TLD is numeric; "0x7f.1", "2130706433", "017700000001" and
	// "127.1" are alternate IP spellings some resolvers accept.
	if isNumericLabel(last) {
		return "", reject(ReasonNumericHost)
	}
	if ascii == "localhost" || len(labels) < 2 {
		return "", reject(ReasonInternalHost)
	}
	for _, s := range internalSuffixes {
		if strings.HasSuffix(ascii, s) {
			return "", reject(ReasonInternalHost)
		}
	}
	return ascii, nil
}

func isNumericLabel(s string) bool {
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "0x") {
		return true
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// NormalizeURL validates raw against the policy and returns the normalized
// URL: lowercase scheme/host, IDNA ASCII host, default port removed, fragment
// removed, dot-segments resolved; path and query otherwise preserved.
func (p Policy) NormalizeURL(raw string) (string, error) {
	if len(raw) > p.maxLen() {
		return "", reject(ReasonTooLong)
	}
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil {
		return "", reject(ReasonUnparseable)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", reject(ReasonScheme)
	}
	if u.Opaque != "" {
		return "", reject(ReasonUnparseable)
	}
	if u.User != nil {
		return "", reject(ReasonUserinfo)
	}
	host, err := p.CheckHost(u.Hostname())
	if err != nil {
		return "", err
	}
	port := 80
	if scheme == "https" {
		port = 443
	}
	if ps := u.Port(); ps != "" {
		n, err := strconv.Atoi(ps)
		if err != nil || n < 1 || n > 65535 {
			return "", reject(ReasonUnparseable)
		}
		port = n
	}
	if !p.PortAllowed(port) {
		return "", reject(ReasonPort)
	}
	hostport := host
	if strings.Contains(host, ":") {
		hostport = "[" + host + "]"
	}
	if (scheme == "http" && port != 80) || (scheme == "https" && port != 443) {
		hostport += ":" + strconv.Itoa(port)
	}
	out := &url.URL{Scheme: scheme, Host: hostport, RawQuery: u.RawQuery, ForceQuery: u.ForceQuery}
	// ResolveReference with an absolute ref removes dot-segments (RFC 3986 5.2.4).
	ref := &url.URL{Scheme: scheme, Host: hostport, Path: u.Path, RawPath: u.RawPath, RawQuery: u.RawQuery}
	resolved := out.ResolveReference(ref)
	if resolved.Path == "" {
		resolved.Path = "/"
		resolved.RawPath = ""
	}
	resolved.Fragment, resolved.RawFragment = "", ""
	s := resolved.String()
	if len(s) > p.maxLen() {
		return "", reject(ReasonTooLong)
	}
	return s, nil
}

// RedactURL returns scheme://host/path with any query replaced by
// "?<redacted>" and userinfo/fragment dropped. Safe for logs.
func RedactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "<unparseable-url>"
	}
	s := u.Scheme + "://" + u.Host + u.EscapedPath()
	if u.RawQuery != "" || u.ForceQuery {
		s += "?<redacted>"
	}
	return s
}
