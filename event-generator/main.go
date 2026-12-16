package main

import (
	"context"
	"errors"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/LumeshC/streamscale/event-generator/internal/config"
	"github.com/LumeshC/streamscale/event-generator/internal/generate"
	"github.com/LumeshC/streamscale/event-generator/internal/produce"
	"github.com/LumeshC/streamscale/pkg/conn"
	"github.com/LumeshC/streamscale/pkg/health"
	"github.com/LumeshC/streamscale/pkg/ktopic"
	"github.com/LumeshC/streamscale/pkg/logging"
	"github.com/LumeshC/streamscale/pkg/obs"
	"github.com/prometheus/client_golang/prometheus"
)

func main() {
	log := logging.New("event-generator")
	if err := conn.Init(); err != nil { // Phase 12.1: TLS and login for Kafka and Redis
		log.Error("connection settings", "err", err)
		os.Exit(2)
	}
	cfg, err := config.Parse()
	if err != nil {
		log.Error("config", "err", err)
		os.Exit(2)
	}
	if cfg.Seed == 0 {
		cfg.Seed = time.Now().UnixNano()
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := ktopic.Ensure(ctx, cfg.Brokers, cfg.Topic, cfg.Partitions, log); err != nil {
		log.Error("kafka topic", "err", err)
		os.Exit(1)
	}

	producer := produce.New(cfg.Brokers, cfg.Topic, log)
	defer func() {
		if err := producer.Close(); err != nil {
			log.Error("close producer", "err", err)
		}
	}()

	gen := generate.New(cfg.Seed, cfg.UserPool)
	// Phase 11.3: tracing; set OTEL_SAMPLE_RATIO (about 0.01) to trace a sample of events.
	stopTracing, err := obs.SetupTracing(ctx, "event-generator", obs.TraceConfigFromEnv())
	if err != nil {
		log.Error("tracing", "err", err)
		os.Exit(2)
	}
	defer func() { _ = stopTracing(context.Background()) }()

	// Phase 11: Prometheus metrics on the health listener (/metrics).
	reg := obs.NewRegistry("event-generator")
	generated := prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: obs.Namespace,
		Name: "events_generated_total", Help: "Events produced to Kafka, by type."}, []string{"event_type"})
	produceErrors := prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: obs.Namespace,
		Name: "kafka_produce_errors_total", Help: "Failed Kafka produce calls, by topic."}, []string{"topic"})
	produceSeconds := prometheus.NewHistogram(prometheus.HistogramOpts{Namespace: obs.Namespace,
		Name: "kafka_produce_seconds", Help: "Kafka produce call duration.", Buckets: obs.FastBuckets})
	reg.MustRegister(generated, produceErrors, produceSeconds)
	ready := func(context.Context) error { return nil }
	srv := health.Server(cfg.HTTPAddr, ready, health.WithRoutes(obs.Route(reg)))
	go func() {
		log.Info("health server", "addr", cfg.HTTPAddr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("health server", "err", err)
		}
	}()

	log.Info("producing events",
		"brokers", cfg.Brokers,
		"topic", cfg.Topic,
		"rate", cfg.Rate,
		"count", cfg.Count,
		"seed", cfg.Seed,
	)

	interval := time.Second / time.Duration(cfg.Rate)
	if interval < time.Millisecond {
		interval = time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	produced := 0
	for {
		select {
		case <-ctx.Done():
			shutdown(srv)
			log.Info("shutdown", "produced", produced)
			return
		case <-ticker.C:
			e := gen.Next()
			t0 := time.Now()
			pctx, span := obs.Tracer().Start(ctx, "events produce", trace.WithSpanKind(trace.SpanKindProducer),
				trace.WithAttributes(attribute.String("event.type", string(e.EventType))))
			err := producer.Write(pctx, e)
			span.End()
			produceSeconds.Observe(time.Since(t0).Seconds())
			if err != nil {
				produceErrors.WithLabelValues(cfg.Topic).Inc()
				if ctx.Err() != nil {
					shutdown(srv)
					log.Info("shutdown", "produced", produced)
					return
				}
				log.Error("produce failed", "err", err, "event_id", e.EventID)
				continue
			}
			produced++
			generated.WithLabelValues(string(e.EventType)).Inc()
			if produced%1000 == 0 {
				log.Info("produce progress", "produced", produced, "event_type", e.EventType)
			}
			if cfg.Count > 0 && produced >= cfg.Count {
				shutdown(srv)
				log.Info("count reached", "produced", produced)
				return
			}
		}
	}
}

func shutdown(srv *http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}
