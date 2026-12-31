package e2e_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/migrations"
	"github.com/LumeshC/streamscale/pkg/event"
	"github.com/LumeshC/streamscale/stream-processor/internal/retention"
	"github.com/LumeshC/streamscale/stream-processor/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

// TestEventRetention runs the cleanup against a real PostgreSQL: exactly the expired rows go,
// failed events and windows stay, and duplicates are still recognised without the index that
// migration 0012 drops.
func TestEventRetention(t *testing.T) {
	requireDocker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	pgC, err := tcpostgres.Run(ctx, "streamscale-postgres:16-pgvector",
		tcpostgres.WithDatabase("streamscale"), tcpostgres.WithUsername("streamscale"),
		tcpostgres.WithPassword("streamscale"), tcpostgres.BasicWaitStrategies())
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
	if err := migrations.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	count := func(q string) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(`SELECT count(*) FROM pg_indexes WHERE indexname IN ('events_idempotency_event_id_uidx',
		'events_user_ts_idx', 'events_type_ts_idx', 'processing_status_event_id_idx')`); n != 0 {
		t.Fatalf("%d dropped indexes still exist", n)
	}

	// 12,000 events from 3 days ago, 100 from 47 hours ago, the same for processing records,
	// 5 old failed events and one old window.
	if _, err := pool.Exec(ctx, `
		INSERT INTO events (event_id, event_type, user_id, ts, region, ingested_at)
		SELECT gen_random_uuid(), 'LOGIN', gen_random_uuid(), now() - age, 'us-east-1', now() - age
		  FROM (SELECT interval '3 days' age FROM generate_series(1, 12000)
		        UNION ALL SELECT interval '47 hours' FROM generate_series(1, 100)) a;
		INSERT INTO processing_status (event_id, kafka_topic, kafka_partition, kafka_offset, status, updated_at)
		SELECT event_id, 'events', 0, row_number() OVER (), 'processed', ingested_at FROM events;
		INSERT INTO processing_status (kafka_topic, kafka_partition, kafka_offset, status, updated_at)
		SELECT 'events', 1, g, 'dlq', now() - interval '30 days' FROM generate_series(1, 5) g;
		INSERT INTO metrics_windows (spec_name, window_kind, window_size_ms, window_start, window_end, closed_at)
		VALUES ('tumbling_1m', 'tumbling', 60000, now() - interval '30 days', now() - interval '29 days', now() - interval '29 days');`); err != nil {
		t.Fatal(err)
	}

	pg := store.New(pool)
	begin := func(c context.Context) (retention.Session, bool, error) {
		s, ok, err := pg.BeginRetention(c)
		if err != nil || !ok {
			return nil, false, err
		}
		return s, true, nil
	}
	cleaner := retention.New(retention.Config{Days: 2}, begin, prometheus.NewRegistry(), slog.Default())

	// Another processor holds the lock: nothing is deleted.
	other, ok, err := pg.BeginRetention(ctx)
	if err != nil || !ok {
		t.Fatalf("lock: %v %v", ok, err)
	}
	if err := cleaner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count(`SELECT count(*) FROM events`); n != 12100 {
		t.Fatalf("deleted without the lock: %d events left", n)
	}
	other.Close()

	for run := 1; run <= 2; run++ { // the second run finds nothing more
		if err := cleaner.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		if e, p, d, w := count(`SELECT count(*) FROM events`),
			count(`SELECT count(*) FROM processing_status WHERE status = 'processed'`),
			count(`SELECT count(*) FROM processing_status WHERE status = 'dlq'`),
			count(`SELECT count(*) FROM metrics_windows`); e != 100 || p != 100 || d != 5 || w != 1 {
			t.Fatalf("run %d left %d events, %d processed, %d dlq, %d windows; want 100, 100, 5, 1", run, e, p, d, w)
		}
	}
	if n := count(`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory'`); n != 0 {
		t.Fatalf("%d advisory locks left", n)
	}

	e := event.Event{EventID: "11111111-1111-4111-8111-111111111111", EventType: event.TypeLogin,
		UserID: "22222222-2222-4222-8222-222222222222", Timestamp: time.Now().UTC(), Region: "us-east-1"}
	for _, want := range []store.ProcessOutcome{store.OutcomeInserted, store.OutcomeDuplicate} {
		if got, err := pg.Process(ctx, e); err != nil || got != want {
			t.Fatalf("process: %v %v, want %v", got, err, want)
		}
	}
}
