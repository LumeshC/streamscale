package sites

import (
	"context"
	"log/slog"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/extraction"
	"github.com/LumeshC/streamscale/pkg/netguard"
)

// Dispatcher publishes the pages of a committed batch (extraction.Service).
type Dispatcher interface {
	Dispatch(ctx context.Context, job extraction.Job, sources []extraction.Source)
}

// Runner moves running reports on. Every API process runs one; a report's row lock keeps two of
// them from working on the same report.
type Runner struct {
	Store    *Postgres
	Dispatch Dispatcher
	Policy   netguard.Policy
	Interval time.Duration
	Measured int // pages per report that are measured in a browser (Phase 15.1); 0: none
	Log      *slog.Logger
	Metrics  *Metrics
}

// Run works until ctx ends.
func (r *Runner) Run(ctx context.Context) {
	t := time.NewTicker(r.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.once(ctx)
		}
	}
}

// once advances every report that has something to do. A failing report is logged and tried again
// on the next round; it does not hold up the others, and its deadline still ends it.
func (r *Runner) once(ctx context.Context) {
	dctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	ids, err := r.Store.Due(dctx)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			r.Metrics.step(err)
			r.Log.Warn("site reports: lookup failed", "err", err)
		}
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		r.advance(ctx, id)
	}
}

func (r *Runner) advance(ctx context.Context, id string) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	st, err := r.Store.Advance(ctx, r.Policy, id, r.Measured, time.Now().UTC())
	r.Metrics.step(err)
	if err != nil {
		r.Log.Warn("site report: step failed; it is repeated", "report_id", id, "err", err)
		return
	}
	if st.Batch != nil {
		r.Dispatch.Dispatch(ctx, st.Batch.Job, st.Batch.Sources)
		r.Log.Info("site report: batch created", "report_id", id, "job_id", st.Batch.Job.ID, "pages", len(st.Batch.Sources))
	}
	if st.End != "" {
		r.Metrics.ended(st.End)
		r.Metrics.took(st.Took)
		r.Metrics.reportEnded(st.End, st.Pages, st.Took)
		r.Log.Info("site report ended", "report_id", id, "reason", st.End)
	}
}
