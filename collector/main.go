// collector receives page views and named actions from websites (Phase 14) and passes them to Kafka.
// It is the only StreamScale service that is open to the public without a sign-in.
package main

import (
	"context"
	"errors"
	"io"
	stdlog "log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/LumeshC/streamscale/collector/internal/collect"
	"github.com/LumeshC/streamscale/collector/internal/config"
	"github.com/LumeshC/streamscale/collector/internal/country"
	"github.com/LumeshC/streamscale/pkg/conn"
	"github.com/LumeshC/streamscale/pkg/health"
	"github.com/LumeshC/streamscale/pkg/logging"
	"github.com/LumeshC/streamscale/pkg/obs"
	"golang.org/x/net/netutil"
)

// closeWhen ends connections with a normal answer once draining is set. Shutdown alone closes the idle
// ones, and a visit that a proxy sends on one at that moment would be lost.
func closeWhen(draining *atomic.Bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if draining.Load() {
			w.Header().Set("Connection", "close")
		}
		next.ServeHTTP(w, r)
	})
}

func main() {
	log := logging.New("collector")
	if err := conn.Init(); err != nil { // TLS and login for Kafka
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

	reg := obs.NewRegistry("collector")
	metrics := collect.NewMetrics(reg)
	countries := country.Open(cfg.CountryDB, log)
	var source *country.Source
	if cfg.CountryURL != "" {
		source = country.NewSource(cfg.CountryURL)
	}
	go countries.Watch(ctx, 10*time.Second, source)

	kw := collect.NewWriter(cfg.Brokers, cfg.Topic)
	defer func() { _ = kw.Close() }()
	queue := collect.NewQueue(kw, cfg.QueueSize, cfg.MaxWait, metrics, log)
	collect.Watch(reg, queue.Len, func() float64 {
		if b := countries.Built(); !b.IsZero() {
			return float64(b.Unix())
		}
		return 0
	})

	h := collect.New(collect.Options{Country: countries.Of, Add: queue.Add, Metrics: metrics,
		TrustedProxies: cfg.TrustedProxies, AddressRPS: cfg.AddressRPS, AddressBurst: cfg.AddressBurst,
		SiteRPS: cfg.SiteRPS, SiteBurst: cfg.SiteBurst, SpikeVisits: cfg.SpikeVisits})
	var draining atomic.Bool
	srv := &http.Server{
		Handler:           closeWhen(&draining, h.Mux()),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          stdlog.New(io.Discard, "", 0), // its messages contain visitors' IP addresses
	}
	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		log.Error("listen", "err", err)
		os.Exit(1)
	}
	hsrv := health.Server(cfg.HealthAddr, nil, health.WithRoutes(obs.Route(reg)))

	queueCtx, stopQueue := context.WithCancel(context.Background())
	var sending sync.WaitGroup
	sending.Go(func() { queue.Run(queueCtx, 8*time.Second) })

	errCh := make(chan error, 2)
	go func() { errCh <- srv.Serve(netutil.LimitListener(ln, cfg.MaxConns)) }()
	go func() { errCh <- hsrv.ListenAndServe() }()
	log.Info("collector listening", "addr", cfg.ListenAddr, "topic", cfg.Topic, "address_rps", cfg.AddressRPS,
		"site_rps", cfg.SiteRPS, "trusted_proxies", len(cfg.TrustedProxies))

	failed := false
	select {
	case <-ctx.Done():
		log.Info("shutdown signal")
		draining.Store(true)
		select {
		case <-time.After(cfg.Drain):
		case <-errCh:
		}
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("server", "err", err)
			failed = true
		}
	}
	shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shCtx) // first: after this no visit is added any more
	stopQueue()
	sending.Wait()
	_ = hsrv.Shutdown(shCtx)
	log.Info("shutdown complete")
	if failed {
		os.Exit(1)
	}
}
