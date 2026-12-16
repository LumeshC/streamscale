package netguard

import (
	"net/netip"
	"strings"
	"testing"
)

func TestIsBlockedAddr(t *testing.T) {
	blocked := []string{
		"0.0.0.0", "10.0.0.1", "10.255.255.255", "100.64.0.1", "127.0.0.1", "127.255.255.254",
		"169.254.169.254", "172.16.0.1", "172.31.255.255", "192.0.0.8", "192.0.2.1",
		"192.88.99.1", "192.168.1.1", "198.18.0.1", "198.19.255.255", "198.51.100.7",
		"203.0.113.9", "224.0.0.1", "239.255.255.250", "240.0.0.1", "255.255.255.255",
		"::", "::1", "::ffff:127.0.0.1", "::ffff:10.1.2.3", "::ffff:169.254.169.254",
		"64:ff9b::7f00:1", "64:ff9b::a9fe:a9fe", "64:ff9b:1::1", "100::1", "2001::1",
		"2001:db8::1", "2002:7f00:1::1", "2002:0808:0808::1", "fc00::1", "fd00:ec2::254",
		"fe80::1", "fec0::1", "ff02::1", "::7f00:1", "::a9fe:a9fe",
	}
	for _, s := range blocked {
		if !IsBlockedAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s should be blocked", s)
		}
	}
	allowed := []string{
		"8.8.8.8", "1.1.1.1", "172.15.255.255", "172.32.0.1", "100.63.255.255", "100.128.0.1",
		"192.167.255.255", "198.17.255.255", "198.20.0.1", "223.255.255.255",
		"2606:4700:4700::1111", "2a00:1450:4001::200e", "64:ff9b::808:808", "::ffff:8.8.8.8",
	}
	for _, s := range allowed {
		if IsBlockedAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s should be allowed", s)
		}
	}
	if !IsBlockedAddr(netip.Addr{}) {
		t.Error("invalid addr must be blocked")
	}
}

func TestAllowPrefixesIsExact(t *testing.T) {
	pfx, err := ParsePrefixes([]string{"172.20.0.5"})
	if err != nil {
		t.Fatal(err)
	}
	p := Policy{AllowPrefixes: pfx}
	if !p.AddrAllowed(netip.MustParseAddr("172.20.0.5")) {
		t.Fatal("allowlisted address rejected")
	}
	if p.AddrAllowed(netip.MustParseAddr("172.20.0.6")) {
		t.Fatal("neighbour of allowlisted address must stay blocked")
	}
	if _, err := ParsePrefixes([]string{"nope"}); err == nil {
		t.Fatal("expected parse error")
	}
}

func TestNormalizeURL(t *testing.T) {
	p := DefaultPolicy()
	ok := map[string]string{
		"https://Example.COM/a/./b/../c?q=1#frag": "https://example.com/a/c?q=1",
		"HTTP://example.com:80":                   "http://example.com/",
		"https://example.com:443/x":               "https://example.com/x",
		"https://bücher.example/":                 "https://xn--bcher-kva.example/",
		"https://example.com/p?b=2&a=1":           "https://example.com/p?b=2&a=1",
		"https://example.com./":                   "https://example.com/",
		"  https://example.com/space  ":           "https://example.com/space",
		"https://8.8.8.8/dns":                     "https://8.8.8.8/dns",
		"https://[2606:4700:4700::1111]/":         "https://[2606:4700:4700::1111]/",
		"https://example.com/%7Euser/a%2Fb":       "https://example.com/%7Euser/a%2Fb",
	}
	for in, want := range ok {
		got, err := p.NormalizeURL(in)
		if err != nil {
			t.Errorf("%q: unexpected error %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}

	bad := map[string]string{
		"ftp://example.com/":                             ReasonScheme,
		"file:///etc/passwd":                             ReasonScheme,
		"javascript:alert(1)":                            ReasonScheme,
		"gopher://example.com:70/":                       ReasonScheme,
		"https://user:pw@example.com/":                   ReasonUserinfo,
		"https://user@example.com/":                      ReasonUserinfo,
		"https://example.com:22/":                        ReasonPort,
		"https://example.com:8080/":                      ReasonPort,
		"http://127.0.0.1/":                              ReasonBlockedIP,
		"http://169.254.169.254/latest/meta-data":        ReasonBlockedIP,
		"http://[::1]/":                                  ReasonBlockedIP,
		"http://[::ffff:127.0.0.1]/":                     ReasonBlockedIP,
		"http://10.0.0.5/":                               ReasonBlockedIP,
		"http://0x7f000001/":                             ReasonNumericHost,
		"http://0x7f.1/":                                 ReasonNumericHost,
		"http://2130706433/":                             ReasonNumericHost,
		"http://017700000001/":                           ReasonNumericHost,
		"http://127.1/":                                  ReasonNumericHost,
		"http://localhost/":                              ReasonInternalHost,
		"http://api.localhost/":                          ReasonInternalHost,
		"http://postgres/":                               ReasonInternalHost,
		"http://kafka:9092/":                             ReasonInternalHost,
		"http://printer.local/":                          ReasonInternalHost,
		"http://metadata.google.internal/":               ReasonInternalHost,
		"https:///nohost":                                ReasonNoHost,
		"https://exa mple.com/":                          ReasonUnparseable,
		"https://" + strings.Repeat("a", 2100) + ".com/": ReasonTooLong,
	}
	for in, want := range bad {
		_, err := p.NormalizeURL(in)
		if got := ReasonOf(err); got != want {
			t.Errorf("%q: reason %q want %q (err %v)", in, got, want, err)
		}
		if err != nil && strings.Contains(err.Error(), "pw") {
			t.Errorf("error message leaks URL contents: %v", err)
		}
	}
}

func TestPortsAndRedact(t *testing.T) {
	ports, err := ParsePorts([]string{"80", " 443", "8443"})
	if err != nil || !ports[8443] {
		t.Fatalf("ports %v err %v", ports, err)
	}
	if _, err := ParsePorts([]string{"0"}); err == nil {
		t.Fatal("port 0 accepted")
	}
	p := Policy{AllowedPorts: ports}
	if _, err := p.NormalizeURL("https://example.com:8443/"); err != nil {
		t.Fatal(err)
	}

	cases := map[string]string{
		"https://user:secret@example.com/a?token=abc#x": "https://example.com/a?<redacted>",
		"https://example.com/a":                         "https://example.com/a",
		"::::":                                          "<unparseable-url>",
	}
	for in, want := range cases {
		if got := RedactURL(in); got != want {
			t.Errorf("RedactURL(%q)=%q want %q", in, got, want)
		}
	}
}

// Benchmarks: per-URL validation cost at submission and per-dial IP check in the proxy.
func BenchmarkNormalizeURL(b *testing.B) {
	p := DefaultPolicy()
	urls := []string{
		"https://Example.COM/a/./b/../c?q=1#frag",
		"https://bücher.example/path?x=1",
		"http://8.8.8.8/dns",
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := p.NormalizeURL(urls[i%len(urls)]); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkAddrAllowed(b *testing.B) {
	p := DefaultPolicy()
	addrs := []netip.Addr{
		netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("10.0.0.1"),
		netip.MustParseAddr("2606:4700:4700::1111"), netip.MustParseAddr("::ffff:127.0.0.1"),
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = p.AddrAllowed(addrs[i%len(addrs)])
	}
}
