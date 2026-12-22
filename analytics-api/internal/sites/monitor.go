package sites

// Phase 15.2: watches websites: checks, outages, uptime, and the weekly report.

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/LumeshC/streamscale/pkg/netguard"
)

const (
	checksAtOnce  = 64
	keptChecks    = 35 * 24 * time.Hour
	keptOutages   = 400 * 24 * time.Hour // 13 months, also of weekly summaries
	missedChecks  = 3                    // more in a row are a gap
	stepsPerRound = 20
)

// Monitor runs the checks. Every API process runs one; each check is claimed by one of them.
type Monitor struct {
	Store    *Postgres
	Prober   *Prober
	Policy   netguard.Policy
	Every    time.Duration // between two checks of a website
	Tick     time.Duration // between two looks for due checks (default 5 s)
	Pages    int           // page limit of a website's first weekly report
	Timeout  time.Duration // of a weekly report
	Log      *slog.Logger
	Metrics  *Metrics
	now      func() time.Time
	cleanups time.Time
	sweeps   time.Time
}

func (m *Monitor) time() time.Time {
	if m.now != nil {
		return m.now().UTC()
	}
	return time.Now().UTC()
}

// Run works until ctx ends. Checks that are running then are dropped: a gap, not an outage.
func (m *Monitor) Run(ctx context.Context) {
	if m.Tick <= 0 {
		m.Tick = 5 * time.Second
	}
	slots := make(chan struct{}, checksAtOnce)
	var wg sync.WaitGroup
	defer wg.Wait()
	t := time.NewTicker(m.Tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if now := m.time(); now.Sub(m.sweeps) >= time.Minute { // P0-2
			n, err := m.Store.StopUnverified(ctx, now)
			m.failed(ctx, "stop checks of unverified websites", err)
			if n > 0 {
				m.Log.Info("regular checks switched off: websites not verified in time", "websites", n)
			}
			m.sweeps = now
		}
		m.failed(ctx, "claim checks", m.claim(ctx, slots, &wg))
		m.failed(ctx, "weekly reports", m.weekly(ctx))
		m.overdue(ctx)
		if now := m.time(); now.Sub(m.cleanups) > time.Hour {
			m.failed(ctx, "delete old checks", m.Store.deleteOldChecks(ctx, now))
			m.cleanups = now
		}
	}
}

func (m *Monitor) failed(ctx context.Context, what string, err error) {
	if err != nil && ctx.Err() == nil {
		m.Metrics.checkError()
		m.Log.Warn("website checks: step failed; it is repeated", "step", what, "err", err)
	}
}

func (m *Monitor) overdue(ctx context.Context) {
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	n, err := m.Store.overdueChecks(c, m.time().Add(-missedChecks*m.Every))
	if err != nil {
		m.failed(ctx, "count overdue checks", err)
		return
	}
	m.Metrics.overdue(n)
}

// claim starts the checks that are due, as many as there are free slots.
func (m *Monitor) claim(ctx context.Context, slots chan struct{}, wg *sync.WaitGroup) error {
	free := cap(slots) - len(slots)
	if free == 0 {
		return nil
	}
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	due, err := m.Store.claimChecks(c, m.time(), m.Every, free)
	if err != nil {
		return err
	}
	for _, d := range due {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			at := m.time()
			r := m.Prober.Check(ctx, d.url, d.text)
			if ctx.Err() != nil {
				return
			}
			c, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			m.failed(ctx, "save check", m.Store.saveCheck(c, d.site, at, r, missedChecks*m.Every))
			m.Metrics.checked(r.Result)
			m.Metrics.checkEnded(m.time().Sub(d.due), m.Every)
		})
	}
	return nil
}
