// Package proxy is StreamScale's SSRF-enforcing egress proxy: an HTTP
// forward proxy (absolute-form http:// requests) plus CONNECT tunnels for
// HTTPS. Every outbound connection goes through Dialer, which validates the
// IP actually dialed. TLS is never terminated.
package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/LumeshC/streamscale/pkg/netguard"
)

// Error codes returned in X-StreamScale-Egress-Error (J2).
const (
	HeaderEgressError    = "X-StreamScale-Egress-Error"
	CodeBlocked          = "blocked_destination"
	CodeRateLimited      = "egress_rate_limited"
	CodeConnectFailed    = "upstream_connect_failed"
	CodeUpstreamTimeout  = "upstream_timeout"
	CodeBadProxyRequest  = "bad_proxy_request"
	CodeOverloaded       = "proxy_overloaded"
	CodeResponseTooLarge = "response_too_large"
	CodeDNSNotFound      = "dns_not_found" // Phase 10.3: the host does not exist (permanent)
)

// Options configures the proxy.
type Options struct {
	Policy         netguard.Policy
	Dialer         *Dialer
	Limiter        Limiter
	Log            *slog.Logger
	RequestTimeout time.Duration
	TunnelLifetime time.Duration
	TunnelIdle     time.Duration
	MaxBytes       int64
	MaxConns       int
	Concurrency    *Concurrency // Phase 10.3: per-domain connection limit (nil = none)
	Metrics        *Metrics     // Phase 11 (nil = none)
}

// Proxy is an http.Handler.
type Proxy struct {
	o         Options
	transport *http.Transport
	inflight  atomic.Int64
}

// New builds a Proxy.
func New(o Options) *Proxy {
	p := &Proxy{o: o}
	p.transport = &http.Transport{
		Proxy: nil, // never chain to HTTP_PROXY from the environment
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			host, portStr, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			port, _ := strconv.Atoi(portStr)
			conn, _, err := o.Dialer.Dial(ctx, host, port)
			return conn, err
		},
		DisableCompression:     true, // pass bodies through unchanged
		MaxIdleConns:           64,
		IdleConnTimeout:        30 * time.Second,
		ResponseHeaderTimeout:  o.RequestTimeout,
		MaxResponseHeaderBytes: 64 << 10,
		ForceAttemptHTTP2:      false,
	}
	return p
}

// Close releases idle upstream connections.
func (p *Proxy) Close() { p.transport.CloseIdleConnections() }

type logEntry struct {
	method, host, ip, decision string
	port, status               int
	bytes                      int64
	start                      time.Time
}

// Inflight is the number of open requests and tunnels.
func (p *Proxy) Inflight() float64 { return float64(p.inflight.Load()) }

func (p *Proxy) logConn(e *logEntry) {
	p.o.Metrics.observe(e)
	// Never log paths, query strings or headers.
	p.o.Log.Info("egress",
		"method", e.method, "host", e.host, "port", e.port, "ip", e.ip,
		"decision", e.decision, "status", e.status, "bytes", e.bytes,
		"duration_ms", time.Since(e.start).Milliseconds())
}

func writeErr(w http.ResponseWriter, status int, code string, retryAfter time.Duration) {
	w.Header().Set(HeaderEgressError, code)
	w.Header().Set("Content-Type", "application/json")
	if retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(retryAfter.Seconds()))))
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}

// writeConnectErr answers a refused CONNECT. HTTPS clients usually expose only the status
// line of a failed CONNECT (not headers), so the egress code is also the reason phrase:
// "HTTP/1.1 502 dns_not_found". Codes are [a-z_] only.
func writeConnectErr(w http.ResponseWriter, status int, code string, retryAfter time.Duration) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		writeErr(w, status, code, retryAfter)
		return
	}
	conn, buf, err := hj.Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	body, _ := json.Marshal(map[string]string{"error": code})
	ra := ""
	if retryAfter > 0 {
		ra = "Retry-After: " + strconv.Itoa(int(math.Ceil(retryAfter.Seconds()))) + "\r\n"
	}
	_, _ = fmt.Fprintf(buf, "HTTP/1.1 %d %s\r\n%s: %s\r\nContent-Type: application/json\r\n%sContent-Length: %d\r\n"+
		"Connection: close\r\n\r\n%s", status, code, HeaderEgressError, code, ra, len(body), body)
	_ = buf.Flush()
}

