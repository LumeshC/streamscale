package proxy

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/pkg/obs"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestParseDomainLimits(t *testing.T) {
	m, err := ParseDomainLimits(" www.Example.com=1/1, docs.example.org=0.5/3 ,")
	if err != nil {
		t.Fatal(err)
	}
	if m["example.com"] != (DomainLimit{RPS: 1, Concurrency: 1}) || m["example.org"] != (DomainLimit{RPS: 0.5, Concurrency: 3}) {
		t.Fatalf("parsed %v", m)
	}
	for _, bad := range []string{"example.com", "example.com=1", "example.com=0/1", "example.com=1/0", "=1/1",
		"example.com=x/1", "example.com=1/101"} {
		if _, err := ParseDomainLimits(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if m, err := ParseDomainLimits(""); err != nil || len(m) != 0 {
		t.Fatalf("empty: %v %v", m, err)
	}
}

// Requests beyond the domain's concurrency wait for a slot; if none frees up within the
// wait budget they get 429 egress_rate_limited (transient for the worker). Other domains
// and overrides have their own limits.
func TestConcurrencyPerDomain(t *testing.T) {
	var inflight, peak atomic.Int32
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := inflight.Add(1)
		defer inflight.Add(-1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		if r.URL.Path == "/slow" {
			<-release
		}
	}))
	defer up.Close()
	port := portOf(t, up.URL)
	lookup := func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	e := newEnv(t, []string{"127.0.0.1"}, []int{port}, func(o *Options) {
		o.Dialer.Lookup = lookup
		o.RequestTimeout = 5 * time.Second
		o.Concurrency = &Concurrency{Default: 2, Wait: 200 * time.Millisecond,
			Overrides: map[string]DomainLimit{"strict.example": {Concurrency: 1}}}
	})
	c := e.client(nil)
	get := func(host, path string) int {
		r, err := c.Get(fmt.Sprintf("http://%s:%d%s", host, port, path))
		if err != nil {
			t.Error(err)
			return 0
		}
		r.Body.Close()
		if r.StatusCode == http.StatusTooManyRequests && r.Header.Get(HeaderEgressError) != CodeRateLimited {
			t.Errorf("429 without %s", CodeRateLimited)
		}
		return r.StatusCode
	}
	var wg sync.WaitGroup
	codes := make(chan int, 3)
	for i := 0; i < 2; i++ { // fill both slots of a.example.com
		wg.Add(1)
		go func() { defer wg.Done(); codes <- get("a.example.com", "/slow") }()
	}
	time.Sleep(150 * time.Millisecond)
	if got := get("b.example.com", "/"); got != http.StatusTooManyRequests { // same domain, no slot
		t.Fatalf("third concurrent request to example.com: %d", got)
	}
	if got := get("other.example.net", "/"); got != 200 {
		t.Fatalf("another domain must not wait: %d", got)
	}
	// A slot freed within the wait budget is taken.
	wg.Add(1)
	go func() { defer wg.Done(); codes <- get("c.example.com", "/") }()
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	close(codes)
	for code := range codes {
		if code != 200 {
			t.Fatalf("queued request: %d", code)
		}
	}
	if peak.Load() > 3 { // 2 for example.com + 1 for example.net at most
		t.Fatalf("peak concurrency %d", peak.Load())
	}

	// Override: strict.example allows one connection.
	block := make(chan struct{})
	up2 := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-block }))
	defer up2.Close()
	p2 := portOf(t, up2.URL)
	e2 := newEnv(t, []string{"127.0.0.1"}, []int{p2}, func(o *Options) {
		o.Dialer.Lookup = lookup
		o.Concurrency = &Concurrency{Default: 5, Wait: 100 * time.Millisecond,
			Overrides: map[string]DomainLimit{"strict.example": {Concurrency: 1}}}
	})
	c2 := e2.client(nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if r, err := c2.Get(fmt.Sprintf("http://strict.example:%d/", p2)); err == nil {
			r.Body.Close()
		}
	}()
	time.Sleep(100 * time.Millisecond)
	r, err := c2.Get(fmt.Sprintf("http://www.strict.example:%d/", p2))
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	close(block)
	<-done
	if r.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("override concurrency 1: second request %d", r.StatusCode)
	}
}

