package sites

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/pkg/netguard"
)

// fakeProxy behaves like the egress proxy: hosts that start with an error code are refused with it, all others are the
// given websites.
func fakeProxy(t *testing.T, plain, secure *httptest.Server) *httptest.Server {
	refuse := func(host string) string {
		for _, code := range []string{"dns_not_found", "egress_rate_limited", "blocked_destination", "upstream_timeout", "upstream_connect_failed"} {
			if strings.HasPrefix(host, strings.ReplaceAll(code, "_", "-")) {
				return code
			}
		}
		return ""
	}
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if code := refuse(r.URL.Hostname() + r.Host); code != "" {
			w.Header().Set(egressHeader, code)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if r.Method != http.MethodConnect {
			r.RequestURI, r.URL.Host = "", plain.Listener.Addr().String()
			res, err := http.DefaultTransport.RoundTrip(r)
			if err != nil {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			defer res.Body.Close()
			for k, v := range res.Header {
				w.Header()[k] = v
			}
			w.WriteHeader(res.StatusCode)
			_, _ = io.Copy(w, res.Body)
			return
		}
		up, err := net.Dial("tcp", secure.Listener.Addr().String())
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		c, _, _ := w.(http.Hijacker).Hijack()
		_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n")
		go func() { _, _ = io.Copy(up, c); _ = up.Close() }()
		go func() { _, _ = io.Copy(c, up); _ = c.Close() }()
	}))
	t.Cleanup(p.Close)
	return p
}

func selfSigned(t *testing.T, until time.Time, hosts ...string) tls.Certificate {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"}, NotBefore: until.Add(-48 * time.Hour),
		NotAfter: until, DNSNames: hosts, IsCA: true, BasicConstraintsValid: true}
	raw, err := x509.CreateCertificate(rand.Reader, c, c, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{raw}, PrivateKey: key}
}

