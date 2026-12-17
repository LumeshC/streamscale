package proxy

// Phase 12.1: connection slots shared by all proxies. Each slot is a member of a sorted set per
// domain, scored with its expiry. A proxy renews the slots it holds, so the slots of a proxy
// that died expire on their own.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
)

// acquireScript: KEYS[1]=slots of a domain; ARGV: limit, member, ttl_ms. Uses Redis' clock, so
// proxies need no synchronized clocks. Returns 1 when the slot was taken.
var acquireScript = redis.NewScript(`
local t = redis.call('TIME')
local now = t[1] * 1000 + math.floor(t[2] / 1000)
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', now)
if redis.call('ZCARD', KEYS[1]) >= tonumber(ARGV[1]) then return 0 end
redis.call('ZADD', KEYS[1], now + ARGV[3], ARGV[2])
redis.call('PEXPIRE', KEYS[1], ARGV[3])
return 1
`)

// renewScript extends a slot. One that expired meanwhile (Redis restarted, a long pause) is
// added again: the connection it stands for is still open.
var renewScript = redis.NewScript(`
local t = redis.call('TIME')
local now = t[1] * 1000 + math.floor(t[2] / 1000)
redis.call('ZADD', KEYS[1], now + ARGV[2], ARGV[1])
redis.call('PEXPIRE', KEYS[1], ARGV[2])
return 1
`)

// RedisSlots hands out the shared slots.
type RedisSlots struct {
	Client  redis.UniversalClient
	Log     *slog.Logger
	Scope   string        // keeps the slots of another entrance apart
	TTL     time.Duration // lifetime of a slot without renewal (default 30 s)
	Timeout time.Duration // per Redis call (default 200 ms)

	degraded atomic.Bool
}

func (s *RedisSlots) ttl() time.Duration {
	if s.TTL <= 0 {
		return 30 * time.Second
	}
	return s.TTL
}

func (s *RedisSlots) call(ctx context.Context, f func(context.Context) error) error {
	d := s.Timeout
	if d <= 0 {
		d = 200 * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	return f(ctx)
}

// try takes one slot. err means Redis did not answer.
func (s *RedisSlots) try(ctx context.Context, domain string, limit int) (release func(), ok bool, err error) {
	var id [12]byte
	_, _ = rand.Read(id[:])
	key, member, ttl := "ss:ext:conn:"+s.Scope+domain, hex.EncodeToString(id[:]), s.ttl()
	var got int
	err = s.call(ctx, func(c context.Context) (e error) {
		got, e = acquireScript.Run(c, s.Client, []string{key}, limit, member, ttl.Milliseconds()).Int()
		return e
	})
	if err != nil {
		if ctx.Err() == nil && s.degraded.CompareAndSwap(false, true) && s.Log != nil {
			s.Log.Warn("egress connection limit: redis unavailable, allowing one connection per domain in this proxy", "err", err)
		}
		// The call may have taken the slot before it timed out or the client went away.
		go func() {
			_ = s.call(context.Background(), func(c context.Context) error { return s.Client.ZRem(c, key, member).Err() })
		}()
		return nil, false, err
	}
	if s.degraded.CompareAndSwap(true, false) && s.Log != nil {
		s.Log.Info("egress connection limit: redis recovered")
	}
	if got != 1 {
		return nil, false, nil
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(ttl / 3)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				_ = s.call(context.Background(), func(c context.Context) error {
					return renewScript.Run(c, s.Client, []string{key}, member, ttl.Milliseconds()).Err()
				})
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(stop)
			<-done // a late renewal must not add the slot back
			_ = s.call(context.Background(), func(c context.Context) error { return s.Client.ZRem(c, key, member).Err() })
		})
	}, true, nil
}
