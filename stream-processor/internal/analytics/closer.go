package analytics

import (
	"context"
	"log/slog"
	"time"

	"github.com/LumeshC/streamscale/pkg/obs"
	"github.com/prometheus/client_golang/prometheus"
)

// Advancer computes finished windows from the stored events (store.Windows).
type Advancer interface {
	Advance(ctx context.Context) (stored int, caughtUp bool, err error)
}

// Closer calls the Advancer periodically. Every processor runs one; the database lets one of
// them work at a time, so totals do not depend on how many processors run or restart.
type Closer struct {
	adv      Advancer
	interval time.Duration
	log      *slog.Logger
	runs     *prometheus.CounterVec
	windows  prometheus.Counter
}

func NewCloser(adv Advancer, interval time.Duration, reg prometheus.Registerer, log *slog.Logger) *Closer {
	if interval <= 0 {
		interval = 2 * time.Second
	}
	c := &Closer{adv: adv, interval: interval, log: log,
		runs: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: obs.Namespace, Name: "window_runs_total",
			Help: "Runs that compute finished analytics windows, by outcome."}, []string{"outcome"}),
		windows: prometheus.NewCounter(prometheus.CounterOpts{Namespace: obs.Namespace, Name: "windows_stored_total",
			Help: "Analytics windows computed and stored (a window with late events counts again)."}),
	}
	reg.MustRegister(c.runs, c.windows)
	for _, o := range []string{"ok", "error"} {
		c.runs.WithLabelValues(o)
	}
	return c
}

// Run computes windows until ctx ends. Failures are logged when they start and retried.
func (c *Closer) Run(ctx context.Context) {
	failing := false
	for {
		caughtUp := true
		rctx, cancel := context.WithTimeout(ctx, time.Minute)
		n, done, err := c.adv.Advance(rctx)
		cancel()
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			c.runs.WithLabelValues("error").Inc()
			if !failing {
				c.log.Error("computing analytics windows failed; retrying", "err", err)
			}
			failing = true
		default:
			c.runs.WithLabelValues("ok").Inc()
			c.windows.Add(float64(n))
			if failing {
				c.log.Info("computing analytics windows recovered")
			}
			failing, caughtUp = false, done
		}
		if !caughtUp {
			continue
		}
		t := time.NewTimer(c.interval)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}
