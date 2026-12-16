// egress-proxy is the only outbound path for StreamScale extraction workers
// and the renderer. It enforces the SSRF policy (pkg/netguard) on every
// dialed IP, per-domain rate limits, and byte/time caps.
package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/LumeshC/streamscale/egress-proxy/internal/config"
	"github.com/LumeshC/streamscale/egress-proxy/internal/proxy"
	"github.com/LumeshC/streamscale/pkg/conn"
	"github.com/LumeshC/streamscale/pkg/health"
	"github.com/LumeshC/streamscale/pkg/logging"
	"github.com/LumeshC/streamscale/pkg/obs"
	"github.com/redis/go-redis/v9"
)

func main() {
	log := logging.New("egress-proxy")
	if err := conn.Init(); err != nil { // Phase 12.1: TLS and login for Kafka and Redis
		log.Error("connection settings", "err", err)
		os.Exit(2)
	}
	cfg, err := config.Load()
	if err != nil {
		log.Error("config", "err", err)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if len(cfg.AllowPrefixes) > 0 {
		// Test-only escape hatch; must never be set in a real deployment.
		log.Error("egress allowlist active: private destinations in EGRESS_ALLOW_CIDRS are reachable (TEST ONLY)",
			"prefixes", len(cfg.AllowPrefixes))
		go func() {
			t := time.NewTicker(5 * time.Minute)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					log.Error("egress allowlist active (TEST ONLY)", "prefixes", len(cfg.AllowPrefixes))
				}
			}
		}()
	}

	// Phase 11: Prometheus metrics on the health listener (/metrics).
	reg := obs.NewRegistry("egress-proxy")
	var px *proxy.Proxy
	metrics := proxy.NewMetrics(reg, func() float64 {
		if px == nil {
			return 0
		}
		return px.Inflight()
	})
	redisMetrics := obs.NewRedisMetrics(reg)

	overrides, err := proxy.ParseDomainLimits(cfg.DomainLimits)
	if err != nil {
		log.Error("invalid EGRESS_DOMAIN_LIMITS", "err", err)
		os.Exit(1)
	}
	local := &proxy.LocalLimiter{RPS: cfg.DomainRPS, Burst: cfg.DomainBurst, Overrides: overrides}
	var limiter proxy.Limiter = local
	var slots *proxy.RedisSlots
	healthOpts := []health.Option{health.WithRoutes(obs.Route(reg))}
	if cfg.RedisEnabled {
		rc := redis.NewClient(conn.Redis(&redis.Options{
			Addr: cfg.RedisAddr, Password: cfg.RedisPassword, DB: cfg.RedisDB,
			DialTimeout: 500 * time.Millisecond, ReadTimeout: 200 * time.Millisecond,
			WriteTimeout: 200 * time.Millisecond, PoolSize: 20, MaxRetries: 1,
		}))
		defer func() { _ = rc.Close() }()
		rc.AddHook(redisMetrics.Hook())
		limiter = &proxy.RedisLimiter{Client: rc, RPS: cfg.DomainRPS, Burst: cfg.DomainBurst, Overrides: overrides,
			Local: local, Log: log}
		slots = &proxy.RedisSlots{Client: rc, Log: log}
		healthOpts = append(healthOpts, health.WithInfo("redis", func(c context.Context) error { return rc.Ping(c).Err() }))
	}

	px = proxy.New(proxy.Options{
		Policy:         cfg.Policy(),
		Dialer:         &proxy.Dialer{Policy: cfg.Policy(), Timeout: cfg.ConnectTimeout},
		Limiter:        limiter,
		Log:            log,
		RequestTimeout: cfg.RequestTimeout,
		TunnelLifetime: cfg.TunnelLifetime,
		TunnelIdle:     cfg.TunnelIdle,
		MaxBytes:       cfg.MaxBytes,
		MaxConns:       cfg.MaxConns,
		Concurrency: &proxy.Concurrency{Default: cfg.DomainConcurrency, Overrides: overrides,
			Wait: cfg.DomainWait, Shared: slots},
		Metrics: metrics,
	})
	p := px
	defer p.Close()

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           p,
		ReadHeaderTimeout: 5 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          nil,
	}
	hsrv := health.Server(cfg.HealthAddr, nil, healthOpts...)

	errCh := make(chan error, 2)
	go func() {
		log.Info("egress proxy listening", "addr", cfg.ListenAddr,
			"domain_rps", cfg.DomainRPS, "domain_burst", cfg.DomainBurst, "max_bytes", cfg.MaxBytes,
			"domain_concurrency", cfg.DomainConcurrency, "domain_overrides", len(overrides))
		errCh <- srv.ListenAndServe()
	}()
	go func() { errCh <- hsrv.ListenAndServe() }()

	select {
	case <-ctx.Done():
		log.Info("shutdown signal")
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("server", "err", err)
			os.Exit(1)
		}
	}
	shCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shCtx)
	_ = hsrv.Shutdown(shCtx)
	log.Info("shutdown complete")
}
