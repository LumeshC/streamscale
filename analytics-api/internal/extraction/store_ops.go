package extraction

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Phase 8 store operations: result summaries, retry, delete/purge, search.

// ErrNothingToRetry means no failed source was eligible.
var ErrNothingToRetry = errors.New("nothing to retry")

// ErrRetryLimit means every eligible source already used the maximum attempts.
var ErrRetryLimit = errors.New("retry limit reached")

// MaxAttemptsCap is the schema's upper bound for extraction_sources.max_attempts.
const MaxAttemptsCap = 10

// SourceSummary is one source of a job with its result fields (if any).
type SourceSummary struct {
	Source
	Title           *string
	TextExcerpt     *string
	TextLength      int64
	LinkCount       int
	WarningsCount   int
	ResultAttempt   *int
	ConnectorName   *string
	RawObjectKey    *string
	ResultObjectKey *string
	TextObjectKey   *string
	StructObjectKey *string
}

func (p *Postgres) ResultSummaries(ctx context.Context, owner, jobID string) ([]SourceSummary, error) {
	rows, err := p.pool.Query(ctx, `SELECT `+sourceColumns+`, `+sourceVersionColumns+`,
			r.title, left(r.text_excerpt, 500), COALESCE(r.text_length, 0), COALESCE(r.link_count, 0),
			COALESCE(jsonb_array_length(r.warnings), 0), r.attempt, r.connector_name,
			r.raw_object_key, r.result_object_key, r.text_object_key, r.structured_object_key
		FROM extraction_sources s
		JOIN extraction_jobs j ON j.job_id = s.job_id
		LEFT JOIN extraction_results r ON r.source_id = s.source_id
		WHERE s.job_id = $1 AND j.owner = $2 AND j.status <> 'deleting' AND j.purpose = 'user'
		ORDER BY s.position`, jobID, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SourceSummary
	for rows.Next() {
		var ss SourceSummary
		s := &ss.Source
		if err := rows.Scan(&s.ID, &s.JobID, &s.Position, &s.SubmittedURL, &s.NormalizedURL, &s.Status,
			&s.Attempts, &s.MaxAttempts, &s.SourceType, &s.ContentType, &s.FinalURL, &s.LastErrorCode,
			&s.LastErrorClass, &s.LastErrorMessage, &s.NextAttemptAt, &s.CompletedAt, &s.HasResult,
			&s.CreatedAt, &s.UpdatedAt, &s.DocumentID, &s.Version, &s.ChangeKind, &s.ReusedFrom, &s.JoinedSource,
			&ss.Title, &ss.TextExcerpt, &ss.TextLength, &ss.LinkCount, &ss.WarningsCount, &ss.ResultAttempt,
			&ss.ConnectorName, &ss.RawObjectKey, &ss.ResultObjectKey, &ss.TextObjectKey, &ss.StructObjectKey); err != nil {
			return nil, err
		}
		out = append(out, ss)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if out == nil {
		return nil, ErrNotFound
	}
	return out, nil
}

// Retry moves failed sources of a job back to pending_dispatch with
// extraAttempts more attempts (capped at MaxAttemptsCap) and COMMITS; the
// caller then publishes attempt n+1 and marks them queued. Publishing before
// the commit would race the worker: its claim would still see 'failed' (an
// UPDATE skips rows that do not match in its snapshot instead of waiting) and
// discard the message. If publishing fails, the sweeper re-dispatches.
func (p *Postgres) Retry(ctx context.Context, owner, jobID string, sourceIDs []string, extraAttempts int) (*Job, []Source, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	job, err := scanJob(tx.QueryRow(ctx, `SELECT `+jobColumns+` FROM extraction_jobs
		WHERE job_id = $1 AND owner = $2 AND status <> 'deleting' AND purpose = 'user' FOR UPDATE`, jobID, owner))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	q := `SELECT ` + sourceColumns + ` FROM extraction_sources s WHERE s.job_id = $1 AND s.status = 'failed'`
	args := []any{jobID}
	if len(sourceIDs) > 0 {
		q += ` AND s.source_id = ANY($2::uuid[])`
		args = append(args, sourceIDs)
	}
	rows, err := tx.Query(ctx, q+` ORDER BY s.position FOR UPDATE OF s`, args...)
	if err != nil {
		return nil, nil, err
	}
	var failed []Source
	for rows.Next() {
		src, err := scanSource(rows)
		if err != nil {
			rows.Close()
			return nil, nil, err
		}
		failed = append(failed, src)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if len(failed) == 0 {
		return nil, nil, ErrNothingToRetry
	}
	var retry []Source
	for _, src := range failed {
		if src.Attempts >= MaxAttemptsCap {
			continue
		}
		newMax := src.Attempts + extraAttempts
		if newMax > MaxAttemptsCap {
			newMax = MaxAttemptsCap
		}
		if _, err := tx.Exec(ctx, `UPDATE extraction_sources SET status = 'pending_dispatch', max_attempts = $2,
			next_attempt_at = NULL, completed_at = NULL, updated_at = now()
			WHERE source_id = $1`, src.ID, newMax); err != nil {
			return nil, nil, err
		}
		src.Status, src.MaxAttempts = "pending_dispatch", newMax
		retry = append(retry, src)
	}
	if len(retry) == 0 {
		return nil, nil, ErrRetryLimit
	}
	if _, err := tx.Exec(ctx, `SELECT extraction_recompute_job($1)`, jobID); err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	return job, retry, nil
}

// RequestDelete hides the job at once and cancels its sources. Purging rows and
// objects happens in the sweeper once no worker lease is live. Idempotent.
func (p *Postgres) RequestDelete(ctx context.Context, owner, jobID string, at time.Time) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var status string
	err = tx.QueryRow(ctx, `SELECT status FROM extraction_jobs WHERE job_id = $1 AND owner = $2 AND purpose = 'user' FOR UPDATE`,
		jobID, owner).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if status != "deleting" {
		if _, err := tx.Exec(ctx, `UPDATE extraction_jobs SET status = 'deleting', delete_requested_at = $2,
			updated_at = $2 WHERE job_id = $1`, jobID, at); err != nil {
			return err
		}
		// Keep lease columns: the purge waits for in-flight workers' leases to expire.
		if _, err := tx.Exec(ctx, `UPDATE extraction_sources SET status = 'cancelled', updated_at = $2
			WHERE job_id = $1 AND status <> 'cancelled'`, jobID, at); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// SweepDeleted purges jobs marked deleting once no source holds a live lease:
// stored objects, then rows (cascade), then objects again for late writes. Objects still
// referenced by another job's result (a reused or joined source shares them, Phase 10) are
// kept; they go when the last job referencing them is purged. Content-addressed objects
// (Phase 10.2, under ObjectsPrefix) are never deleted here: once no result references them
// the cleanup's garbage collection removes them through the object registry.
func (p *Postgres) SweepDeleted(ctx context.Context, limit int, deleteObjects ObjectDeleter) (int, error) {
	rows, err := p.pool.Query(ctx, `SELECT j.job_id::text FROM extraction_jobs j
		WHERE j.status = 'deleting'
		  AND NOT EXISTS (SELECT 1 FROM extraction_sources s
		                  WHERE s.job_id = j.job_id AND s.lease_expires_at IS NOT NULL AND s.lease_expires_at > now())
		ORDER BY j.delete_requested_at LIMIT $1`, limit)
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	purged := 0
	for _, id := range ids {
		prefix := "extraction/v1/" + id + "/"
		if deleteObjects != nil {
			own, shared, err := p.objectRefs(ctx, id, prefix)
			if err != nil {
				return purged, err
			}
			if err := deleteObjects(ctx, prefix, own, shared); err != nil {
				return purged, fmt.Errorf("delete objects %s: %w", id, err)
			}
			if _, err := p.pool.Exec(ctx, `DELETE FROM extraction_jobs WHERE job_id = $1 AND status = 'deleting'`, id); err != nil {
				return purged, err
			}
			// Second pass for late writes, still keeping what other jobs reference.
			_, shared, err = p.objectRefs(ctx, id, prefix)
			if err != nil {
				return purged, err
			}
			if err := deleteObjects(ctx, prefix, nil, shared); err != nil {
				return purged, fmt.Errorf("delete objects (second pass) %s: %w", id, err)
			}
		} else if _, err := p.pool.Exec(ctx, `DELETE FROM extraction_jobs WHERE job_id = $1 AND status = 'deleting'`, id); err != nil {
			return purged, err
		}
		purged++
	}
	return purged, nil
}

// objectRefs returns the object keys this job's results reference (in any prefix) and the
// keys (this job's or under its prefix) that results of other jobs still reference.
func (p *Postgres) objectRefs(ctx context.Context, jobID, prefix string) (own []string, shared map[string]bool, err error) {
	rows, err := p.pool.Query(ctx, `SELECT DISTINCT k FROM extraction_results r,
			unnest(ARRAY[r.raw_object_key, r.result_object_key, r.text_object_key, r.structured_object_key]) AS k
		WHERE r.job_id = $1 AND k IS NOT NULL`, jobID)
	if err != nil {
		return nil, nil, err
	}
	all, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, nil, err
	}
	for _, k := range all {
		if !strings.HasPrefix(k, ObjectsPrefix) {
			own = append(own, k)
		}
	}
	rows, err = p.pool.Query(ctx, `SELECT DISTINCT k FROM extraction_results r,
			unnest(ARRAY[r.raw_object_key, r.result_object_key, r.text_object_key, r.structured_object_key]) AS k
		WHERE r.job_id <> $1 AND k IS NOT NULL AND (k = ANY($2::text[]) OR left(k, length($3)) = $3)`,
		jobID, own, prefix)
	if err != nil {
		return nil, nil, err
	}
	keep, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, nil, err
	}
	shared = make(map[string]bool, len(keep))
	for _, k := range keep {
		shared[k] = true
	}
	return own, shared, nil
}

// SweepFollowers recovers sources waiting for another extraction (Phase 10): if the leader
// already finished (the follower was created just after the leader's completion step), the
// follower is completed from it; if the leader is gone or its job is being deleted, the
// follower is released to fetch on its own (the pending-dispatch sweep sends it).
func (p *Postgres) SweepFollowers(ctx context.Context, grace time.Duration) ([]FollowerDone, int, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `SELECT DISTINCT f.joined_source_id::text FROM extraction_sources f
		JOIN extraction_sources l ON l.source_id = f.joined_source_id
		WHERE f.status = 'waiting' AND l.status IN ('succeeded', 'failed')
		  AND f.updated_at < now() - make_interval(secs => $1)`, grace.Seconds())
	if err != nil {
		return nil, 0, err
	}
	leaders, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, 0, err
	}
	var done []FollowerDone
	for _, l := range leaders {
		rows, err := tx.Query(ctx, `SELECT c.follower_id::text, c.follower_job::text, c.follower_status = 'succeeded',
				j.ai_options IS NOT NULL
			FROM extraction_complete_followers($1) c JOIN extraction_jobs j ON j.job_id = c.follower_job`, l)
		if err != nil {
			return nil, 0, err
		}
		got, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (FollowerDone, error) {
			var f FollowerDone
			return f, r.Scan(&f.SourceID, &f.JobID, &f.Succeeded, &f.JobHasAI)
		})
		if err != nil {
			return nil, 0, err
		}
		done = append(done, got...)
	}
	tag, err := tx.Exec(ctx, `UPDATE extraction_sources f
		   SET status = 'pending_dispatch', joined_source_id = NULL,
		       updated_at = now() - make_interval(secs => $1 * 2)
		  FROM extraction_jobs fj
		 WHERE f.status = 'waiting' AND fj.job_id = f.job_id AND fj.status <> 'deleting'
		   AND f.updated_at < now() - make_interval(secs => $1)
		   AND NOT EXISTS (SELECT 1 FROM extraction_sources l JOIN extraction_jobs lj ON lj.job_id = l.job_id
		                   WHERE l.source_id = f.joined_source_id AND lj.status <> 'deleting'
		                     AND l.status IN ('pending_dispatch', 'queued', 'running', 'retry_scheduled'))`,
		grace.Seconds())
	if err != nil {
		return nil, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	return done, int(tag.RowsAffected()), nil
}

