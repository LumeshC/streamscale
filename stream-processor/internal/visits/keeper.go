package visits

import (
	"context"
	"log/slog"
	"time"

	"github.com/LumeshC/streamscale/pkg/obs"
	"github.com/prometheus/client_golang/prometheus"
)

// Metrics of the visits. No label names a website.
type Metrics struct {
	visits  *prometheus.CounterVec
	waiting prometheus.Gauge
	runs    *prometheus.CounterVec
	day     prometheus.Histogram
	deleted *prometheus.CounterVec
}

func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		visits: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: obs.Namespace, Name: "site_visits_total",
			Help: "Visits taken from Kafka, by what became of them."}, []string{"outcome"}),
		waiting: prometheus.NewGauge(prometheus.GaugeOpts{Namespace: obs.Namespace, Name: "site_visits_waiting",
			Help: "1 while visits wait in Kafka because they cannot be stored."}),
		runs: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: obs.Namespace, Name: "site_totals_runs_total",
			Help: "Runs that compute daily totals and delete old visits, by outcome."}, []string{"outcome"}),
		day: prometheus.NewHistogram(prometheus.HistogramOpts{Namespace: obs.Namespace, Name: "site_day_compute_seconds",
			Help: "Time to compute the totals of one website and day.", Buckets: obs.FastBuckets}),
		deleted: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: obs.Namespace, Name: "site_retention_deleted_total",
			Help: "Rows deleted because they were too old, by kind."}, []string{"kind"}),
	}
	for _, o := range []string{stored, duplicate, unknownKey, switchedOff, otherHost, tooLate, overLimit, malformed, failed} {
		m.visits.WithLabelValues(o)
	}
	for _, o := range []string{"ok", "error"} {
		m.runs.WithLabelValues(o)
	}
	for _, k := range []string{"visit", "total"} {
		m.deleted.WithLabelValues(k)
	}
	reg.MustRegister(m.visits, m.waiting, m.runs, m.day, m.deleted)
	return m
}

const (
	deleteBatch = 5000
	stepTimeout = 5 * time.Minute
)

// Keeper computes daily totals and deletes what is too old. Every processor runs one; the database
// lets one of them work at a time.
type Keeper struct {
	Store        *Store
	Metrics      *Metrics
	Log          *slog.Logger
	Interval     time.Duration // between looks for changed days
	CleanupEvery time.Duration

	cleaned time.Time
}

// Run works until ctx ends.
func (k *Keeper) Run(ctx context.Context) {
	failing := false
	for ctx.Err() == nil {
		err := k.RunOnce(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			k.Metrics.runs.WithLabelValues("error").Inc()
			if !failing {
				k.Log.Error("computing visit totals failed; retrying", "err", err)
			}
		default:
			k.Metrics.runs.WithLabelValues("ok").Inc()
			if failing {
				k.Log.Info("computing visit totals recovered")
			}
		}
		failing = err != nil
		pause(ctx, k.Interval)
	}
}

// RunOnce computes every day that is due and, now and then, cleans up.
func (k *Keeper) RunOnce(ctx context.Context) error {
	s, ok, err := k.Store.Begin(ctx)
	if err != nil || !ok {
		return err
	}
	defer s.Close()
	for {
		start := time.Now()
		sctx, cancel := context.WithTimeout(ctx, stepTimeout)
		ok, err := s.ComputeDay(sctx)
		cancel()
		if err != nil {
			return err
		}
		if !ok {
			break
		}
		k.Metrics.day.Observe(time.Since(start).Seconds())
	}
	if time.Since(k.cleaned) < k.CleanupEvery {
		return nil
	}
	var visits, totals int64
	for {
		sctx, cancel := context.WithTimeout(ctx, stepTimeout)
		n, err := s.DeleteVisits(sctx, deleteBatch)
		cancel()
		if err != nil {
			return err
		}
		if n == 0 {
			break
		}
		visits += n
		k.Metrics.deleted.WithLabelValues("visit").Add(float64(n))
		pause(ctx, 50*time.Millisecond) // the events pipeline uses the same database
	}
	if totals, err = s.DeleteTotals(ctx); err != nil {
		return err
	}
	k.Metrics.deleted.WithLabelValues("total").Add(float64(totals))
	if visits+totals > 0 {
		k.Log.Info("old visits deleted", "visits", visits, "daily_totals", totals)
	}
	k.cleaned = time.Now()
	return nil
}