func TestProbe(t *testing.T) {
	var once, agents atomic.Int32
	site := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.UserAgent(), "StreamScaleBot") {
			agents.Add(1)
		}
		switch r.URL.Path {
		case "/once":
			if once.Add(1) == 1 {
				w.WriteHeader(503)
			}
		case "/cookie":
			if _, err := r.Cookie("a"); err != nil {
				http.SetCookie(w, &http.Cookie{Name: "a", Value: "1"})
				http.Redirect(w, r, "/cookie", http.StatusFound)
			}
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		case "/private":
			http.Redirect(w, r, "http://169.254.169.254/", http.StatusFound)
		case "/hang":
			time.Sleep(2 * time.Second)
		case "/cut":
			c, _, _ := w.(http.Hijacker).Hijack()
			_ = c.Close()
		default:
			var code int
			if _, err := fmt.Sscanf(r.URL.Path, "/%d", &code); err == nil {
				w.WriteHeader(code)
			}
		}
	})
	plain := httptest.NewServer(site)
	defer plain.Close()
	until := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
	good, old := selfSigned(t, until, "good.test"), selfSigned(t, time.Now().Add(-time.Hour), "old.test")
	secure := httptest.NewUnstartedServer(site)
	secure.TLS = &tls.Config{GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if h.ServerName == "old.test" {
			return &old, nil
		}
		return &good, nil
	}}
	secure.StartTLS()
	defer secure.Close()
	proxy := fakeProxy(t, plain, secure)
	newProber := func(refs ...string) *Prober {
		p, err := NewProber(proxy.URL, refs, netguard.Policy{})
		if err != nil {
			t.Fatal(err)
		}
		p.Repeat, p.client.Timeout = time.Millisecond, 700*time.Millisecond
		return p
	}
	trust := func(p *Prober) *Prober {
		pool := x509.NewCertPool()
		for _, c := range []tls.Certificate{good, old} {
			leaf, _ := x509.ParseCertificate(c.Certificate[0])
			pool.AddCert(leaf)
		}
		p.client.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: pool}
		return p
	}
	for url, want := range map[string]string{
		"http://a.test/":                        "up ",
		"http://a.test/once":                    "up ", // one failure alone does not count
		"http://a.test/cookie":                  "up ",
		"http://a.test/404":                     "down http_404",
		"http://a.test/503":                     "down http_503",
		"http://a.test/403":                     "unknown http_403",
		"http://a.test/429":                     "unknown http_429",
		"http://a.test/loop":                    "down too_many_redirects",
		"http://a.test/private":                 "unknown blocked_destination",
		"http://a.test/hang":                    "down upstream_timeout",
		"https://good.test/":                    "up ",
		"https://good.test/503":                 "down http_503",
		"https://good.test/cut":                 "down connection_lost",
		"https://old.test/":                     "down certificate_expired",
		"https://other.test/":                   "down certificate_wrong_host",
		"http://dns-not-found.test/":            "down dns_not_found",
		"https://dns-not-found.test/":           "down dns_not_found",
		"https://upstream-connect-failed.test/": "down upstream_connect_failed",
		"https://egress-rate-limited.test/":     "unknown egress_rate_limited",
		"http://blocked-destination.test/":      "unknown blocked_destination",
	} {
		r := trust(newProber()).Check(context.Background(), url, "")
		if got := r.Result + " " + deref(r.ErrorCode, ""); got != want {
			t.Errorf("%s: %q, want %q", url, got, want)
		}
		if (r.Result == checkUp) != (r.ResponseMS != nil) {
			t.Errorf("%s: response time %v", url, r.ResponseMS)
		}
		if url == "https://good.test/" && (r.CertExpires == nil || !r.CertExpires.Equal(until)) {
			t.Errorf("certificate until %v, want %v", r.CertExpires, until)
		}
	}
	if agents.Load() == 0 {
		t.Error("the checks do not say who they are")
	}
	// An issuer that only StreamScale does not know is no outage.
	if r := newProber().Check(context.Background(), "https://good.test/", ""); r.Result != checkUnknown || *r.ErrorCode != "certificate_unknown" {
		t.Errorf("unknown issuer: %+v", r)
	}
	// Nothing answers, the references neither: StreamScale is offline. A website that answers with an error is down all the same.
	offline := newProber("http://dns-not-found.test/", "https://upstream-timeout.test/")
	if r := offline.Check(context.Background(), "http://upstream-connect-failed.test/", ""); r.Result != checkUnknown || *r.ErrorCode != "no_connection" {
		t.Errorf("offline: %+v", r)
	}
	if r := trust(newProber("http://dns-not-found.test/")).Check(context.Background(), "https://other.test/", ""); r.Result != checkUnknown {
		t.Errorf("a Wi-Fi's sign-in page: %+v", r)
	}
	if r := offline.Check(context.Background(), "http://a.test/500", ""); r.Result != checkDown {
		t.Errorf("error page while offline: %+v", r)
	}
	if r := newProber("http://dns-not-found.test/", "http://a.test/503").Check(context.Background(), "http://dns-not-found.test/", ""); r.Result != checkDown {
		t.Errorf("online: %+v", r)
	}
	proxy.Close()
	for _, url := range []string{"http://a.test/", "https://good.test/"} {
		if r := newProber().Check(context.Background(), url, ""); r.Result != checkUnknown || *r.ErrorCode != "checker_unavailable" {
			t.Errorf("without the proxy: %+v %v", r, deref(r.ErrorCode, ""))
		}
	}
	for _, bad := range []string{"", "proxy:3129", "ftp://proxy"} {
		if _, err := NewProber(bad, nil, netguard.Policy{AllowPrefixes: []netip.Prefix{}}); err == nil {
			t.Errorf("proxy address %q accepted", bad)
		}
	}
}

func TestExpectedText(t *testing.T) {
	big := strings.Repeat("<p>filling</p>", maxTextPage/14+1)
	for name, c := range map[string]struct {
		kind, body, text, want string
	}{
		"there":                 {"text/html", "<title>Shop</title><p>Welcome to\n  our <b>shop</b></p>", "welcome to our SHOP", "up "},
		"entities":              {"text/html", "<p>Fish &amp; chips&nbsp;to go</p>", "Fish & chips to go", "up "},
		"other character set":   {"text/html; charset=iso-8859-1", "<p>Caf\xe9 ge\xf6ffnet</p>", "Café geöffnet", "up "},
		"only in a script":      {"text/html", "<script>var a = 'Welcome'</script><p>Out of order</p>", "Welcome", "down text_missing"},
		"error page with 200":   {"text/html", "<h1>Sorry, out of order</h1>", "Welcome", "down text_missing"},
		"empty page":            {"text/html", "", "Welcome", "down text_missing"},
		"too long to be sure":   {"text/html", big + "Welcome", "Welcome", "unknown response_too_large"},
		"long, but found first": {"text/html", "Welcome" + big, "Welcome", "up "},
	} {
		site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", c.kind)
			_, _ = io.WriteString(w, c.body)
		}))
		p, err := NewProber(fakeProxy(t, site, site).URL, nil, netguard.Policy{})
		if err != nil {
			t.Fatal(err)
		}
		p.Repeat = time.Millisecond
		r := p.Check(context.Background(), "http://a.test/", c.text)
		if got := r.Result + " " + deref(r.ErrorCode, ""); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
		site.Close()
	}
}