func classifyDialErr(err error) (int, string) {
	if errors.Is(err, ErrBlocked) {
		return http.StatusForbidden, CodeBlocked
	}
	var de *net.DNSError
	if errors.As(err, &de) && de.IsNotFound {
		return http.StatusBadGateway, CodeDNSNotFound
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() || errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout, CodeUpstreamTimeout
	}
	return http.StatusBadGateway, CodeConnectFailed
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if n := p.inflight.Add(1); p.o.MaxConns > 0 && n > int64(p.o.MaxConns) {
		p.inflight.Add(-1)
		writeErr(w, http.StatusServiceUnavailable, CodeOverloaded, time.Second)
		return
	}
	defer p.inflight.Add(-1)

	if r.Method == http.MethodConnect {
		p.serveConnect(w, r)
		return
	}
	p.serveForward(w, r)
}

// precheck validates host/port and applies the rate and concurrency limits. Returns false if
// it already wrote an error response; otherwise release must be called when the upstream
// connection is done.
func (p *Proxy) precheck(w http.ResponseWriter, r *http.Request, e *logEntry, host string, port int,
	writeErr func(http.ResponseWriter, int, string, time.Duration)) (func(), bool) {
	if !p.o.Policy.PortAllowed(port) {
		e.decision, e.status = "blocked_port", http.StatusForbidden
		writeErr(w, e.status, CodeBlocked, 0)
		return nil, false
	}
	if _, err := p.o.Policy.CheckHost(host); err != nil {
		e.decision, e.status = "blocked_host:"+netguard.ReasonOf(err), http.StatusForbidden
		writeErr(w, e.status, CodeBlocked, 0)
		return nil, false
	}
	domain := DomainOf(host)
	if p.o.Limiter != nil {
		if ok, wait := p.o.Limiter.Allow(r.Context(), domain); !ok {
			e.decision, e.status = "rate_limited", http.StatusTooManyRequests
			writeErr(w, e.status, CodeRateLimited, wait)
			return nil, false
		}
	}
	release, ok := p.o.Concurrency.Acquire(r.Context(), domain)
	if !ok {
		e.decision, e.status = "concurrency_limited", http.StatusTooManyRequests
		writeErr(w, e.status, CodeRateLimited, time.Second)
		return nil, false
	}
	return release, true
}

var hopByHop = []string{
	"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization",
	"Te", "Trailer", "Transfer-Encoding", "Upgrade",
}

func stripHopByHop(h http.Header) {
	for _, f := range h.Values("Connection") {
		for _, name := range strings.Split(f, ",") {
			h.Del(strings.TrimSpace(name))
		}
	}
	for _, k := range hopByHop {
		h.Del(k)
	}
}

func (p *Proxy) serveForward(w http.ResponseWriter, r *http.Request) {
	e := &logEntry{method: r.Method, start: time.Now()}
	defer p.logConn(e)

	if !r.URL.IsAbs() || r.URL.Scheme != "http" || r.URL.Host == "" || r.URL.User != nil {
		e.decision, e.status = "bad_request", http.StatusBadRequest
		writeErr(w, e.status, CodeBadProxyRequest, 0)
		return
	}
	host := r.URL.Hostname()
	port := 80
	if ps := r.URL.Port(); ps != "" {
		n, err := strconv.Atoi(ps)
		if err != nil {
			e.decision, e.status = "bad_request", http.StatusBadRequest
			writeErr(w, e.status, CodeBadProxyRequest, 0)
			return
		}
		port = n
	}
	e.host, e.port = host, port
	release, ok := p.precheck(w, r, e, host, port, writeErr)
	if !ok {
		return
	}
	defer release()

	ctx, cancel := context.WithTimeout(r.Context(), p.o.RequestTimeout)
	defer cancel()
	out := r.Clone(ctx)
	out.RequestURI = ""
	stripHopByHop(out.Header)
	out.Header.Del("X-Forwarded-For")
	out.Header.Del("Forwarded")
	out.Header.Del("Via")

	resp, err := p.transport.RoundTrip(out)
	if err != nil {
		var code string
		e.status, code = classifyDialErr(err)
		e.decision = code
		if code == CodeBlocked {
			e.decision = "blocked_ip"
		}
		writeErr(w, e.status, code, 0)
		return
	}
	defer resp.Body.Close()

	if resp.ContentLength > p.o.MaxBytes {
		e.decision, e.status = "too_large", http.StatusBadGateway
		writeErr(w, e.status, CodeResponseTooLarge, 0)
		return
	}
	stripHopByHop(resp.Header)
	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	e.status, e.decision = resp.StatusCode, "allowed"
	n, err := io.Copy(w, io.LimitReader(resp.Body, p.o.MaxBytes+1))
	e.bytes = n
	if n > p.o.MaxBytes {
		e.decision = "truncated_too_large"
		panic(http.ErrAbortHandler) // abort: client sees an incomplete body, never a silently cut one
	}
	if err != nil {
		e.decision = "upstream_body_error"
	}
}

