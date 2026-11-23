package extraction

import (
	"context"
	"log/slog"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
)

// SubmitLimiter limits submissions per principal (user or key) per minute.
type SubmitLimiter interface {
	Allow(ctx context.Context, keyID string) (bool, time.Duration)
}

// RedisSubmitLimiter is a fixed one-minute window in Redis. Redis is optional:
// when it fails, submissions are allowed and a warning is logged at most once
// per minute (an optional dependency must not block the write path).
type RedisSubmitLimiter struct {
	Client    redis.UniversalClient
	PerMinute int
	Log       *slog.Logger
	Now       func() time.Time

	lastWarn atomic.Int64
}

func (l *RedisSubmitLimiter) Allow(ctx context.Context, keyID string) (bool, time.Duration) {
	now := time.Now()
	if l.Now != nil {
		now = l.Now()
	}
	minute := now.Unix() / 60
	key := "ss:api:rl:key:" + keyID + ":" + strconv.FormatInt(minute, 10)
	cctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	pipe := l.Client.TxPipeline()
	incr := pipe.Incr(cctx, key)
	pipe.Expire(cctx, key, 2*time.Minute)
	if _, err := pipe.Exec(cctx); err != nil {
		if last := l.lastWarn.Load(); now.Unix()-last >= 60 && l.lastWarn.CompareAndSwap(last, now.Unix()) && l.Log != nil {
			l.Log.Warn("submission rate limiter: redis unavailable, allowing", "err", err)
		}
		return true, 0
	}
	if incr.Val() > int64(l.PerMinute) {
		return false, time.Duration(60-now.Unix()%60) * time.Second
	}
	return true, 0
}

// NoLimit allows everything (Redis disabled).
type NoLimit struct{}

func (NoLimit) Allow(context.Context, string) (bool, time.Duration) { return true, 0 }
