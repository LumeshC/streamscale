package extraction

// Phase 10.3: stale detection and refresh jobs.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// StaleSweeper is implemented by Postgres.
type StaleSweeper interface {
	SweepStale(ctx context.Context, after time.Duration, limit int,
		build func(PendingSource) Outgoing, publish func(context.Context, []Outgoing) error) (int, error)
	RecomputeStaleJobs(ctx context.Context, after time.Duration, limit int) (int, error)
}

// SweepStale re-dispatches sources whose Kafka message evidently never arrived: queued
// (dispatched) longer than `after` ago, or retry_scheduled with the retry due longer than
// `after` ago, with no live lease. The message is the same attempt with a deterministic
// message ID, so if the original is merely late the worker discards the duplicate (its claim
// only accepts attempt = attempts + 1 once). Publish happens before commit, as in the other
// sweeps. Each recovery is recorded as a stale_recovered event.
func (p *Postgres) SweepStale(ctx context.Context, after time.Duration, limit int,
	build func(PendingSource) Outgoing, publish func(context.Context, []Outgoing) error) (int, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `SELECT `+sourceColumns+`, `+jobCols("j.")+`
		FROM extraction_sources s JOIN extraction_jobs j ON j.job_id = s.job_id
		WHERE j.status <> 'deleting' AND s.lease_owner IS NULL
		  AND ((s.status = 'queued' AND s.dispatched_at < now() - make_interval(secs => $1))
		    OR (s.status = 'retry_scheduled' AND s.next_attempt_at < now() - make_interval(secs => $1)))
		ORDER BY s.updated_at LIMIT $2 FOR UPDATE OF s SKIP LOCKED`, after.Seconds(), limit)
	if err != nil {
		return 0, err
	}
	var stale []PendingSource
	for rows.Next() {
		ps, err := scanPending(rows)
		if err != nil {
			rows.Close()
			return 0, err
		}
		stale = append(stale, ps)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(stale) == 0 {
		return 0, err
	}
	msgs := make([]Outgoing, 0, len(stale))
	for _, ps := range stale {
		msgs = append(msgs, build(ps))
	}
	if err := publish(ctx, msgs); err != nil {
		return 0, fmt.Errorf("publish: %w", err)
	}
	for _, ps := range stale {
		if _, err := tx.Exec(ctx, `UPDATE extraction_sources SET status = 'queued', dispatched_at = now(),
			next_attempt_at = NULL, updated_at = now() WHERE source_id = $1`, ps.ID); err != nil {
			return 0, err
		}
		detail, _ := json.Marshal(map[string]any{"previous_status": ps.Status, "attempt": ps.Attempts + 1})
		if _, err := tx.Exec(ctx, `INSERT INTO extraction_events (kind, job_id, source_id, actor, detail)
			VALUES ('stale_recovered', $1, $2, 'sweeper', $3)`, ps.JobID, ps.ID, detail); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `SELECT extraction_recompute_job($1)`, ps.JobID); err != nil {
			return 0, err
		}
	}
	return len(stale), tx.Commit(ctx)
}

