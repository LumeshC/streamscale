// Package retention deletes raw events and their processing records after a number of days.
// Aggregated windows (metrics_windows) and failed events are never deleted.
package retention

import (
	"context"
	"log/slog"
	"time"

	"github.com/LumeshC/streamscale/pkg/obs"
	"github.com/prometheus/client_golang/prometheus"
)

// Session deletes expired rows while holding the retention lock.
type Session interface {
	DeleteEvents(ctx context.Context, before time.Time, limit int) (int64, error)
	DeleteStatuses(ctx context.Context, before time.Time, limit int) (int64, error)
	Close()
}

// Begin opens a session; ok is false when another processor is cleaning up.
type Begin func(ctx context.Context) (s Session, ok bool, err error)

type Config struct {
	Days       int           // keep this many days; 0 keeps everything
	Interval   time.Duration // time between runs
	StartDelay time.Duration // before the first run
	BatchSize  int           // rows per DELETE
	Pause      time.Duration // between batches, so event processing is not starved
	// BatchTimeout bounds one DELETE.
	BatchTimeout time.Duration
}

func (c Config) withDefaults() Config {
	if c.Interval <= 0 {
		c.Interval = time.Hour
	}
	if c.BatchSize <= 0 {
		c.BatchSize = 5000
	}
	if c.BatchTimeout <= 0 {
		c.BatchTimeout = time.Minute
	}
	return c
}

type Cleaner struct {
	cfg   Config
	begin Begin
	log   *slog.Logger
	now   func() time.Time

	runs    *prometheus.CounterVec
	deleted *prometheus.CounterVec
}

func New(cfg Config, begin Begin, reg prometheus.Registerer, log *slog.Logger) *Cleaner {
	c := &Cleaner{cfg: cfg.withDefaults(), begin: begin, log: log, now: time.Now,
		runs: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: obs.Namespace, Name: "event_retention_runs_total",
			Help: "Event retention runs, by outcome (ok, error, skipped: another processor holds the lock)."},
			[]string{"outcome"}),
		deleted: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: obs.Namespace, Name: "event_retention_deleted_total",
			Help: "Rows deleted by event retention, by kind (event, processing_status)."}, []string{"kind"}),
	}
	reg.MustRegister(c.runs, c.deleted)
	for _, o := range []string{"ok", "error", "skipped"} {
		c.runs.WithLabelValues(o)
	}
	for _, k := range []string{"event", "processing_status"} {
		c.deleted.WithLabelValues(k)
	}
	return c
}

// Run cleans up until ctx ends. It returns at once when retention is off.
func (c *Cleaner) Run(ctx context.Context) {
	if c.cfg.Days <= 0 {
		return
	}
	c.log.Info("event retention enabled", "days", c.cfg.Days, "interval", c.cfg.Interval.String())
	wait := c.cfg.StartDelay
	for sleep(ctx, wait) {
		_ = c.RunOnce(ctx) // logged and counted; the next run retries
		wait = c.cfg.Interval
	}
}

// RunOnce deletes everything that is expired now.
func (c *Cleaner) RunOnce(ctx context.Context) error {
	if c.cfg.Days <= 0 {
		return nil
	}
	start := c.now()
	before := start.Add(-time.Duration(c.cfg.Days) * 24 * time.Hour)
	var events, statuses int64
	err := func() error {
		s, ok, err := c.begin(ctx)
		if err != nil {
			return err
		}
		if !ok {
			c.runs.WithLabelValues("skipped").Inc()
			return nil
		}
		defer s.Close()
		if events, err = c.drain(ctx, "event", before, s.DeleteEvents); err != nil {
			return err
		}
		if statuses, err = c.drain(ctx, "processing_status", before, s.DeleteStatuses); err != nil {
			return err
		}
		c.runs.WithLabelValues("ok").Inc()
		return nil
	}()
	attrs := []any{"events", events, "processing_records", statuses, "before", before.UTC().Format(time.RFC3339),
		"took", c.now().Sub(start).Round(time.Millisecond).String()}
	switch {
	case err != nil && ctx.Err() != nil: // shutdown: what was deleted is committed
		c.log.Info("event retention interrupted", attrs...)
	case err != nil:
		c.runs.WithLabelValues("error").Inc()
		c.log.Error("event retention failed", append(attrs, "err", err)...)
	case events+statuses > 0:
		c.log.Info("event retention finished", attrs...)
	}
	return err
}

func (c *Cleaner) drain(ctx context.Context, kind string, before time.Time,
	del func(context.Context, time.Time, int) (int64, error)) (int64, error) {
	var total int64
	for {
		bctx, cancel := context.WithTimeout(ctx, c.cfg.BatchTimeout)
		n, err := del(bctx, before, c.cfg.BatchSize)
		cancel()
		if err != nil {
			return total, err
		}
		total += n
		c.deleted.WithLabelValues(kind).Add(float64(n))
		// A short batch can also mean rows changed while being deleted: only an empty one ends.
		if n == 0 {
			return total, nil
		}
		if !sleep(ctx, c.cfg.Pause) {
			return total, ctx.Err()
		}
	}
}

// sleep waits for d and reports whether ctx is still live.
func sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