func TestRateOverride(t *testing.T) {
	l := &LocalLimiter{RPS: 100, Burst: 100, Overrides: map[string]DomainLimit{"slow.example": {RPS: 1}}}
	ctx := context.Background()
	if ok, _ := l.Allow(ctx, "slow.example"); !ok {
		t.Fatal("first request")
	}
	if ok, wait := l.Allow(ctx, "slow.example"); ok || wait <= 0 {
		t.Fatalf("override 1 rps allowed a second request at once (wait %v)", wait)
	}
	for i := 0; i < 50; i++ {
		if ok, _ := l.Allow(ctx, "fast.example"); !ok {
			t.Fatalf("default rate denied request %d", i)
		}
	}
}

func TestUnknownHostIsDNSNotFound(t *testing.T) {
	e := newEnv(t, nil, nil, func(o *Options) {
		o.Dialer.Lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}
	})
	r, err := e.client(nil).Get("http://does-not-exist.example.com/")
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if r.StatusCode != http.StatusBadGateway || r.Header.Get(HeaderEgressError) != CodeDNSNotFound {
		t.Fatalf("status %d code %q", r.StatusCode, r.Header.Get(HeaderEgressError))
	}
	// HTTPS: the code is the CONNECT reason phrase.
	_, err = e.client(nil).Get("https://does-not-exist.example.com/")
	if err == nil || !strings.Contains(err.Error(), CodeDNSNotFound) {
		t.Fatalf("CONNECT to an unknown host: %v", err)
	}
	// A temporary resolver failure stays a (transient) connect failure.
	e2 := newEnv(t, nil, nil, func(o *Options) {
		o.Dialer.Lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
			return nil, &net.DNSError{Err: "server misbehaving", Name: host, IsTemporary: true}
		}
	})
	r, err = e2.client(nil).Get("http://flaky-dns.example.com/")
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if r.Header.Get(HeaderEgressError) != CodeConnectFailed {
		t.Fatalf("temporary DNS failure: %q", r.Header.Get(HeaderEgressError))
	}
}

func TestEgressMetrics(t *testing.T) {
	reg := prometheus.NewRegistry()
	var px *Proxy
	m := NewMetrics(reg, func() float64 { return px.Inflight() })
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("hello")) }))
	defer up.Close()
	port := portOf(t, up.URL)
	e := newEnv(t, []string{"127.0.0.1"}, []int{port}, func(o *Options) {
		o.Metrics = m
		o.Dialer.Lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
			if host == "gone.example.com" {
				return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
			}
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}
	})
	px = New(Options{})
	c := e.client(nil)
	for _, u := range []string{fmt.Sprintf("http://ok.example.com:%d/secret?token=x", port), "http://gone.example.com/",
		"http://localhost/"} {
		if r, err := c.Get(u); err == nil {
			r.Body.Close()
		}
	}
	if testutil.ToFloat64(m.requests.WithLabelValues("allowed", "forward")) != 1 ||
		testutil.ToFloat64(m.requests.WithLabelValues(CodeDNSNotFound, "forward")) != 1 ||
		testutil.ToFloat64(m.requests.WithLabelValues("blocked_host", "forward")) != 1 ||
		testutil.ToFloat64(m.bytes.WithLabelValues("forward")) != 5 {
		t.Fatal("egress metrics")
	}
	if v := obs.LabelViolations(reg, 50); len(v) != 0 {
		t.Fatal(v)
	}
	if DecisionLabel("blocked_host:internal") != "blocked_host" || DecisionLabel("weird") != "other" {
		t.Fatal("DecisionLabel")
	}
}
