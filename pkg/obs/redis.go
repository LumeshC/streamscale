package obs

import (
	"context"
	"errors"
	"net"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
)

// RedisMetrics observes go-redis commands: streamscale_redis_command_seconds{command} and
// streamscale_redis_errors_total{command} (redis.Nil is a normal "not found", not an error).
type RedisMetrics struct {
	dur  *prometheus.HistogramVec
	errs *prometheus.CounterVec
}

// NewRedisMetrics registers the Redis metrics once per registry; add its Hook to every client.
func NewRedisMetrics(reg prometheus.Registerer) *RedisMetrics {
	m := &RedisMetrics{
		dur: prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: Namespace, Name: "redis_command_seconds",
			Help: "Redis command duration (pipelines count as one 'pipeline').", Buckets: FastBuckets},
			[]string{"command"}),
		errs: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: Namespace, Name: "redis_errors_total",
			Help: "Failed Redis commands (timeouts, connection errors)."}, []string{"command"}),
	}
	reg.MustRegister(m.dur, m.errs)
	return m
}

var redisCommands = map[string]bool{
	"get": true, "set": true, "setnx": true, "del": true, "incr": true, "incrby": true, "expire": true,
	"pexpire": true, "ttl": true, "pttl": true, "eval": true, "evalsha": true, "hget": true, "hset": true,
	"hmget": true, "hincrby": true, "hgetall": true, "zadd": true, "zrange": true, "zrangebyscore": true,
	"zremrangebyscore": true, "zcard": true, "pfadd": true, "pfcount": true, "ping": true, "exists": true,
	"mget": true, "scan": true, "script": true, "hello": true, "client": true,
}

// Hook returns the go-redis hook.
func (m *RedisMetrics) Hook() redis.Hook { return redisHook{m} }

type redisHook struct{ m *RedisMetrics }

func (h redisHook) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := next(ctx, network, addr)
		if err != nil {
			h.m.errs.WithLabelValues("dial").Inc()
		}
		return c, err
	}
}

func (h redisHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		start := time.Now()
		err := next(ctx, cmd)
		name := Bounded(strings.ToLower(cmd.Name()), redisCommands)
		h.m.dur.WithLabelValues(name).Observe(time.Since(start).Seconds())
		if err != nil && !errors.Is(err, redis.Nil) {
			h.m.errs.WithLabelValues(name).Inc()
		}
		return err
	}
}

func (h redisHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		start := time.Now()
		err := next(ctx, cmds)
		h.m.dur.WithLabelValues("pipeline").Observe(time.Since(start).Seconds())
		if err != nil && !errors.Is(err, redis.Nil) {
			h.m.errs.WithLabelValues("pipeline").Inc()
		}
		return err
	}
}
