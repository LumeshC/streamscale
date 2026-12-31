package e2e_test

import (
	"context"
	"fmt"
	"math/rand"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/segmentio/kafka-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/LumeshC/streamscale/migrations"
	"github.com/LumeshC/streamscale/pkg/analytics"
	"github.com/LumeshC/streamscale/pkg/event"
	procanalytics "github.com/LumeshC/streamscale/stream-processor/internal/analytics"
	"github.com/LumeshC/streamscale/stream-processor/internal/consume"
	"github.com/LumeshC/streamscale/stream-processor/internal/dlq"
	"github.com/LumeshC/streamscale/stream-processor/internal/retry"
	"github.com/LumeshC/streamscale/stream-processor/internal/store"
)

// startPG returns a migrated database and its container ID.
func startPG(t *testing.T, ctx context.Context) (*pgxpool.Pool, string) {
	t.Helper()
	c, err := tcpostgres.Run(ctx, "streamscale-postgres:16-pgvector",
		tcpostgres.WithDatabase("streamscale"), tcpostgres.WithUsername("streamscale"),
		tcpostgres.WithPassword("streamscale"), tcpostgres.BasicWaitStrategies())
	if err != nil {
		t.Fatalf("postgres: %v", err)
	}
	t.Cleanup(func() { _ = c.Terminate(context.Background()) })
	url, err := c.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := migrations.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool, c.GetContainerID()
}

func p12Event(r *rand.Rand, ts time.Time) event.Event {
	e := rtEvent(event.AllTypes[r.Intn(len(event.AllTypes))], fmt.Sprintf("22222222-2222-4222-8222-%012d", r.Intn(40)), ts)
	e.Region = []string{"eu-west-1", "us-east-1", "ap-south-1"}[r.Intn(3)]
	if e.EventType.RequiresCommerce() {
		e.Amount = fmt.Sprintf("%d.%02d", r.Intn(200), r.Intn(100))
	}
	return e
}

type collectSink struct{ windows []analytics.ClosedWindow }

func (s *collectSink) PersistClosed(_ context.Context, w []analytics.ClosedWindow) error {
	s.windows = append(s.windows, w...)
	return nil
}

type winKey struct {
	spec  string
	start time.Time
}

