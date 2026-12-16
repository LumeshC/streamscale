package proxy

// Phase 10.3: per-domain concurrency and per-domain overrides of rate and concurrency.

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DomainLimit overrides the defaults for one registrable domain (0 = default).
type DomainLimit struct {
	RPS         float64
	Concurrency int
}

// ParseDomainLimits parses EGRESS_DOMAIN_LIMITS: "example.com=1/1,docs.example.org=0.5/2"
// (requests per second / concurrent connections). Keys are reduced to the registrable
// domain, like the limiter keys.
func ParseDomainLimits(s string) (map[string]DomainLimit, error) {
	out := map[string]DomainLimit{}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		host, spec, ok := strings.Cut(part, "=")
		rpsS, concS, ok2 := strings.Cut(spec, "/")
		if !ok || !ok2 || strings.TrimSpace(host) == "" {
			return nil, fmt.Errorf("%q: want domain=rps/concurrency", part)
		}
		rps, err := strconv.ParseFloat(strings.TrimSpace(rpsS), 64)
		if err != nil || rps <= 0 || rps > 1000 || math.IsNaN(rps) {
			return nil, fmt.Errorf("%q: rps must be > 0 and <= 1000", part)
		}
		conc, err := strconv.Atoi(strings.TrimSpace(concS))
		if err != nil || conc < 1 || conc > 100 {
			return nil, fmt.Errorf("%q: concurrency must be 1..100", part)
		}
		out[DomainOf(strings.TrimSpace(host))] = DomainLimit{RPS: rps, Concurrency: conc}
	}
	return out, nil
}

// Concurrency bounds simultaneous upstream connections per domain: across all proxies with
// Shared, otherwise within this process. A forward request holds its slot until the response body
// is copied; a CONNECT tunnel holds it for the tunnel's life (closed after TunnelIdle without
// traffic).
type Concurrency struct {
	Default   int
	Overrides map[string]DomainLimit
	Wait      time.Duration // how long a request may wait for a slot
	Shared    *RedisSlots   // nil = this process only

	mu       sync.Mutex
	slots    map[string]chan struct{}
	fallback map[string]chan struct{} // one slot per domain while Redis is unavailable
}

func (c *Concurrency) limit(domain string) int {
	if o, ok := c.Overrides[domain]; ok && o.Concurrency > 0 {
		return o.Concurrency
	}
	return c.Default
}

func (c *Concurrency) sem(m *map[string]chan struct{}, domain string, size int) chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if *m == nil {
		*m = map[string]chan struct{}{}
	}
	s, ok := (*m)[domain]
	if !ok {
		if len(*m) > 10000 { // bound memory: drop idle domains
			for k, v := range *m {
				if len(v) == 0 {
					delete(*m, k)
				}
			}
		}
		s = make(chan struct{}, size)
		(*m)[domain] = s
	}
	return s
}

// Acquire waits up to Wait for a slot. ok=false means none became free; release must be
// called exactly once when ok.
func (c *Concurrency) Acquire(ctx context.Context, domain string) (release func(), ok bool) {
	if c == nil || c.Default <= 0 {
		return func() {}, true
	}
	limit := c.limit(domain)
	if c.Shared == nil {
		return take(ctx, c.sem(&c.slots, domain, limit), c.Wait)
	}
	deadline := time.Now().Add(c.Wait)
	for {
		release, ok, err := c.Shared.try(ctx, domain, limit)
		if err != nil {
			if ctx.Err() != nil {
				return nil, false
			}
			// How many proxies run is unknown here, so each allows one connection per domain.
			return take(ctx, c.sem(&c.fallback, domain, 1), time.Until(deadline))
		}
		if ok {
			return release, true
		}
		pause := 50*time.Millisecond + time.Duration(rand.Int64N(int64(50*time.Millisecond)))
		if time.Until(deadline) < pause {
			return nil, false
		}
		t := time.NewTimer(pause)
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return nil, false
		}
	}
}

// take waits up to wait for a place in s.
func take(ctx context.Context, s chan struct{}, wait time.Duration) (release func(), ok bool) {
	select {
	case s <- struct{}{}:
	default:
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case s <- struct{}{}:
		case <-t.C:
			return nil, false
		case <-ctx.Done():
			return nil, false
		}
	}
	var once sync.Once
	return func() { once.Do(func() { <-s }) }, true
}

// rateFor returns the rate and burst for a domain given the defaults and overrides.
func rateFor(domain string, rps float64, burst int, overrides map[string]DomainLimit) (float64, int) {
	if o, ok := overrides[domain]; ok && o.RPS > 0 {
		return o.RPS, max(1, int(math.Ceil(o.RPS)))
	}
	return rps, burst
}
