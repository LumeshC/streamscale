package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/LumeshC/streamscale/migrations"
	"github.com/LumeshC/streamscale/pkg/analytics"
	"github.com/LumeshC/streamscale/pkg/conn"
	"github.com/LumeshC/streamscale/pkg/dbroles"
	"github.com/LumeshC/streamscale/pkg/health"
	"github.com/LumeshC/streamscale/pkg/ktopic"
	"github.com/LumeshC/streamscale/pkg/logging"
	"github.com/LumeshC/streamscale/pkg/obs"
	"github.com/LumeshC/streamscale/pkg/visit"
	procanalytics "github.com/LumeshC/streamscale/stream-processor/internal/analytics"
	"github.com/LumeshC/streamscale/stream-processor/internal/config"
	"github.com/LumeshC/streamscale/stream-processor/internal/consume"
	"github.com/LumeshC/streamscale/stream-processor/internal/dlq"
	"github.com/LumeshC/streamscale/stream-processor/internal/realtime"
	"github.com/LumeshC/streamscale/stream-processor/internal/retention"
	"github.com/LumeshC/streamscale/stream-processor/internal/retry"
	"github.com/LumeshC/streamscale/stream-processor/internal/store"
	"github.com/LumeshC/streamscale/stream-processor/internal/visits"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	log := logging.New("stream-processor")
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

	// Phase 11.3: tracing (exported only with OTEL_ENABLED=true).
	stopTracing, err := obs.SetupTracing(ctx, "stream-processor", obs.TraceConfigFromEnv())
	if err != nil {
		log.Error("tracing", "err", err)
		os.Exit(2)
	}
	defer func() { _ = stopTracing(context.Background()) }()

	// Phase 11: Prometheus metrics on the health listener (/metrics).
	reg := obs.NewRegistry("stream-processor")
	tracer := obs.NewQueryTracer(reg)

	pool, err := connectDB(ctx, cfg.DatabaseURL, tracer, log)
	if err != nil {
		log.Error("postgres", "err", err)
		os.Exit(1)
	}
	defer pool.Close()
	reg.MustRegister(obs.NewPoolCollector(pool, "main"))

	if err := setupSchema(ctx, pool, cfg, log); err != nil {
		log.Error("database setup", "err", err)
		os.Exit(1)
	}
	if cfg.MigrateOnly {
		return
	}

	topics := map[string]int{
		cfg.Topic:          cfg.Partitions,
		cfg.DLQTopic:       cfg.DLQPartitions,
		cfg.VisitsTopic:    visit.Partitions,
		cfg.VisitsDLQTopic: visit.Partitions,
	}
	if err := ktopic.EnsureMany(ctx, cfg.Brokers, topics, log); err != nil {
		log.Error("kafka topics", "err", err)
		os.Exit(1)
	}

	pg := store.New(pool)
	dlqPub := dlq.New(cfg.Brokers, cfg.DLQTopic, log)

	// Redis is optional at runtime: the client dials lazily and the tracker's
	// circuit breaker degrades to "durable path only" when Redis is down.
	var tracker *realtime.Tracker
	var rtSink consume.RealtimeSink
	healthOpts := []health.Option{health.WithRoutes(obs.Route(reg))}
	if cfg.RedisEnabled {
		tracker = realtime.NewTracker(realtime.NewClient(cfg.Redis), cfg.Redis, log)
		defer func() { _ = tracker.Close() }()
		rtSink = tracker
		pingCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		if err := tracker.Check(pingCtx); err != nil {
			log.Warn("redis not reachable at startup; continuing degraded", "addr", cfg.Redis.Addr, "err", err)
		} else {
			log.Info("redis connected", "addr", cfg.Redis.Addr, "pool_size", cfg.Redis.PoolSize)
		}
		cancel()
		healthOpts = append(healthOpts,
			health.WithInfo("redis", tracker.Check),
			health.WithRoutes(tracker.Routes),
		)
	}

	proc := consume.New(consume.Options{
		Brokers: cfg.Brokers,
		Topic:   cfg.Topic,
		GroupID: cfg.GroupID,
		Retry: retry.Config{
			MaxAttempts: cfg.MaxRetries,
			BaseDelay:   cfg.RetryBase,
			MaxDelay:    cfg.RetryMax,
		},
		Store:    pg,
		DLQ:      dlqPub,
		Realtime: rtSink,
		Log:      log,
		Metrics:  consume.NewMetrics(reg),
	})
	defer func() { _ = proc.Close() }()

	srv := health.Server(cfg.HTTPAddr, func(c context.Context) error {
		return pg.Ping(c)
	}, healthOpts...)
	go func() {
		log.Info("health server", "addr", cfg.HTTPAddr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("health server", "err", err)
		}
	}()

	// Deletes expired events (off unless EVENTS_RETENTION_DAYS is set).
	cleaner := retention.New(retention.Config{
		Days: cfg.EventsRetentionDays, Interval: cfg.EventsCleanupInterval,
		StartDelay: 30 * time.Second, Pause: 50 * time.Millisecond,
	}, func(c context.Context) (retention.Session, bool, error) {
		s, ok, err := pg.BeginRetention(c)
		if err != nil || !ok {
			return nil, false, err
		}
		return s, true, nil
	}, reg, log)
	// Finished windows are computed from the stored events (one processor at a time).
	closerDone := make(chan struct{})
	go func() {
		defer close(closerDone)
		if !cfg.AnalyticsEnabled {
			return
		}
		log.Info("analytics windows enabled", "allowed_lateness", cfg.AllowedLateness.String(),
			"specs", len(analytics.DefaultSpecs()))
		procanalytics.NewCloser(store.NewWindows(pg, analytics.DefaultSpecs(), cfg.AllowedLateness,
			time.Duration(cfg.EventsRetentionDays)*24*time.Hour), 0, reg, log).Run(ctx)
	}()
	cleanerDone := make(chan struct{})
	go func() {
		defer close(cleanerDone)
		cleaner.Run(ctx)
	}()

	// Phase 14: visits of websites. Apart from the events: neither waits for the other.
	visitMetrics := visits.NewMetrics(reg)
	visitStore := &visits.Store{Pool: pool, Days: cfg.VisitsDays, Months: cfg.VisitsMonths, PerDay: cfg.VisitsPerDay}
	visitReader := visits.NewReader(cfg.Brokers, cfg.VisitsTopic, cfg.VisitsGroupID)
	visitDLQ := dlq.New(cfg.Brokers, cfg.VisitsDLQTopic, log)
	var visitsDone sync.WaitGroup
	visitsDone.Go(func() {
		visits.NewConsumer(visitReader, visitStore, visitDLQ, visitMetrics, log).Run(ctx)
		_ = visitReader.Close()
		_ = visitDLQ.Close()
	})
	visitsDone.Go(func() {
		(&visits.Keeper{Store: visitStore, Metrics: visitMetrics, Log: log, Interval: 5 * time.Second,
			CleanupEvery: time.Hour}).Run(ctx)
	})

	errCh := make(chan error, 1)
	go func() {
		errCh <- proc.Run(ctx)
	}()

	select {
	case <-ctx.Done():
		log.Info("shutdown signal")
	case err := <-errCh:
		if err != nil && !errors.Is(err, context.Canceled) {
			log.Error("processor stopped", "err", err)
			shutdownHTTP(srv)
			os.Exit(1)
		}
	}

	shutdownHTTP(srv)
	stop()
	<-cleanerDone // both release their connections before the pool closes
	<-closerDone
	visitsDone.Wait()
	log.Info("shutdown complete")
}

