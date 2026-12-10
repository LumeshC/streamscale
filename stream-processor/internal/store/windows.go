package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/LumeshC/streamscale/pkg/analytics"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Windows computes finished analytics windows from the events table and stores them in
// metrics_windows. Any number of processors may call Advance: one works, the others skip.
type Windows struct {
	pool     *pgxpool.Pool
	specs    []analytics.Spec
	lateness time.Duration
	maxAge   time.Duration // oldest event time that still updates windows
}

const (
	// ingestOverlap re-reads events ingested shortly before the last run: ingested_at is the start
	// of the insert's transaction, which may commit after a run has read past it. It must exceed
	// the processor's write timeout (5 s).
	ingestOverlap = 15 * time.Second
	// maxStep bounds one transaction while catching up after a stop.
	maxStep = 5 * time.Minute
	// maxEventAge is the oldest event time that still updates windows (the API's longest range).
	maxEventAge = 7 * 24 * time.Hour
	// windowBatch is the number of windows computed per statement.
	windowBatch = 200
)

// NewWindows builds the computation. retention is how long raw events are kept (0 = forever): windows
// near that age are left alone, because some of their events may already be deleted.
func NewWindows(pg *Postgres, specs []analytics.Spec, lateness, retention time.Duration) *Windows {
	age := maxEventAge
	if retention > 0 {
		age = min(age, retention-time.Hour)
	}
	return &Windows{pool: pg.pool, specs: specs, lateness: max(lateness, 0), maxAge: age}
}

