package proxy

import (
	"context"
	"log/slog"
	"math"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
	"golang.org/x/net/publicsuffix"
)

// Limiter is a per-registrable-domain token bucket.
type Limiter interface {
	// Allow takes one token for domain; when denied it returns how long to wait.
	Allow(ctx context.Context, domain string) (bool, time.Duration)
}

// DomainOf returns the rate-limit key for a host: eTLD+1 for names, the IP
// itself for literals, the host when the suffix list cannot decide.
func DomainOf(host string) string {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if _, err := netip.ParseAddr(host); err == nil {
		return host
	}
	if d, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		return d
	}
	return host
}

// LocalLimiter is an in-process token bucket per domain.
type LocalLimiter struct {
	RPS       float64
	Burst     int
	Overrides map[string]DomainLimit // Phase 10.3: per-domain rate
	Now       func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket
}

type bucket struct {
	tokens float64
	last   time.Time
}

func (l *LocalLimiter) Allow(_ context.Context, domain string) (bool, time.Duration) {
	now := time.Now()
	if l.Now != nil {
		now = l.Now()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.buckets == nil {
		l.buckets = map[string]*bucket{}
	}
	rps, burst := rateFor(domain, l.RPS, l.Burst, l.Overrides)
	b, ok := l.buckets[domain]
	if !ok {
		b = &bucket{tokens: float64(burst), last: now}
		l.buckets[domain] = b
	}
	b.tokens = math.Min(float64(burst), b.tokens+now.Sub(b.last).Seconds()*rps)
	b.last = now
	if len(l.buckets) > 10000 { // bound memory: drop idle full buckets
		for k, v := range l.buckets {
			if k != domain && v.tokens >= float64(l.Burst) {
				delete(l.buckets, k)
			}
		}
	}
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	return false, time.Duration((1 - b.tokens) / rps * float64(time.Second))
}

// tokenBucketScript: KEYS[1]=bucket key; ARGV: rps, burst, now_ms, ttl_s.
// Returns {allowed(0/1), wait_ms}.
var tokenBucketScript = redis.NewScript(`
local rps = tonumber(ARGV[1])
local burst = tonumber(ARGV[2])
local now = tonumber(ARGV[3])
local ttl = tonumber(ARGV[4])
local s = redis.call('HMGET', KEYS[1], 't', 'ts')
local tokens = tonumber(s[1])
local ts = tonumber(s[2])
if tokens == nil then tokens = burst; ts = now end
tokens = math.min(burst, tokens + (math.max(0, now - ts) / 1000.0) * rps)
local allowed = 0
local wait = 0
if tokens >= 1 then
  tokens = tokens - 1
  allowed = 1
else
  wait = math.ceil((1 - tokens) / rps * 1000)
end
redis.call('HSET', KEYS[1], 't', tostring(tokens), 'ts', tostring(now))
redis.call('EXPIRE', KEYS[1], ttl)
return {allowed, wait}
`)

// RedisLimiter shares buckets across proxy replicas. On Redis errors it falls
// back to Local (same parameters) and logs once per transition.
type RedisLimiter struct {
	Client    redis.UniversalClient
	RPS       float64
	Burst     int
	Overrides map[string]DomainLimit // Phase 10.3: per-domain rate
	Local     *LocalLimiter
	Log       *slog.Logger
	Timeout   time.Duration
	Scope     string // keeps the buckets of another entrance apart

	degraded atomic.Bool
}

func (l *RedisLimiter) Allow(ctx context.Context, domain string) (bool, time.Duration) {
	timeout := l.Timeout
	if timeout <= 0 {
		timeout = 200 * time.Millisecond
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	rps, burst := rateFor(domain, l.RPS, l.Burst, l.Overrides)
	res, err := tokenBucketScript.Run(cctx, l.Client, []string{"ss:ext:rl:" + l.Scope + domain},
		rps, burst, time.Now().UnixMilli(), 60).Int64Slice()
	if err != nil || len(res) != 2 {
		if l.degraded.CompareAndSwap(false, true) && l.Log != nil {
			l.Log.Warn("egress rate limiter: redis unavailable, using in-process limiter", "err", err)
		}
		return l.Local.Allow(ctx, domain)
	}
	if l.degraded.CompareAndSwap(true, false) && l.Log != nil {
		l.Log.Info("egress rate limiter: redis recovered")
	}
	return res[0] == 1, time.Duration(res[1]) * time.Millisecond
}