func storedWindows(t *testing.T, ctx context.Context, pool *pgxpool.Pool) map[winKey]analytics.Metrics {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT spec_name, window_start, event_count, purchase_count, revenue::text,
		payment_success_count, payment_failure_count, active_users, by_region, by_event_type FROM metrics_windows`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[winKey]analytics.Metrics{}
	for rows.Next() {
		var k winKey
		var m analytics.Metrics
		if err := rows.Scan(&k.spec, &k.start, &m.EventCount, &m.PurchaseCount, &m.Revenue, &m.PaymentSuccessCount,
			&m.PaymentFailureCount, &m.ActiveUsers, &m.ByRegion, &m.ByEventType); err != nil {
			t.Fatal(err)
		}
		k.start = k.start.UTC()
		out[k] = m
	}
	if rows.Err() != nil {
		t.Fatal(rows.Err())
	}
	return out
}

func insertEvents(t *testing.T, ctx context.Context, pool *pgxpool.Pool, st *store.Postgres, evs []event.Event, ingestedWithTS bool) {
	t.Helper()
	for _, e := range evs {
		if _, err := st.Process(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if ingestedWithTS {
		if _, err := pool.Exec(ctx, `UPDATE events SET ingested_at = ts`); err != nil {
			t.Fatal(err)
		}
	}
}

// TestWindowsFromEvents: windows computed from the database by three concurrent processors equal
// those of the single in-memory engine; late events are added; totals never shrink.
func TestWindowsFromEvents(t *testing.T) {
	requireDocker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	pool, _ := startPG(t, ctx)
	st := store.New(pool)
	r := rand.New(rand.NewSource(12))

	// 4000 events in order over 17 minutes, stopping 2 minutes ago.
	base := time.Now().UTC().Add(-19 * time.Minute).Truncate(time.Microsecond)
	var evs []event.Event
	for i := 0; i < 4000; i++ {
		evs = append(evs, p12Event(r, base.Add(time.Duration(i)*255*time.Millisecond)))
	}
	insertEvents(t, ctx, pool, st, evs, true)
	if _, err := pool.Exec(ctx, `UPDATE analytics_window_state SET closed_until = $1`, base.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}

	const lateness = 30 * time.Second
	catchUp := func() {
		t.Helper()
		var wg sync.WaitGroup
		for i := 0; i < 3; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				w := store.NewWindows(st, analytics.DefaultSpecs(), lateness, 48*time.Hour)
				for n := 0; n < 40; n++ {
					if _, _, err := w.Advance(ctx); err != nil {
						t.Error(err)
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
			}()
		}
		wg.Wait()
		var behind bool
		if err := pool.QueryRow(ctx, `SELECT closed_until < now() - interval '5 seconds' FROM analytics_window_state`).Scan(&behind); err != nil || behind {
			t.Fatalf("not caught up: %v %v", behind, err)
		}
	}
	catchUp()

	sink := &collectSink{}
	eng := procanalytics.NewMemoryEngine(procanalytics.Config{Specs: analytics.DefaultSpecs(), AllowedLateness: lateness, Sink: sink})
	for _, e := range evs {
		if _, err := eng.OnEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	got := storedWindows(t, ctx, pool)
	if len(sink.windows) < 900 {
		t.Fatalf("only %d reference windows", len(sink.windows))
	}
	for _, w := range sink.windows {
		if g := got[winKey{w.Spec.Name, w.Window.Start}]; !reflect.DeepEqual(g, w.Metrics) {
			t.Fatalf("%s %s:\n got %+v\nwant %+v", w.Spec.Name, w.Window.Start, g, w.Metrics)
		}
	}

	// A late event is added to its finished windows: one 1 s, one 1 min and five 5 min windows.
	lateTS := base.Add(8 * time.Minute)
	minute := winKey{"metrics_1m", lateTS.Truncate(time.Minute)}
	insertEvents(t, ctx, pool, st, []event.Event{p12Event(r, lateTS)}, false)
	catchUp()
	after, changed := storedWindows(t, ctx, pool), 0
	for k, m := range after {
		if old, ok := got[k]; ok && m.EventCount != old.EventCount {
			changed++
			if m.EventCount != old.EventCount+1 {
				t.Fatalf("%v: %d -> %d", k, old.EventCount, m.EventCount)
			}
		}
	}
	if changed != 7 || after[minute].EventCount != got[minute].EventCount+1 {
		t.Fatalf("late event changed %d windows, want 7", changed)
	}

	// Retention deleted most of that minute's events: another late event must not shrink it.
	if _, err := pool.Exec(ctx, `DELETE FROM events WHERE ts >= $1 AND ts < $2`, minute.start, minute.start.Add(50*time.Second)); err != nil {
		t.Fatal(err)
	}
	insertEvents(t, ctx, pool, st, []event.Event{p12Event(r, lateTS)}, false)
	catchUp()
	if n := storedWindows(t, ctx, pool)[minute].EventCount; n != after[minute].EventCount {
		t.Fatalf("total changed %d -> %d after raw events were deleted", after[minute].EventCount, n)
	}

	// Started again after three days: windows as old as the retention are left alone, newer ones are caught up.
	now := time.Now().UTC()
	insertEvents(t, ctx, pool, st, []event.Event{p12Event(r, now.Add(-49*time.Hour)), p12Event(r, now.Add(-46*time.Hour))}, false)
	if _, err := pool.Exec(ctx, `UPDATE events SET ingested_at = ts WHERE ts < now() - interval '1 day'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE analytics_window_state SET closed_until = now() - interval '72 hours'`); err != nil {
		t.Fatal(err)
	}
	w := store.NewWindows(st, analytics.DefaultSpecs(), lateness, 48*time.Hour)
	for done := false; !done; {
		var err error
		if _, done, err = w.Advance(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var expired, recent int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE window_start < now() - interval '48 hours'),
		count(*) FILTER (WHERE window_start BETWEEN now() - interval '47 hours' AND now() - interval '45 hours')
		FROM metrics_windows`).Scan(&expired, &recent); err != nil || expired != 0 || recent != 7 {
		t.Fatalf("after a long stop: %d expired windows (want 0), %d recent (want 7), %v", expired, recent, err)
	}
}