// SearchQuery is a validated search request.
type SearchQuery struct {
	Text       string
	SourceType string
	JobID      string
	Limit      int
	Offset     int
}

// SearchHit is one matching source result.
type SearchHit struct {
	JobID      string
	SourceID   string
	URL        string
	Title      *string
	SourceType string
	Snippet    string
	Rank       float32
	Extracted  time.Time
}

// Search runs full-text search (not semantic) over the owner's results.
func (p *Postgres) Search(ctx context.Context, owner string, q SearchQuery) ([]SearchHit, error) {
	sql := `SELECT r.job_id::text, r.source_id::text, s.normalized_url, r.title, r.source_type,
			ts_headline('simple', COALESCE(r.search_text, ''), query,
				'StartSel=[[, StopSel=]], MaxWords=30, MinWords=12, MaxFragments=2, FragmentDelimiter=" … "'),
			ts_rank(r.search_tsv, query), r.extracted_at
		FROM extraction_results r
		JOIN extraction_jobs j ON j.job_id = r.job_id
		JOIN extraction_sources s ON s.source_id = r.source_id,
		     websearch_to_tsquery('simple', $2) AS query
		WHERE j.owner = $1 AND j.status <> 'deleting' AND j.purpose = 'user' AND r.search_tsv @@ query`
	args := []any{owner, q.Text}
	if q.SourceType != "" {
		args = append(args, q.SourceType)
		sql += fmt.Sprintf(` AND r.source_type = $%d`, len(args))
	}
	if q.JobID != "" {
		args = append(args, q.JobID)
		sql += fmt.Sprintf(` AND r.job_id = $%d`, len(args))
	}
	sql += fmt.Sprintf(` ORDER BY 7 DESC, r.source_id LIMIT %d OFFSET %d`, q.Limit, q.Offset)
	rows, err := p.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SearchHit
	for rows.Next() {
		var h SearchHit
		if err := rows.Scan(&h.JobID, &h.SourceID, &h.URL, &h.Title, &h.SourceType, &h.Snippet, &h.Rank,
			&h.Extracted); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
