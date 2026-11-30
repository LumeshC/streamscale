package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/pkg/netguard"
	"github.com/redis/go-redis/v9"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

type env struct {
	proxyURL *url.URL
	logs     *syncBuf
	srv      *httptest.Server
}

func portOf(t *testing.T, rawURL string) int {
	t.Helper()
	u, _ := url.Parse(rawURL)
	p, _ := strconv.Atoi(u.Port())
	return p
}

// newEnv starts the proxy. allow lists test-only allowlisted addresses;
// ports are added to the allowed set (test servers use random ports).
func newEnv(t *testing.T, allow []string, ports []int, mutate func(*Options)) *env {
	t.Helper()
	pfx, err := netguard.ParsePrefixes(allow)
	if err != nil {
		t.Fatal(err)
	}
	pm := map[int]bool{80: true, 443: true}
	for _, p := range ports {
		pm[p] = true
	}
	pol := netguard.Policy{AllowedPorts: pm, AllowPrefixes: pfx}
	logs := &syncBuf{}
	o := Options{
		Policy:         pol,
		Dialer:         &Dialer{Policy: pol, Timeout: 2 * time.Second},
		Log:            slog.New(slog.NewJSONHandler(logs, nil)),
		RequestTimeout: 2 * time.Second,
		TunnelLifetime: 5 * time.Second,
		TunnelIdle:     time.Second,
		MaxBytes:       1 << 20,
		MaxConns:       64,
	}
	if mutate != nil {
		mutate(&o)
	}
	p := New(o)
	srv := httptest.NewServer(p)
	t.Cleanup(func() { srv.Close(); p.Close() })
	u, _ := url.Parse(srv.URL)
	return &env{proxyURL: u, logs: logs, srv: srv}
}

func (e *env) client(tlsCfg *tls.Config) *http.Client {
	return &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(e.proxyURL), TLSClientConfig: tlsCfg, DisableKeepAlives: true},
		Timeout:   10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func TestBlocksLoopbackByDefault(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("upstream must not be reached")
	}))
	defer up.Close()
	e := newEnv(t, nil, []int{portOf(t, up.URL)}, nil)
	resp, err := e.client(nil).Get(up.URL + "/x")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get(HeaderEgressError) != CodeBlocked {
		t.Fatalf("status %d header %q", resp.StatusCode, resp.Header.Get(HeaderEgressError))
	}
}

func TestForwardAllowedWithTestAllowlist(t *testing.T) {
	var gotHeaders http.Header
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeaders = r.Header.Clone()
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "hello")
	}))
	defer up.Close()
	e := newEnv(t, []string{"127.0.0.1"}, []int{portOf(t, up.URL)}, nil)
	req, _ := http.NewRequest(http.MethodGet, up.URL+"/secret/path?token=abc123", nil)
	req.Header.Set("Proxy-Authorization", "Basic c2VjcmV0")
	resp, err := e.client(nil).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "hello" {
		t.Fatalf("status %d body %q", resp.StatusCode, body)
	}
	for _, h := range []string{"Proxy-Authorization", "X-Forwarded-For", "Via", "Forwarded"} {
		if gotHeaders.Get(h) != "" {
			t.Errorf("header %s leaked upstream", h)
		}
	}
	logs := e.logs.String()
	for _, secret := range []string{"secret/path", "token", "abc123", "c2VjcmV0"} {
		if strings.Contains(logs, secret) {
			t.Errorf("log contains %q: %s", secret, logs)
		}
	}
	if !strings.Contains(logs, `"decision":"allowed"`) {
		t.Errorf("missing allowed log line: %s", logs)
	}
}

func TestAllowlistIsExactAddressOnly(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer up.Close()
	// 127.0.0.2 allowlisted; upstream is 127.0.0.1 → still blocked.
	e := newEnv(t, []string{"127.0.0.2"}, []int{portOf(t, up.URL)}, nil)
	resp, err := e.client(nil).Get(up.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestHostnameResolvingToPrivateIsBlocked(t *testing.T) {
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer up.Close()
	port := portOf(t, up.URL)

	cases := map[string]LookupFunc{
		"private only": func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		},
		"mixed public+private": func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("169.254.169.254")}, nil
		},
		"ipv4-mapped private": func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("::ffff:10.0.0.1")}, nil
		},
	}
	for name, lookup := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil, []int{port}, func(o *Options) { o.Dialer.Lookup = lookup })
			resp, err := e.client(nil).Get(fmt.Sprintf("http://evil.example.com:%d/", port))
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden || resp.Header.Get(HeaderEgressError) != CodeBlocked {
				t.Fatalf("status %d", resp.StatusCode)
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("upstream reached %d times", hits.Load())
	}
}