// Advance computes the windows that finished since the last call, and finished windows that
// received events since. It returns how many windows it stored and whether it has caught up; with
// another processor at work it reports caught up.
func (w *Windows) Advance(ctx context.Context) (stored int, caughtUp bool, err error) {
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("windows: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var from, now time.Time
	err = tx.QueryRow(ctx, `SELECT closed_until, now() FROM analytics_window_state FOR UPDATE SKIP LOCKED`).Scan(&from, &now)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, true, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("window state: %w", err)
	}
	if !now.After(from) {
		return 0, true, nil
	}
	if oldest := now.Add(-w.maxAge); from.Before(oldest) {
		from = oldest
	}
	to := now
	if limit := from.Add(maxStep); to.After(limit) {
		to = limit
	}

	// Seconds of event time touched by late events: their windows may be finished already.
	rows, err := tx.Query(ctx, `SELECT DISTINCT date_trunc('second', ts) FROM events
		WHERE ingested_at >= $1 AND ingested_at <= $2 AND ts < $3 AND ts >= $4`,
		from.Add(-ingestOverlap), to, from.Add(-w.lateness), now.Add(-w.maxAge))
	if err != nil {
		return 0, false, fmt.Errorf("late events: %w", err)
	}
	late, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil {
		return 0, false, fmt.Errorf("late events: %w", err)
	}

	for _, spec := range w.specs {
		starts := windowStarts(spec, w.lateness, from, to, late)
		for len(starts) > 0 {
			n := min(len(starts), windowBatch)
			closed, err := aggregate(ctx, tx, spec, starts[:n], now)
			if err != nil {
				return 0, false, err
			}
			for _, c := range closed {
				if err := upsertWindow(ctx, tx, c); err != nil {
					return 0, false, err
				}
			}
			stored += len(closed)
			starts = starts[n:]
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE analytics_window_state SET closed_until = $1`, to); err != nil {
		return 0, false, fmt.Errorf("window state: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("windows: %w", err)
	}
	return stored, !to.Before(now), nil
}

// windowStarts lists the windows of spec to compute, oldest first: those with
// from < end + lateness <= to, and those finished by from that contain a late second.
func windowStarts(spec analytics.Spec, lateness time.Duration, from, to time.Time, late []time.Time) []time.Time {
	slide := spec.Slide
	if spec.Kind != analytics.KindSliding || slide <= 0 {
		slide = spec.Size
	}
	set := map[int64]struct{}{}
	// Starts are aligned to the slide; the first is the aligned start after from-lateness-size.
	first := analytics.AssignTumbling(from.Add(-lateness-spec.Size), slide).End
	for s := first; !s.Add(spec.Size + lateness).After(to); s = s.Add(slide) {
		set[s.UnixNano()] = struct{}{}
	}
	for _, sec := range late {
		for _, iv := range analytics.AssignSliding(sec, spec.Size, slide) {
			if !iv.End.Add(lateness).After(from) {
				set[iv.Start.UnixNano()] = struct{}{}
			}
		}
	}
	out := make([]time.Time, 0, len(set))
	for ns := range set {
		out = append(out, time.Unix(0, ns).UTC())
	}
	slices.SortFunc(out, time.Time.Compare)
	return out
}

// aggregate computes the given windows in one statement (one snapshot). Empty windows are left out.
func aggregate(ctx context.Context, tx pgx.Tx, spec analytics.Spec, starts []time.Time, now time.Time) ([]analytics.ClosedWindow, error) {
	rows, err := tx.Query(ctx, `
		SELECT w.s, m.events, m.purchases, m.revenue::text, m.pay_ok, m.pay_failed, m.users, r.j, t.j
		FROM unnest($1::timestamptz[]) AS w(s)
		CROSS JOIN LATERAL (
			SELECT count(*) AS events,
			       count(*) FILTER (WHERE event_type = 'PURCHASE') AS purchases,
			       COALESCE(sum(amount) FILTER (WHERE event_type = 'PURCHASE'), 0)::numeric(20,2) AS revenue,
			       count(*) FILTER (WHERE event_type = 'PAYMENT_SUCCESS') AS pay_ok,
			       count(*) FILTER (WHERE event_type = 'PAYMENT_FAILURE') AS pay_failed,
			       count(DISTINCT user_id) AS users
			  FROM events WHERE ts >= w.s AND ts < w.s + $2::interval) m
		CROSS JOIN LATERAL (
			SELECT jsonb_object_agg(region, n) AS j FROM (SELECT region, count(*) AS n FROM events
			 WHERE ts >= w.s AND ts < w.s + $2::interval GROUP BY region) x) r
		CROSS JOIN LATERAL (
			SELECT jsonb_object_agg(event_type, n) AS j FROM (SELECT event_type, count(*) AS n FROM events
			 WHERE ts >= w.s AND ts < w.s + $2::interval GROUP BY event_type) x) t
		WHERE m.events > 0
		ORDER BY w.s`, starts, spec.Size)
	if err != nil {
		return nil, fmt.Errorf("aggregate %s: %w", spec.Name, err)
	}
	defer rows.Close()
	var out []analytics.ClosedWindow
	for rows.Next() {
		var start time.Time
		var m analytics.Metrics
		if err := rows.Scan(&start, &m.EventCount, &m.PurchaseCount, &m.Revenue, &m.PaymentSuccessCount,
			&m.PaymentFailureCount, &m.ActiveUsers, &m.ByRegion, &m.ByEventType); err != nil {
			return nil, fmt.Errorf("aggregate %s: %w", spec.Name, err)
		}
		iv := analytics.Interval{Start: start.UTC(), End: start.UTC().Add(spec.Size)}
		out = append(out, analytics.ClosedWindow{Spec: spec, Window: iv, Metrics: m, Rates: m.Rates(spec.Size), ClosedAt: now})
	}
	return out, rows.Err()
}

func upsertWindow(ctx context.Context, tx pgx.Tx, w analytics.ClosedWindow) error {
	byRegion, err := json.Marshal(w.Metrics.ByRegion)
	if err != nil {
		return fmt.Errorf("window regions: %w", err)
	}
	byType, err := json.Marshal(w.Metrics.ByEventType)
	if err != nil {
		return fmt.Errorf("window types: %w", err)
	}
	slide := w.Spec.Slide
	if slide <= 0 {
		slide = w.Spec.Size
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO metrics_windows (
			spec_name, window_kind, window_size_ms, window_slide_ms,
			window_start, window_end,
			event_count, purchase_count, revenue,
			payment_success_count, payment_failure_count, active_users,
			events_per_second, events_per_minute, purchases_per_minute,
			revenue_per_minute, payment_success_rate, payment_failure_rate,
			by_region, by_event_type, closed_at
		) VALUES (
			$1, $2, $3, $4,
			$5, $6,
			$7, $8, $9::numeric,
			$10, $11, $12,
			$13, $14, $15,
			$16::numeric, $17, $18,
			$19::jsonb, $20::jsonb, $21
		)
		ON CONFLICT (spec_name, window_start, window_end) DO UPDATE SET
			event_count = EXCLUDED.event_count,
			purchase_count = EXCLUDED.purchase_count,
			revenue = EXCLUDED.revenue,
			payment_success_count = EXCLUDED.payment_success_count,
			payment_failure_count = EXCLUDED.payment_failure_count,
			active_users = EXCLUDED.active_users,
			events_per_second = EXCLUDED.events_per_second,
			events_per_minute = EXCLUDED.events_per_minute,
			purchases_per_minute = EXCLUDED.purchases_per_minute,
			revenue_per_minute = EXCLUDED.revenue_per_minute,
			payment_success_rate = EXCLUDED.payment_success_rate,
			payment_failure_rate = EXCLUDED.payment_failure_rate,
			by_region = EXCLUDED.by_region,
			by_event_type = EXCLUDED.by_event_type,
			closed_at = EXCLUDED.closed_at
		-- Raw events may have been deleted since (event retention): a recount never lowers a total.
		WHERE EXCLUDED.event_count >= metrics_windows.event_count
	`,
		w.Spec.Name, string(w.Spec.Kind), w.Spec.Size.Milliseconds(), slide.Milliseconds(),
		w.Window.Start, w.Window.End,
		w.Metrics.EventCount, w.Metrics.PurchaseCount, nullDecimal(w.Metrics.Revenue),
		w.Metrics.PaymentSuccessCount, w.Metrics.PaymentFailureCount, w.Metrics.ActiveUsers,
		w.Rates.EventsPerSecond, w.Rates.EventsPerMinute, w.Rates.PurchasesPerMinute,
		nullDecimal(w.Rates.RevenuePerMinute), w.Rates.PaymentSuccessRate, w.Rates.PaymentFailureRate,
		byRegion, byType, w.ClosedAt,
	)
	if err != nil {
		return fmt.Errorf("upsert metrics_windows: %w", err)
	}
	return nil
}

func nullDecimal(s string) string {
	if s == "" {
		return "0"
	}
	return s
}

func (p *Postgres) CountWindows(ctx context.Context) (int64, error) {
	var n int64
	err := p.pool.QueryRow(ctx, `SELECT COUNT(*) FROM metrics_windows`).Scan(&n)
	return n, err
}