// TestProcessorsSurviveDatabaseOutage runs two processors of one group, freezes PostgreSQL for 20 s
// while events arrive and stops one processor. Every event must be stored once, none in the DLQ, and the
// windows must add up.
func TestProcessorsSurviveDatabaseOutage(t *testing.T) {
	requireDocker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	_, brokers, cleanup := startInfra(t, ctx)
	defer cleanup()
	pool, pgID := startPG(t, ctx)
	ensureTopics(t, ctx, brokers, quietLog())
	st := store.New(pool)

	start := func() (stop func()) {
		pctx, pcancel := context.WithCancel(ctx)
		proc := consume.New(consume.Options{Brokers: brokers, Topic: "events", GroupID: "p12", Store: st,
			DLQ: dlq.New(brokers, "events.dlq", quietLog()), Log: quietLog(), WriteTimeout: 2 * time.Second,
			Retry: retry.Config{MaxAttempts: 3, BaseDelay: 50 * time.Millisecond, MaxDelay: 200 * time.Millisecond}})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			if err := proc.Run(pctx); err != nil && pctx.Err() == nil {
				t.Errorf("processor: %v", err)
			}
		}()
		go func() {
			defer wg.Done()
			procanalytics.NewCloser(store.NewWindows(st, analytics.DefaultSpecs(), time.Second, 0), 200*time.Millisecond,
				prometheus.NewRegistry(), quietLog()).Run(pctx)
		}()
		return func() { pcancel(); wg.Wait(); _ = proc.Close() }
	}
	stop1, stop2 := start(), start()
	defer stop2()

	w := &kafka.Writer{Addr: kafka.TCP(brokers...), Topic: "events", Balancer: &kafka.Hash{}, BatchTimeout: 5 * time.Millisecond}
	defer w.Close()
	docker := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
			t.Fatalf("docker %s: %v %s", strings.Join(args, " "), err, out)
		}
	}
	const total = 1200
	r := rand.New(rand.NewSource(1))
	for i := 0; i < total; i++ {
		e := p12Event(r, time.Now().UTC())
		e.EventID = uuid.NewString()
		b, err := event.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.WriteMessages(ctx, kafka.Message{Key: []byte(e.UserID), Value: b}); err != nil {
			t.Fatal(err)
		}
		switch i {
		case 400:
			docker("pause", pgID)
		case 800:
			time.Sleep(20 * time.Second)
			docker("unpause", pgID)
		case 1000:
			stop1()
		}
	}

	var stored, inWindows, dead int
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM events),
			(SELECT COALESCE(sum(event_count), 0) FROM metrics_windows WHERE spec_name = 'eps_1s'),
			(SELECT count(*) FROM processing_status WHERE status = 'dlq')`).Scan(&stored, &inWindows, &dead); err != nil {
			t.Fatal(err)
		}
		if stored == total && inWindows == total {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if stored != total || inWindows != total || dead != 0 {
		t.Fatalf("stored %d, in windows %d, want %d; dlq %d, want 0", stored, inWindows, total, dead)
	}
	var dlqTotal int64
	for _, o := range kafkaEndOffsets(t, brokers, "events.dlq", 3) {
		dlqTotal += o
	}
	if dlqTotal != 0 {
		t.Fatalf("%d messages in events.dlq", dlqTotal)
	}
}

// TestProcessorWaitsForRejectedLogin: the database password is changed while events arrive (as when
// a leaked secret is rotated). The events wait in Kafka; none goes to the DLQ.
func TestProcessorWaitsForRejectedLogin(t *testing.T) {
	requireDocker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	_, brokers, cleanup := startInfra(t, ctx)
	defer cleanup()
	pool, pgID := startPG(t, ctx)
	ensureTopics(t, ctx, brokers, quietLog())
	// Over the container's local socket, which needs no password.
	admin := func(sql string) string {
		t.Helper()
		out, err := exec.Command("docker", "exec", pgID, "psql", "-U", "streamscale", "-d", "streamscale", "-XAtqc", sql).CombinedOutput()
		if err != nil {
			t.Fatalf("psql: %v %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}

	reg := prometheus.NewRegistry()
	proc := consume.New(consume.Options{Brokers: brokers, Topic: "events", GroupID: "p12login", Store: store.New(pool),
		DLQ: dlq.New(brokers, "events.dlq", quietLog()), Log: quietLog(), WriteTimeout: 2 * time.Second, Metrics: consume.NewMetrics(reg),
		Retry: retry.Config{MaxAttempts: 3, BaseDelay: 50 * time.Millisecond, MaxDelay: 200 * time.Millisecond}})
	pctx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- proc.Run(pctx) }()
	defer func() { stop(); <-done; _ = proc.Close() }()

	w := &kafka.Writer{Addr: kafka.TCP(brokers...), Topic: "events", Balancer: &kafka.Hash{}, BatchTimeout: 5 * time.Millisecond}
	defer w.Close()
	r := rand.New(rand.NewSource(2))
	send := func(n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			e := p12Event(r, time.Now().UTC())
			e.EventID = uuid.NewString()
			b, err := event.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			if err := w.WriteMessages(ctx, kafka.Message{Key: []byte(e.UserID), Value: b}); err != nil {
				t.Fatal(err)
			}
		}
	}
	waitStored := func(want string) {
		t.Helper()
		got := ""
		for end := time.Now().Add(60 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
			if got = admin("SELECT count(*) FROM events"); got == want {
				return
			}
		}
		t.Fatalf("stored %s events, want %s", got, want)
	}

	send(100)
	waitStored("100")
	admin("ALTER ROLE streamscale PASSWORD 'rotated'")
	admin("SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE pid <> pg_backend_pid() AND client_addr IS NOT NULL")
	if _, err := pool.Exec(ctx, "SELECT 1"); err == nil || !strings.Contains(err.Error(), "28P01") {
		if _, err = pool.Exec(ctx, "SELECT 1"); err == nil || !strings.Contains(err.Error(), "28P01") {
			t.Fatalf("the old password still works: %v", err)
		}
	}
	send(200)
	time.Sleep(5 * time.Second)
	if n := admin("SELECT count(*) FROM events"); n != "100" {
		t.Fatalf("%s events stored with a rejected login", n)
	}
	admin("ALTER ROLE streamscale PASSWORD 'streamscale'")
	waitStored("300")
	for p, o := range kafkaEndOffsets(t, brokers, "events.dlq", 3) {
		if o != 0 {
			t.Fatalf("%d messages in events.dlq partition %v", o, p)
		}
	}
}
