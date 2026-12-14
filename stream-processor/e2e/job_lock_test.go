package e2e_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Two workers finishing sources of the same job: each first writes a row that references the job
// (a KEY SHARE lock on the job row), then recomputes the job. With FOR UPDATE in
// extraction_recompute_job this deadlocked (Phase 12.4 load test); with FOR NO KEY UPDATE (0014)
// the second waits for the first and both commit.
func TestRecomputeJobDoesNotDeadlock(t *testing.T) {
	requireDocker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	pool, _ := startPG(t, ctx)

	if errs := finishTwoSources(t, ctx, pool); errs[0] != nil || errs[1] != nil {
		t.Fatalf("with migration 0014: %v / %v", errs[0], errs[1])
	}
	var ok int
	if err := pool.QueryRow(ctx, `SELECT succeeded_count FROM extraction_jobs ORDER BY created_at DESC LIMIT 1`).Scan(&ok); err != nil || ok != 2 {
		t.Fatalf("job counts: %d, %v (want 2 succeeded)", ok, err)
	}

	// The test detects the bug: with the old lock the same interleaving deadlocks.
	if _, err := pool.Exec(ctx, `CREATE OR REPLACE FUNCTION extraction_recompute_job_old_lock(p UUID) RETURNS void LANGUAGE sql AS
		$$ SELECT 1 FROM extraction_jobs WHERE job_id = p FOR UPDATE; UPDATE extraction_jobs SET updated_at = now() WHERE job_id = p $$`); err != nil {
		t.Fatal(err)
	}
	recompute = "SELECT extraction_recompute_job_old_lock($1)"
	defer func() { recompute = "SELECT extraction_recompute_job($1)" }()
	errs := finishTwoSources(t, ctx, pool)
	var pgErr *pgconn.PgError
	if !(errors.As(errs[0], &pgErr) && pgErr.Code == "40P01") && !(errors.As(errs[1], &pgErr) && pgErr.Code == "40P01") {
		t.Fatalf("old lock did not deadlock: %v / %v", errs[0], errs[1])
	}
}

var recompute = "SELECT extraction_recompute_job($1)"

// finishTwoSources runs two transactions in lockstep: both mark their source succeeded and insert a
// row referencing the job, then both recompute the job.
func finishTwoSources(t *testing.T, ctx context.Context, pool *pgxpool.Pool) [2]error {
	t.Helper()
	var job string
	if err := pool.QueryRow(ctx, `INSERT INTO extraction_jobs (job_id, owner, api_key_id, request_hash, status, profile, render_mode, source_count)
		VALUES (gen_random_uuid(), 'test', 'test', 'h', 'running', 'auto', 'auto', 2) RETURNING job_id::text`).Scan(&job); err != nil {
		t.Fatal(err)
	}
	var src [2]string
	for i := range src {
		if err := pool.QueryRow(ctx, `INSERT INTO extraction_sources (source_id, job_id, position, submitted_url, normalized_url, status, max_attempts, attempts)
			VALUES (gen_random_uuid(), $1, $2::int, 'https://example.com/' || $2::int, 'https://example.com/' || $2::int, 'running', 3, 1) RETURNING source_id::text`, job, i).Scan(&src[i]); err != nil {
			t.Fatal(err)
		}
	}
	var wrote, wg sync.WaitGroup
	wrote.Add(2)
	var errs [2]error
	for i := range src {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `UPDATE extraction_sources SET status = 'succeeded', completed_at = now() WHERE source_id = $1`, src[i])
				if err == nil { // what inserting a row that references the job does: KEY SHARE on the job row
					_, err = tx.Exec(ctx, `SELECT 1 FROM extraction_jobs j JOIN extraction_sources s USING (job_id) WHERE s.source_id = $1 FOR KEY SHARE OF j`, src[i])
				}
				wrote.Done()
				wrote.Wait() // both hold their key-share lock before either recomputes
				if err != nil {
					return err
				}
				_, err = tx.Exec(ctx, recompute, job)
				return err
			})
		}(i)
	}
	wg.Wait()
	return errs
}