func (p *Proxy) serveConnect(w http.ResponseWriter, r *http.Request) {
	e := &logEntry{method: r.Method, start: time.Now()}
	defer p.logConn(e)

	host, portStr, err := net.SplitHostPort(r.Host)
	port, perr := strconv.Atoi(portStr)
	if err != nil || perr != nil || host == "" {
		e.decision, e.status = "bad_request", http.StatusBadRequest
		writeErr(w, e.status, CodeBadProxyRequest, 0)
		return
	}
	e.host, e.port = host, port
	release, ok := p.precheck(w, r, e, host, port, writeConnectErr)
	if !ok {
		return
	}
	defer release()

	dctx, cancel := context.WithTimeout(r.Context(), p.o.Dialer.Timeout+time.Second)
	upstream, res, err := p.o.Dialer.Dial(dctx, host, port)
	cancel()
	e.ip = res.IP.String()
	if err != nil {
		var code string
		e.status, code = classifyDialErr(err)
		e.decision = code
		if code == CodeBlocked {
			e.decision = "blocked_ip"
		}
		writeConnectErr(w, e.status, code, 0)
		return
	}
	defer upstream.Close()

	hj, ok := w.(http.Hijacker)
	if !ok {
		e.decision, e.status = "no_hijack", http.StatusInternalServerError
		writeErr(w, e.status, CodeBadProxyRequest, 0)
		return
	}
	client, buf, err := hj.Hijack()
	if err != nil {
		e.decision = "hijack_failed"
		return
	}
	defer client.Close()
	if _, err := client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		return
	}
	e.status, e.decision = http.StatusOK, "tunnel"

	deadline := time.Now().Add(p.o.TunnelLifetime)
	var total atomic.Int64
	done := make(chan struct{}, 2)
	pipe := func(dst, src net.Conn, pre io.Reader) {
		defer func() { done <- struct{}{} }()
		bufb := make([]byte, 32<<10)
		var r io.Reader = src
		if pre != nil {
			r = io.MultiReader(pre, src)
		}
		for {
			idle := time.Now().Add(p.o.TunnelIdle)
			if idle.After(deadline) {
				idle = deadline
			}
			_ = src.SetReadDeadline(idle)
			n, rerr := r.Read(bufb)
			if n > 0 {
				if total.Add(int64(n)) > p.o.MaxBytes {
					return
				}
				_ = dst.SetWriteDeadline(idle)
				if _, werr := dst.Write(bufb[:n]); werr != nil {
					return
				}
			}
			if rerr != nil {
				return
			}
		}
	}
	var pre io.Reader
	if buf != nil && buf.Reader.Buffered() > 0 {
		pre = io.LimitReader(buf.Reader, int64(buf.Reader.Buffered()))
	}
	go pipe(upstream, client, pre)
	go pipe(client, upstream, nil)
	<-done // either side finished, idle, lifetime or byte cap: tear down both
	_ = client.Close()
	_ = upstream.Close()
	<-done
	e.bytes = total.Load()
	if e.bytes > p.o.MaxBytes {
		e.decision = "tunnel_too_large"
	}
}