// DNS rebinding: the first answer is allowed (allowlisted fixture), the next
// answer is a private address. Each dial resolves once and dials only the
// validated literal, so the second request is blocked rather than reaching
// whatever the second answer points at.
func TestDNSRebindingBlocked(t *testing.T) {
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer up.Close()
	port := portOf(t, up.URL)
	var calls atomic.Int32
	lookup := func(context.Context, string) ([]netip.Addr, error) {
		if calls.Add(1) == 1 {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil // allowlisted
		}
		return []netip.Addr{netip.MustParseAddr("10.0.0.1")}, nil
	}
	e := newEnv(t, []string{"127.0.0.1"}, []int{port}, func(o *Options) { o.Dialer.Lookup = lookup })
	c := e.client(nil)
	target := fmt.Sprintf("http://rebind.example.com:%d/", port)
	r1, err := c.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	r1.Body.Close()
	r2, err := c.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	r2.Body.Close()
	if r1.StatusCode != 200 || r2.StatusCode != http.StatusForbidden {
		t.Fatalf("first %d second %d", r1.StatusCode, r2.StatusCode)
	}
	if hits.Load() != 1 {
		t.Fatalf("upstream hits %d, want 1", hits.Load())
	}
}

func TestDialControlRechecksDialedAddress(t *testing.T) {
	d := &Dialer{Policy: netguard.DefaultPolicy()}
	if err := d.control("tcp", "127.0.0.1:80", nil); !errors.Is(err, ErrBlocked) {
		t.Fatalf("loopback dial allowed: %v", err)
	}
	if err := d.control("tcp", "93.184.216.34:22", nil); !errors.Is(err, ErrBlocked) {
		t.Fatalf("port 22 dial allowed: %v", err)
	}
	if err := d.control("tcp", "93.184.216.34:443", nil); err != nil {
		t.Fatalf("public dial blocked: %v", err)
	}
}

func TestConnectTunnel(t *testing.T) {
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "tls-ok")
	}))
	defer up.Close()
	port := portOf(t, up.URL)
	tlsCfg := up.Client().Transport.(*http.Transport).TLSClientConfig

	t.Run("blocked by default", func(t *testing.T) {
		e := newEnv(t, nil, []int{port}, nil)
		_, err := e.client(tlsCfg).Get(up.URL)
		// The egress code is the reason phrase of a refused CONNECT (clients see only the status line).
		if err == nil || !strings.Contains(err.Error(), CodeBlocked) {
			t.Fatalf("expected CONNECT 403 blocked_destination, got %v", err)
		}
	})
	t.Run("disallowed port", func(t *testing.T) {
		e := newEnv(t, []string{"127.0.0.1"}, nil, nil)
		_, err := e.client(tlsCfg).Get(up.URL)
		if err == nil || !strings.Contains(err.Error(), CodeBlocked) {
			t.Fatalf("expected CONNECT 403 for non-allowed port, got %v", err)
		}
	})
	t.Run("allowed end-to-end TLS", func(t *testing.T) {
		e := newEnv(t, []string{"127.0.0.1"}, []int{port}, nil)
		resp, err := e.client(tlsCfg).Get(up.URL + "/?q=secret")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(b) != "tls-ok" {
			t.Fatalf("body %q", b)
		}
		if strings.Contains(e.logs.String(), "secret") {
			t.Fatal("query leaked into logs")
		}
	})
}

func TestTunnelIdleTimeout(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err == nil {
			time.Sleep(5 * time.Second) // silent upstream
			c.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	e := newEnv(t, []string{"127.0.0.1"}, []int{port}, func(o *Options) { o.TunnelIdle = 300 * time.Millisecond })
	conn, err := net.Dial("tcp", e.proxyURL.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "CONNECT 127.0.0.1:%d HTTP/1.1\r\nHost: 127.0.0.1:%d\r\n\r\n", port, port)
	br := bufio.NewReader(conn)
	line, _ := br.ReadString('\n')
	if !strings.Contains(line, "200") {
		t.Fatalf("connect: %q", line)
	}
	_, _ = br.ReadString('\n')
	start := time.Now()
	_ = conn.SetReadDeadline(time.Now().Add(4 * time.Second))
	_, err = br.ReadByte()
	if err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("tunnel not closed on idle: err=%v after %s", err, time.Since(start))
	}
}

func TestResponseByteCap(t *testing.T) {
	big := bytes.Repeat([]byte("x"), 2<<20)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/declared" {
			w.Header().Set("Content-Length", strconv.Itoa(len(big)))
		} else {
			w.Header().Set("Content-Type", "application/octet-stream") // chunked, no length
			w.(http.Flusher).Flush()
		}
		_, _ = w.Write(big)
	}))
	defer up.Close()
	e := newEnv(t, []string{"127.0.0.1"}, []int{portOf(t, up.URL)}, nil)

	resp, err := e.client(nil).Get(up.URL + "/declared")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway || resp.Header.Get(HeaderEgressError) != CodeResponseTooLarge {
		t.Fatalf("declared too large: status %d", resp.StatusCode)
	}

	resp, err = e.client(nil).Get(up.URL + "/chunked")
	if err != nil {
		t.Fatal(err)
	}
	n, err := io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if err == nil || n > 1<<20+1 {
		t.Fatalf("chunked body not aborted at cap: n=%d err=%v", n, err)
	}
}