// RecomputeStaleJobs recomputes the status of non-terminal jobs nothing touched for `after`
// (a job whose sources all finished but whose status was never updated). Returns how many
// changed status.
func (p *Postgres) RecomputeStaleJobs(ctx context.Context, after time.Duration, limit int) (int, error) {
	rows, err := p.pool.Query(ctx, `SELECT job_id::text, status FROM extraction_jobs
		WHERE status IN ('queued', 'running') AND updated_at < now() - make_interval(secs => $1)
		ORDER BY updated_at LIMIT $2`, after.Seconds(), limit)
	if err != nil {
		return 0, err
	}
	type js struct{ id, status string }
	var jobs []js
	for rows.Next() {
		var j js
		if err := rows.Scan(&j.id, &j.status); err != nil {
			rows.Close()
			return 0, err
		}
		jobs = append(jobs, j)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	changed := 0
	for _, j := range jobs {
		var now string
		if err := p.pool.QueryRow(ctx, `SELECT extraction_recompute_job($1)`, j.id).Scan(&now); err != nil {
			return changed, err
		}
		if now != j.status {
			changed++
			detail, _ := json.Marshal(map[string]any{"from": j.status, "to": now})
			if _, err := p.pool.Exec(ctx, `INSERT INTO extraction_events (kind, job_id, actor, detail)
				VALUES ('stale_recovered', $1, 'sweeper', $2)`, j.id, detail); err != nil {
				return changed, err
			}
		}
	}
	return changed, nil
}

// StaleJob is a job that has not changed for longer than the stale threshold.
type StaleJob struct {
	JobID     string           `json:"job_id"`
	Owner     string           `json:"owner"`
	Status    string           `json:"status"`
	UpdatedAt time.Time        `json:"updated_at"`
	Sources   map[string]int64 `json:"sources"` // by status
}

// ReliabilityEvent is an extraction_events row.
type ReliabilityEvent struct {
	ID        int64           `json:"id"`
	Kind      string          `json:"kind"`
	JobID     *string         `json:"job_id"`
	SourceID  *string         `json:"source_id"`
	Actor     string          `json:"actor"`
	Detail    json.RawMessage `json:"detail"`
	CreatedAt time.Time       `json:"created_at"`
}

// StaleReport lists stale jobs (what the sweeper could not fix) and recent recoveries.
func (p *Postgres) StaleReport(ctx context.Context, after time.Duration, limit int) ([]StaleJob, []ReliabilityEvent, error) {
	rows, err := p.pool.Query(ctx, `SELECT j.job_id::text, j.owner, j.status, j.updated_at,
			coalesce((SELECT jsonb_object_agg(status, n) FROM (SELECT status, count(*) AS n FROM extraction_sources
			          WHERE job_id = j.job_id GROUP BY status) c), '{}'::jsonb)
		FROM extraction_jobs j
		WHERE j.status IN ('queued', 'running') AND j.updated_at < now() - make_interval(secs => $1)
		ORDER BY j.updated_at LIMIT $2`, after.Seconds(), limit)
	if err != nil {
		return nil, nil, err
	}
	jobs := []StaleJob{}
	for rows.Next() {
		var j StaleJob
		var counts []byte
		if err := rows.Scan(&j.JobID, &j.Owner, &j.Status, &j.UpdatedAt, &counts); err != nil {
			rows.Close()
			return nil, nil, err
		}
		_ = json.Unmarshal(counts, &j.Sources)
		jobs = append(jobs, j)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	ev, err := p.RecentEvents(ctx, 50)
	return jobs, ev, err
}

// RecentEvents returns the newest reliability events.
func (p *Postgres) RecentEvents(ctx context.Context, limit int) ([]ReliabilityEvent, error) {
	rows, err := p.pool.Query(ctx, `SELECT id, kind, job_id::text, source_id::text, actor, detail, created_at
		FROM extraction_events ORDER BY id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ReliabilityEvent, error) {
		var e ReliabilityEvent
		err := r.Scan(&e.ID, &e.Kind, &e.JobID, &e.SourceID, &e.Actor, &e.Detail, &e.CreatedAt)
		return e, err
	})
}

// SetRefreshOf records which job a refresh job refreshes.
func (p *Postgres) SetRefreshOf(ctx context.Context, jobID, of string) error {
	_, err := p.pool.Exec(ctx, `UPDATE extraction_jobs SET refresh_of = $2 WHERE job_id = $1`, jobID, of)
	return err
}

// JobURLs returns a job's submitted URLs in order (for refresh).
func (p *Postgres) JobURLs(ctx context.Context, owner, jobID string) (*Job, []string, error) {
	job, err := scanJob(p.pool.QueryRow(ctx, `SELECT `+jobColumns+` FROM extraction_jobs
		WHERE job_id = $1 AND owner = $2 AND status <> 'deleting' AND purpose = 'user'`, jobID, owner))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}
	rows, err := p.pool.Query(ctx, `SELECT submitted_url FROM extraction_sources WHERE job_id = $1 ORDER BY position`, jobID)
	if err != nil {
		return nil, nil, err
	}
	urls, err := pgx.CollectRows(rows, pgx.RowTo[string])
	return job, urls, err
}
