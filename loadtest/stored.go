package main

import (
	"context"
	"flag"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

type storedResult struct {
	Test        string  `json:"test"`
	Run         string  `json:"run"`
	Expected    int64   `json:"expected_unique"`
	Stored      int64   `json:"stored"`
	DeadLetters int64   `json:"dead_letters"`
	Complete    bool    `json:"complete"`
	CompleteSec float64 `json:"send_start_to_last_stored_s"`
	StoreRate   float64 `json:"stored_per_s"`
	Latency     Dist    `json:"event_to_stored_latency"`
}

func connect(ctx context.Context) (*pgx.Conn, error) {
	dsn := env("DATABASE_URL", "")
	if dsn == "" {
		return nil, fmt.Errorf("DATABASE_URL is not set")
	}
	return pgx.Connect(ctx, dsn)
}

// runStored waits until every unique event of a run is stored, then reports how long that took and
// the per-event latency (stored time minus event time, on-time events only).
func runStored(args []string) (any, error) {
	fs := flag.NewFlagSet("stored", flag.ExitOnError)
	run := fs.String("run", "", "run ID (required)")
	users := fs.Int("users", 200, "users in the run (as sent)")
	expect := fs.Int64("expect", 0, "unique events expected")
	since := fs.String("since", "", "when sending started (RFC 3339)")
	timeout := fs.Duration("timeout", 10*time.Minute, "give up after")
	_ = fs.Parse(args)
	start, err := time.Parse(time.RFC3339Nano, *since)
	if err != nil || *run == "" {
		return nil, fmt.Errorf("-run and -since are required")
	}
	ctx := context.Background()
	db, err := connect(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close(ctx)
	ids := runUsers(*run, *users)

	res := storedResult{Test: "stored", Run: *run, Expected: *expect}
	deadline := time.Now().Add(*timeout)
	for {
		// A run's events are found by user: the (user_id, ts) index keeps this cheap on a big table.
		err := db.QueryRow(ctx, `SELECT count(*) FROM events WHERE user_id = ANY($1::uuid[]) AND ts >= $2::timestamptz - interval '1 hour'`,
			ids, start).Scan(&res.Stored)
		if err != nil {
			return nil, err
		}
		if res.Stored >= *expect || time.Now().After(deadline) {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	var first, last time.Time
	var secs []float64
	err = db.QueryRow(ctx, `
		SELECT min(ingested_at), max(ingested_at),
		       percentile_cont(ARRAY[0.5, 0.95, 0.99, 1.0]) WITHIN GROUP (ORDER BY extract(epoch FROM ingested_at - ts))
		                FILTER (WHERE metadata->>'loadtest_late' IS NULL)
		FROM events WHERE user_id = ANY($1::uuid[]) AND ts >= $2::timestamptz - interval '1 hour'`, ids, start).Scan(&first, &last, &secs)
	if err != nil {
		return nil, err
	}
	if err := db.QueryRow(ctx, `SELECT count(*) FROM dead_letters WHERE topic LIKE 'events%' AND position($1 IN convert_from(payload, 'UTF8')) > 0`,
		*run).Scan(&res.DeadLetters); err != nil {
		return nil, err
	}
	res.Complete = res.Stored == *expect
	res.CompleteSec = round(last.Sub(start).Seconds())
	if d := last.Sub(first).Seconds(); d > 0 {
		res.StoreRate = round(float64(res.Stored) / d)
	}
	if len(secs) == 4 {
		ms := func(s float64) float64 { return round(s * 1000) }
		res.Latency = Dist{N: int(res.Stored), P50: ms(secs[0]), P95: ms(secs[1]), P99: ms(secs[2]), Max: ms(secs[3])}
	}
	if !res.Complete {
		return res, fmt.Errorf("stored %d of %d events", res.Stored, *expect)
	}
	return res, nil
}

type windowsResult struct {
	Test       string   `json:"test"`
	From       string   `json:"from"`
	To         string   `json:"to"`
	Spec       string   `json:"spec"`
	Minutes    int      `json:"minutes"`
	Events     int64    `json:"events_in_range"`
	InWindows  int64    `json:"events_in_windows"`
	Mismatches []string `json:"mismatched_minutes"`
	WaitedSec  float64  `json:"waited_for_close_s"`
}

// runWindows checks that each finished 1-minute window holds exactly the stored events of its
// minute (event count, purchases and revenue), once windows up to -to are closed.
func runWindows(args []string) (any, error) {
	fs := flag.NewFlagSet("windows", flag.ExitOnError)
	from := fs.String("from", "", "first minute (RFC 3339)")
	to := fs.String("to", "", "end, exclusive (RFC 3339)")
	timeout := fs.Duration("timeout", 5*time.Minute, "wait this long for the windows to close")
	lateness := fs.Duration("lateness", 30*time.Second, "the processor's allowed lateness (ANALYTICS_ALLOWED_LATENESS_MS)")
	_ = fs.Parse(args)
	f, err1 := time.Parse(time.RFC3339Nano, *from)
	t, err2 := time.Parse(time.RFC3339Nano, *to)
	if err1 != nil || err2 != nil {
		return nil, fmt.Errorf("-from and -to are required")
	}
	f, t = f.Truncate(time.Minute), t.Truncate(time.Minute).Add(time.Minute)
	ctx := context.Background()
	db, err := connect(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close(ctx)

	res := windowsResult{Test: "windows", From: f.Format(time.RFC3339), To: t.Format(time.RFC3339), Minutes: int(t.Sub(f) / time.Minute)}
	t0 := time.Now()
	for {
		var closed time.Time
		if err := db.QueryRow(ctx, `SELECT closed_until FROM analytics_window_state`).Scan(&closed); err != nil {
			return nil, err
		}
		if !closed.Before(t.Add(*lateness)) { // a window is final once its end plus the lateness has passed
			break
		}
		if time.Since(t0) > *timeout {
			return res, fmt.Errorf("windows closed only until %s", closed.Format(time.RFC3339))
		}
		time.Sleep(2 * time.Second)
	}
	res.WaitedSec = round(time.Since(t0).Seconds())
	// After the wait: a new database has no windows before.
	if err := db.QueryRow(ctx, `SELECT spec_name FROM metrics_windows WHERE window_kind = 'tumbling' AND window_size_ms = 60000 LIMIT 1`).Scan(&res.Spec); err != nil {
		return nil, fmt.Errorf("no 1-minute tumbling window spec: %w", err)
	}
	rows, err := db.Query(ctx, `
		WITH m AS (SELECT generate_series($1::timestamptz, $2::timestamptz - interval '1 minute', interval '1 minute') AS s),
		e AS (SELECT date_trunc('minute', ts) AS s, count(*) AS n,
		             count(*) FILTER (WHERE event_type = 'PURCHASE') AS p,
		             COALESCE(sum(amount) FILTER (WHERE event_type = 'PURCHASE'), 0) AS rev
		      FROM events WHERE ts >= $1 AND ts < $2 GROUP BY 1),
		w AS (SELECT window_start AS s, sum(event_count) AS n, sum(purchase_count) AS p, sum(revenue) AS rev
		      FROM metrics_windows WHERE spec_name = $3 AND window_start >= $1 AND window_start < $2 GROUP BY 1)
		SELECT m.s, COALESCE(e.n, 0), COALESCE(w.n, 0), COALESCE(e.p, 0), COALESCE(w.p, 0),
		       COALESCE(e.rev, 0)::text, COALESCE(w.rev, 0)::text, COALESCE(e.rev, 0) = COALESCE(w.rev, 0)
		FROM m LEFT JOIN e USING (s) LEFT JOIN w USING (s) ORDER BY 1`, f, t, res.Spec)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var s time.Time
		var en, wn, ep, wp int64
		var erev, wrev string
		var revEqual bool
		if err := rows.Scan(&s, &en, &wn, &ep, &wp, &erev, &wrev, &revEqual); err != nil {
			return nil, err
		}
		res.Events += en
		res.InWindows += wn
		if en != wn || ep != wp || !revEqual {
			res.Mismatches = append(res.Mismatches, fmt.Sprintf("%s events %d/%d purchases %d/%d revenue %s/%s",
				s.UTC().Format("15:04"), en, wn, ep, wp, erev, wrev))
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(res.Mismatches) > 0 {
		return res, fmt.Errorf("%d minutes differ", len(res.Mismatches))
	}
	return res, nil
}