// setupSchema applies the migrations and the services' roles (P0-3), or, when another step does that, waits until the
// schema this binary needs is there.
func setupSchema(ctx context.Context, pool *pgxpool.Pool, cfg config.Config, log *slog.Logger) error {
	if !cfg.Migrate {
		err := migrations.WaitForSchema(ctx, pool, func() {
			log.Info("waiting for the database migrations")
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
		})
		if err == nil {
			log.Info("database schema ready")
		}
		return err
	}
	if err := migrations.Migrate(ctx, pool); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	log.Info("migrations applied")
	if len(cfg.RoleURLs) == 0 {
		return nil
	}
	var roles []dbroles.Role
	for _, p := range dbroles.Purposes {
		if u, ok := cfg.RoleURLs[p]; ok {
			ro, err := dbroles.FromURL(p, u)
			if err != nil {
				return err
			}
			roles = append(roles, ro)
		}
	}
	if err := dbroles.Apply(ctx, pool, roles); err != nil {
		return fmt.Errorf("database roles: %w", err)
	}
	names := make([]string, len(roles))
	for i, ro := range roles {
		names[i] = ro.User
	}
	log.Info("database roles applied", "roles", strings.Join(names, ","))
	return nil
}

func connectDB(ctx context.Context, url string, tracer *obs.QueryTracer, log *slog.Logger) (*pgxpool.Pool, error) {
	pcfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, err
	}
	if !strings.Contains(url, "pool_max_conns") {
		pcfg.MaxConns = max(pcfg.MaxConns, 8) // events, windows, retention, visits, their totals, health
	}
	obs.InstrumentPool(pcfg, tracer)
	var last error
	for i := 0; i < 30; i++ {
		pool, err := pgxpool.NewWithConfig(ctx, pcfg)
		if err != nil {
			last = err
		} else if pingErr := pool.Ping(ctx); pingErr != nil {
			last = pingErr
			pool.Close()
		} else {
			log.Info("postgres connected")
			return pool, nil
		}
		log.Warn("waiting for postgres", "attempt", i+1, "err", last)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return nil, last
}

func shutdownHTTP(srv *http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}
