// analytics-api serves read-only REST endpoints over StreamScale analytics.
package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata" // the image has no time zone files; websites have a time zone (Phase 14)

	"github.com/LumeshC/streamscale/analytics-api/api"
	"github.com/LumeshC/streamscale/analytics-api/internal/config"
	"github.com/LumeshC/streamscale/analytics-api/internal/handler"
	"github.com/LumeshC/streamscale/analytics-api/internal/kafkalag"
	"github.com/LumeshC/streamscale/analytics-api/internal/live"
	"github.com/LumeshC/streamscale/analytics-api/internal/repo"
	"github.com/LumeshC/streamscale/pkg/conn"
	"github.com/LumeshC/streamscale/pkg/health"
	"github.com/LumeshC/streamscale/pkg/logging"
	"github.com/LumeshC/streamscale/pkg/obs"
)

func main() {
	log := logging.New("analytics-api")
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

	// Phase 11.3: tracing (exported only with OTEL_ENABLED=true; context is always propagated).
	stopTracing, err := obs.SetupTracing(ctx, "analytics-api", obs.TraceConfigFromEnv())
	if err != nil {
		log.Error("tracing", "err", err)
		os.Exit(2)
	}
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = stopTracing(c)
	}()

	// Phase 11: Prometheus metrics, served on the internal ops listener only.
	reg := obs.NewRegistry("analytics-api")
	tracer := obs.NewQueryTracer(reg)
	redisMetrics := obs.NewRedisMetrics(reg)

	pool, err := repo.NewPool(ctx, repo.PoolConfig{
		URL: cfg.DatabaseURL, MaxConns: cfg.DBMaxConns, StatementTimeout: cfg.DBStatementTimeout, Tracer: tracer,
	})
	if err != nil {
		log.Error("postgres pool", "err", err)
		os.Exit(1)
	}
	defer pool.Close()
	reg.MustRegister(obs.NewPoolCollector(pool, "read"))

	var src live.Source = live.Disabled{}
	if cfg.RedisEnabled {
		r := live.NewRedis(live.Options{Addr: cfg.RedisAddr, Password: cfg.RedisPass, DB: cfg.RedisDB, Timeout: cfg.RedisTimeout,
			Hook: redisMetrics.Hook()})
		defer func() { _ = r.Close() }()
		src = r
	}

	var lag kafkalag.Source = kafkalag.Disabled{}
	if cfg.KafkaEnabled {
		lag = kafkalag.New(kafkalag.Options{Brokers: cfg.KafkaBrokers, GroupID: cfg.KafkaGroupID, Topic: cfg.KafkaTopic, Timeout: cfg.KafkaTimeout})
	}

	bg := newLoops(reg, cfg.RunsLoops(), log)
	routes, protect, skipTimeout, stopExt, err := setupExtraction(ctx, cfg, log, observability{reg, tracer, redisMetrics, bg})
	if err != nil {
		log.Error("extraction setup", "err", err)
		os.Exit(2)
	}
	defer stopExt()

	a := handler.New(handler.Options{
		Repo:            repo.NewPostgres(pool),
		Live:            src,
		Lag:             lag,
		HideDemo:        !cfg.DemoAnalytics,
		LatencyMaxRange: cfg.LatencyMaxRange,
		Log:             log,
		DefaultRange:    cfg.DefaultRange,
		MaxRange:        cfg.MaxRange,
		OpenAPI:         api.OpenAPI,
		MethodRoutes:    routes,
		Protect:         protect,
		SkipTimeout:     skipTimeout,
		HTTPMetrics:     obs.NewHTTPMetrics(reg),
	})

	ops := health.Server(cfg.OpsAddr, func(c context.Context) error { return pool.Ping(c) },
		health.WithRoutes(obs.Route(reg)))
	go func() {
		log.Info("ops listener (metrics, health)", "addr", cfg.OpsAddr)
		if err := ops.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("ops listener", "err", err)
		}
	}()
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = ops.Shutdown(c)
	}()

	if !cfg.Serves() {
		// P1-1: the background role opens only the ops port (health and metrics) and runs its loops until stopped.
		log.Info("background role: no public listener", "loops", bg.names)
		<-ctx.Done()
		log.Info("shutdown complete")
		return
	}

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           a.Router(log, cfg.RequestTimeout),
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       5 * time.Second,
		// Must exceed the per-request budget so a timed-out handler can still
		// write its 504 envelope.
		WriteTimeout: cfg.RequestTimeout + 5*time.Second,
		IdleTimeout:  60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", cfg.HTTPAddr, "redis_enabled", cfg.RedisEnabled,
			"request_timeout", cfg.RequestTimeout.String())
		errCh <- srv.ListenAndServe()
	}()

	select {
	case <-ctx.Done():
		log.Info("shutdown signal")
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("http server", "err", err)
			os.Exit(1)
		}
	}

	// Stop accepting connections and drain in-flight requests.
	shCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shCtx); err != nil {
		log.Error("graceful shutdown", "err", err)
	}
	log.Info("shutdown complete")
}