func TestRateLimitPerDomain(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer up.Close()
	port := portOf(t, up.URL)
	lookup := func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	e := newEnv(t, []string{"127.0.0.1"}, []int{port}, func(o *Options) {
		o.Dialer.Lookup = lookup
		o.Limiter = &LocalLimiter{RPS: 0.5, Burst: 2}
	})
	c := e.client(nil)
	get := func(host string) *http.Response {
		r, err := c.Get(fmt.Sprintf("http://%s:%d/", host, port))
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r
	}
	// a.shop.example.co.uk and b.shop.example.co.uk share eTLD+1 example.co.uk.
	if get("a.example.co.uk").StatusCode != 200 || get("b.example.co.uk").StatusCode != 200 {
		t.Fatal("burst should allow two requests")
	}
	r := get("c.example.co.uk")
	if r.StatusCode != http.StatusTooManyRequests || r.Header.Get("Retry-After") == "" ||
		r.Header.Get(HeaderEgressError) != CodeRateLimited {
		t.Fatalf("third request: %d retry-after %q", r.StatusCode, r.Header.Get("Retry-After"))
	}
	if get("other.example.org").StatusCode != 200 {
		t.Fatal("different domain must have its own bucket")
	}
}

func TestRedisLimiterFallsBackWhenRedisDown(t *testing.T) {
	rc := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DialTimeout: 100 * time.Millisecond, MaxRetries: -1})
	defer rc.Close()
	logs := &syncBuf{}
	l := &RedisLimiter{Client: rc, RPS: 0.1, Burst: 1, Local: &LocalLimiter{RPS: 0.1, Burst: 1},
		Log: slog.New(slog.NewJSONHandler(logs, nil))}
	ok1, _ := l.Allow(context.Background(), "example.com")
	ok2, wait := l.Allow(context.Background(), "example.com")
	if !ok1 || ok2 || wait <= 0 {
		t.Fatalf("fallback limiter not enforcing: %v %v %v", ok1, ok2, wait)
	}
	if strings.Count(logs.String(), "redis unavailable") != 1 {
		t.Fatalf("expected exactly one degradation warning: %s", logs.String())
	}
}

func TestUpstreamTimeoutAndBadRequests(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(3 * time.Second)
	}))
	defer up.Close()
	e := newEnv(t, []string{"127.0.0.1"}, []int{portOf(t, up.URL)}, func(o *Options) { o.RequestTimeout = 300 * time.Millisecond })
	resp, err := e.client(nil).Get(up.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusGatewayTimeout || resp.Header.Get(HeaderEgressError) != CodeUpstreamTimeout {
		t.Fatalf("timeout: status %d %q", resp.StatusCode, resp.Header.Get(HeaderEgressError))
	}

	// Origin-form request (not a proxy request) and https absolute-form are rejected.
	for _, raw := range []string{
		"GET /foo HTTP/1.1\r\nHost: example.com\r\n\r\n",
		"GET https://example.com/ HTTP/1.1\r\nHost: example.com\r\n\r\n",
	} {
		conn, err := net.Dial("tcp", e.proxyURL.Host)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(conn, raw)
		r, err := http.ReadResponse(bufio.NewReader(conn), nil)
		conn.Close()
		if err != nil || r.StatusCode != http.StatusBadRequest {
			t.Fatalf("%q: %v %v", raw, err, r)
		}
	}
}

func TestDomainOf(t *testing.T) {
	cases := map[string]string{
		"www.example.com": "example.com", "a.b.example.co.uk": "example.co.uk",
		"EXAMPLE.com.": "example.com", "93.184.216.34": "93.184.216.34",
	}
	for in, want := range cases {
		if got := DomainOf(in); got != want {
			t.Errorf("DomainOf(%q)=%q want %q", in, got, want)
		}
	}
}

func BenchmarkDialControl(b *testing.B) {
	d := &Dialer{Policy: netguard.DefaultPolicy()}
	addrs := []string{"93.184.216.34:443", "10.0.0.1:443", "[2606:4700:4700::1111]:443"}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = d.control("tcp", addrs[i%len(addrs)], nil)
	}
}

func BenchmarkDomainOf(b *testing.B) {
	hosts := []string{"www.example.com", "a.b.example.co.uk", "93.184.216.34"}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = DomainOf(hosts[i%len(hosts)])
	}
}
