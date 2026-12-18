package e2e_test

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/stream-processor/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

// TestPhase7MigrateConcurrentAndUpgrade checks that (a) concurrent Migrate
// calls are serialized by the advisory lock and apply every version once, and
// (b) migration 0005 applies on top of a database already at version 4 that
// holds Phase 1-6 data, without touching that data.
func TestPhase7MigrateConcurrentAndUpgrade(t *testing.T) {
	requireDocker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	pgC, err := tcpostgres.Run(ctx, "streamscale-postgres:16-pgvector",
		tcpostgres.WithDatabase("streamscale"),
		tcpostgres.WithUsername("streamscale"),
		tcpostgres.WithPassword("streamscale"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		t.Fatalf("postgres: %v", err)
	}
	defer func() { _ = pgC.Terminate(context.Background()) }()
	url, err := pgC.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	// Simulate a pre-Phase-7 database: apply everything, then roll back 0005
	// so the DB is exactly at version 4, and insert Phase 1 data.
	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatalf("initial migrate: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		DROP TABLE site_guide_runs, site_verifications;
		DROP TABLE site_watches, site_weeks, site_outages, site_checks, site_monitors;
		DROP VIEW site_event_values;
		DROP TABLE site_events, site_daily, site_days_changed;
		DROP TABLE site_report_findings, site_report_pages, site_reports, sites;
		DROP TABLE dead_letters, extraction_events, ai_runs, ai_chunks, ai_usage, extraction_versions, extraction_objects;
		DROP TABLE extracted_links, extraction_results, extraction_attempts, extraction_sources, extraction_jobs,
			extraction_documents;
		DROP FUNCTION extraction_recompute_job(UUID);
		DROP TABLE account_tokens, api_keys, sessions, users;
		DELETE FROM schema_migrations WHERE version >= 5;
		INSERT INTO events (event_id, event_type, user_id, ts, region)
		VALUES ('11111111-1111-4111-8111-111111111111','LOGIN','22222222-2222-4222-8222-222222222222', now(), 'us-east-1');`); err != nil {
		t.Fatalf("downgrade to v4: %v", err)
	}

	// Eight concurrent migrators (each with its own pool, like separate processes).
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := pgxpool.New(ctx, url)
			if err != nil {
				errs <- err
				return
			}
			defer p.Close()
			errs <- store.Migrate(ctx, p)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent migrate: %v", err)
		}
	}

	var versions, maxV, events, extractionTables int
	if err := pool.QueryRow(ctx, `SELECT count(*), max(version) FROM schema_migrations`).Scan(&versions, &maxV); err != nil {
		t.Fatal(err)
	}
	// Every migration file is applied once, so a new migration needs no change here.
	files, err := filepath.Glob("../internal/store/migrations/*.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("migration files: %d, %v", len(files), err)
	}
	if versions != len(files) || maxV != len(files) {
		t.Fatalf("schema_migrations: %d rows, max %d; want %d rows, max %d", versions, maxV, len(files), len(files))
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM events`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 1 {
		t.Fatalf("existing events changed: %d rows", events)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables
		WHERE table_name IN ('extraction_jobs','extraction_sources','extraction_attempts','extraction_results','extracted_links')`).Scan(&extractionTables); err != nil {
		t.Fatal(err)
	}
	if extractionTables != 5 {
		t.Fatalf("extraction tables: %d, want 5", extractionTables)
	}

	// Constraints are live: a bad status is rejected.
	_, err = pool.Exec(ctx, `INSERT INTO extraction_jobs (job_id, api_key_id, request_hash, status, profile, render_mode, source_count)
		VALUES (gen_random_uuid(), 'k', 'h', 'bogus', 'auto', 'auto', 1)`)
	if err == nil {
		t.Fatal("expected status check violation")
	}
}
