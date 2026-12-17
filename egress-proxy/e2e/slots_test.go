package e2e_test

import (
	"context"
	"io"
	"log/slog"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"

	"github.com/LumeshC/streamscale/egress-proxy/internal/proxy"
)

// TestConnectionLimitAcrossProxies: three proxies share one limit per domain; slots of a dead
// proxy expire; without Redis each proxy allows one connection.
func TestConnectionLimitAcrossProxies(t *testing.T) {
	if exec.Command("docker", "info").Run() != nil {
		t.Skip("docker not available")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	c, err := tcredis.Run(ctx, "redis:7.4.12-alpine3.22")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Terminate(context.Background()) })
	url, err := c.ConnectionString(ctx)
	if err != nil {
		t.Fatal(err)
	}
	opt, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	const limit, ttl = 2, 900 * time.Millisecond
	newProxy := func(wait time.Duration) (*proxy.Concurrency, *redis.Client) {
		o := *opt
		rc := redis.NewClient(&o)
		t.Cleanup(func() { _ = rc.Close() })
		return &proxy.Concurrency{Default: limit, Wait: wait,
			Shared: &proxy.RedisSlots{Client: rc, TTL: ttl, Timeout: time.Second, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}}, rc
	}

	// 30 requests through 3 proxies, each held longer than the slot's TTL now and then.
	var now, peak, served atomic.Int32
	var wg sync.WaitGroup
	for p := 0; p < 3; p++ {
		px, _ := newProxy(time.Minute)
		for i := 0; i < 10; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				release, ok := px.Acquire(ctx, "example.com")
				if !ok {
					t.Error("no slot within a minute")
					return
				}
				n := now.Add(1)
				for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
				}
				hold := 100 * time.Millisecond
				if i == 0 {
					hold = 2 * ttl // only renewal keeps this slot
				}
				time.Sleep(hold)
				now.Add(-1)
				served.Add(1)
				release()
			}()
		}
	}
	wg.Wait()
	if peak.Load() != limit || served.Load() != 30 {
		t.Fatalf("peak %d (limit %d), served %d of 30", peak.Load(), limit, served.Load())
	}

	// A proxy that dies (its Redis connection is gone, so nothing is renewed) frees its slots after the TTL.
	dead, deadRedis := newProxy(0)
	for i := 0; i < limit; i++ {
		if _, ok := dead.Acquire(ctx, "example.com"); !ok {
			t.Fatal("no slot")
		}
	}
	live, _ := newProxy(0)
	if _, ok := live.Acquire(ctx, "example.com"); ok {
		t.Fatal("limit exceeded")
	}
	if r, ok := live.Acquire(ctx, "example.org"); !ok {
		t.Fatal("another domain must not be affected")
	} else {
		r()
	}
	// The entrance for browser measurements (Phase 15.1) has its own slots.
	visits, visitsRedis := newProxy(0)
	visits.Shared = &proxy.RedisSlots{Client: visitsRedis, TTL: ttl, Timeout: time.Second, Scope: "visit:"}
	if r, ok := visits.Acquire(ctx, "example.com"); !ok {
		t.Fatal("a measurement waits for the slots of page reads")
	} else {
		r()
	}
	_ = deadRedis.Close()
	live.Wait = 5 * time.Second
	release, ok := live.Acquire(ctx, "example.com")
	if !ok {
		t.Fatal("slots of the dead proxy did not expire")
	}
	release()

	// Redis down: one connection per domain in each proxy.
	if err := c.Terminate(ctx); err != nil {
		t.Fatal(err)
	}
	live.Wait = 100 * time.Millisecond
	r1, ok := live.Acquire(ctx, "example.com")
	if !ok {
		t.Fatal("no connection allowed without Redis")
	}
	if _, ok := live.Acquire(ctx, "example.com"); ok {
		t.Fatal("more than one connection without Redis")
	}
	r1()
	if r, ok := live.Acquire(ctx, "example.com"); !ok {
		t.Fatal("fallback slot not released")
	} else {
		r()
	}
}
