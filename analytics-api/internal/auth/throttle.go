package auth

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
)

// Throttle counts failed sign-ins per key (hashed email) in a fixed window.
type Throttle interface {
	Blocked(ctx context.Context, key string) (bool, time.Duration)
	Fail(ctx context.Context, key string)
	Reset(ctx context.Context, key string)
}

// MemoryThrottle is an in-process throttle (single replica, or Redis down).
type MemoryThrottle struct {
	MaxFailures int
	Window      time.Duration
	Now         func() time.Time

	mu sync.Mutex
	m  map[string]memEntry
}

type memEntry struct {
	n     int
	until time.Time
}

func (t *MemoryThrottle) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

func (t *MemoryThrottle) Blocked(_ context.Context, key string) (bool, time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.m[key]
	if !ok || t.now().After(e.until) {
		return false, 0
	}
	return e.n >= t.MaxFailures, e.until.Sub(t.now())
}

func (t *MemoryThrottle) Fail(_ context.Context, key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m == nil {
		t.m = map[string]memEntry{}
	}
	e, ok := t.m[key]
	if !ok || t.now().After(e.until) {
		e = memEntry{until: t.now().Add(t.Window)}
	}
	e.n++
	t.m[key] = e
	if len(t.m) > 100_000 { // bound memory
		for k, v := range t.m {
			if t.now().After(v.until) {
				delete(t.m, k)
			}
		}
	}
}

func (t *MemoryThrottle) Reset(_ context.Context, key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.m, key)
}

// RedisThrottle shares counters across API replicas; falls back to Local on errors.
type RedisThrottle struct {
	Client      redis.UniversalClient
	MaxFailures int
	Window      time.Duration
	Local       *MemoryThrottle
	Log         *slog.Logger

	degraded atomic.Bool
}

func (t *RedisThrottle) key(k string) string { return "ss:api:login:" + k }

func (t *RedisThrottle) ok(err error) bool {
	if err == nil || err == redis.Nil {
		if t.degraded.CompareAndSwap(true, false) && t.Log != nil {
			t.Log.Info("login throttle: redis recovered")
		}
		return true
	}
	if t.degraded.CompareAndSwap(false, true) && t.Log != nil {
		t.Log.Warn("login throttle: redis unavailable, using in-process counters", "err", err)
	}
	return false
}

func (t *RedisThrottle) Blocked(ctx context.Context, key string) (bool, time.Duration) {
	cctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	n, err := t.Client.Get(cctx, t.key(key)).Int()
	if !t.ok(err) {
		return t.Local.Blocked(ctx, key)
	}
	if n < t.MaxFailures {
		return false, 0
	}
	ttl, _ := t.Client.TTL(cctx, t.key(key)).Result()
	return true, ttl
}

func (t *RedisThrottle) Fail(ctx context.Context, key string) {
	cctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	pipe := t.Client.TxPipeline()
	pipe.Incr(cctx, t.key(key))
	pipe.ExpireNX(cctx, t.key(key), t.Window)
	_, err := pipe.Exec(cctx)
	if !t.ok(err) {
		t.Local.Fail(ctx, key)
	}
}

func (t *RedisThrottle) Reset(ctx context.Context, key string) {
	cctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if !t.ok(t.Client.Del(cctx, t.key(key)).Err()) {
		t.Local.Reset(ctx, key)
	}
	t.Local.Reset(ctx, key)
}
