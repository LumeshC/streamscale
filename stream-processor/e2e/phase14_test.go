// Phase 14.2: visits of websites from Kafka to PostgreSQL, their daily totals and their deletion.
package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	mrand "math/rand"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/pkg/ktopic"
	"github.com/LumeshC/streamscale/pkg/visit"
	"github.com/LumeshC/streamscale/stream-processor/internal/dlq"
	"github.com/LumeshC/streamscale/stream-processor/internal/visits"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/segmentio/kafka-go"
)

type website struct{ id, key, host, zone string }

func addWebsite(t *testing.T, ctx context.Context, pool *pgxpool.Pool, host, zone string, on bool) website {
	t.Helper()
	w := website{host: host, zone: zone}
	if err := pool.QueryRow(ctx, `INSERT INTO sites (site_id, owner, url, host, name, created_at, time_zone, tracking)
		VALUES (gen_random_uuid(), 'user:1', 'https://' || $1, $1, $1, now(), $2, $3) RETURNING site_id::text, tracking_key`,
		host, zone, on).Scan(&w.id, &w.key); err != nil {
		t.Fatal(err)
	}
	return w
}

func pick(r *mrand.Rand, from ...string) string { return from[r.Intn(len(from))] }

// aVisit returns a visit of one of 60 visitors (or of nobody known) at a given time.
func aVisit(r *mrand.Rand, w website, at time.Time) visit.Event {
	e := visit.Event{Version: 1, ID: uuid.NewString(), Key: w.key, Time: at, Type: visit.PageView, Host: w.host,
		Path: pick(r, "/", "/a", "/b", "/c"), Device: pick(r, "desktop", "mobile"), Browser: pick(r, "Chrome", "Safari"),
		Country: pick(r, "IN", "DE", "")}
	if n := r.Intn(90); n < 60 {
		e.Visitor = visit.VisitorHash(w.key, fmt.Sprintf("%032x", n))
		e.New = r.Intn(10) == 0
	}
	switch r.Intn(6) {
	case 0:
		e.Type, e.Action, e.New = visit.Action, pick(r, "signed-up", "bought"), false
	case 1, 2:
		e.Entry, e.Referrer, e.Source, e.Campaign = true, pick(r, "", "search.test"), pick(r, "", "news"), pick(r, "", "spring")
	}
	if e.Visitor != "" && e.Type == visit.PageView && r.Intn(20) == 0 {
		e.Type = visit.Consent
	}
	return e
}

// expected adds visits up in the simplest way: "day|dimension|value" → views, visitors, new visitors.
func expected(t *testing.T, w website, events []visit.Event) map[string][3]int {
	t.Helper()
	loc, err := time.LoadLocation(w.zone)
	if err != nil {
		t.Fatal(err)
	}
	views, who, fresh := map[string]int{}, map[string]map[string]bool{}, map[string]map[string]bool{}
	for _, e := range events {
		add := func(dim, value string) {
			k := e.Time.In(loc).Format(time.DateOnly) + "|" + dim + "|" + value
			if who[k] == nil {
				who[k], fresh[k] = map[string]bool{}, map[string]bool{}
			}
			if e.Type == visit.PageView || dim == "action" {
				views[k]++
			}
			if e.Visitor != "" {
				who[k][e.Visitor] = true
				if e.New && dim == "total" {
					fresh[k][e.Visitor] = true
				}
			}
		}
		add("total", "")
		if e.Type == visit.Action {
			add("action", e.Action)
			continue
		}
		add("page", e.Path)
		add("country", e.Country)
		add("device", e.Device)
		add("browser", e.Browser)
		if e.Entry {
			add("entry", e.Path)
			add("referrer", e.Referrer)
		}
		for d, v := range map[string]string{"source": e.Source, "medium": e.Medium, "campaign": e.Campaign} {
			if v != "" {
				add(d, v)
			}
		}
	}
	out := map[string][3]int{}
	for k := range who {
		out[k] = [3]int{views[k], len(who[k]), len(fresh[k])}
	}
	return out
}

func storedTotals(t *testing.T, ctx context.Context, pool *pgxpool.Pool, w website) map[string][3]int {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT day::text || '|' || dimension || '|' || CASE WHEN rest THEN '(rest)' ELSE value END,
		views, visitors, new_visitors FROM site_daily WHERE site_id = $1`, w.id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string][3]int{}
	for rows.Next() {
		var k string
		var n [3]int
		if err := rows.Scan(&k, &n[0], &n[1], &n[2]); err != nil {
			t.Fatal(err)
		}
		out[k] = n
	}
	if rows.Err() != nil {
		t.Fatal(rows.Err())
	}
	return out
}

func sameTotals(t *testing.T, what string, got, want map[string][3]int) {
	t.Helper()
	keys := map[string]bool{}
	for k := range got {
		keys[k] = true
	}
	for k := range want {
		keys[k] = true
	}
	bad := 0
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		if got[k] != want[k] {
			if bad++; bad <= 10 {
				t.Errorf("%s: %s is %v, want %v", what, k, got[k], want[k])
			}
		}
	}
	if len(want) == 0 {
		t.Errorf("%s: nothing expected", what)
	}
}

func scalar(t *testing.T, ctx context.Context, pool *pgxpool.Pool, q string, args ...any) (n int) {
	t.Helper()
	if err := pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

// TestSiteVisits: two processors, every tenth visit delivered twice, visits that must not count, a database
// that is away for a while, and a processor that stops in the middle. The totals are exactly those of the
// visits. OUTAGE_SECONDS=300 is the acceptance run.
func TestSiteVisits(t *testing.T) {
	requireDocker(t)
	outage := 20 * time.Second
	if s, err := strconv.Atoi(os.Getenv("OUTAGE_SECONDS")); err == nil {
		outage = time.Duration(s) * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute+outage)
	defer cancel()
	_, brokers, cleanup := startInfra(t, ctx)
	defer cleanup()
	pool, pgID := startPG(t, ctx)
	if err := ktopic.EnsureMany(ctx, brokers, map[string]int{visit.Topic: 3, visit.DLQTopic: 3}, quietLog()); err != nil {
		t.Fatal(err)
	}

	start := func() (stop func()) {
		pctx, pcancel := context.WithCancel(ctx)
		m := visits.NewMetrics(prometheus.NewRegistry())
		s := &visits.Store{Pool: pool, Days: 7, Months: 13}
		r := visits.NewReader(brokers, visit.Topic, "visits")
		d := dlq.New(brokers, visit.DLQTopic, quietLog())
		var wg sync.WaitGroup
		wg.Go(func() { visits.NewConsumer(r, s, d, m, quietLog()).Run(pctx); _ = r.Close(); _ = d.Close() })
		wg.Go(func() {
			(&visits.Keeper{Store: s, Metrics: m, Log: quietLog(), Interval: 200 * time.Millisecond, CleanupEvery: time.Second}).Run(pctx)
		})
		return func() { pcancel(); wg.Wait() }
	}
	stop1, stop2 := start(), start()
	defer stop2()

	shop := addWebsite(t, ctx, pool, "shop.test", "Asia/Kolkata", true)
	blog := addWebsite(t, ctx, pool, "blog.test:8080", "America/New_York", true)
	off := addWebsite(t, ctx, pool, "off.test", "UTC", false)

	w := &kafka.Writer{Addr: kafka.TCP(brokers...), Topic: visit.Topic, Balancer: &kafka.Hash{}, BatchTimeout: 5 * time.Millisecond}
	defer func() { _ = w.Close() }()
	send := func(e visit.Event) {
		t.Helper()
		b, _ := json.Marshal(e)
		if err := w.WriteMessages(ctx, kafka.Message{Key: []byte(e.Key), Value: b}); err != nil {
			t.Fatal(err)
		}
	}
	docker := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
			t.Fatalf("docker %s: %v %s", strings.Join(args, " "), err, out)
		}
	}
	const total = 1200
	r := mrand.New(mrand.NewSource(14))
	count := map[string][]visit.Event{}
	var again []visit.Event
	for i := range total {
		at := time.Now().Add(-time.Duration(r.Intn(72*3600)) * time.Second).UTC().Truncate(time.Microsecond)
		site := shop
		if i%3 == 0 {
			site = blog
		}
		e := aVisit(r, site, at)
		count[site.id] = append(count[site.id], e)
		send(e)
		if i%10 == 0 {
			again = append(again, e)
		}
		if i%100 == 0 { // none of these may change a number
			e := aVisit(r, shop, at)
			e.Key = strings.Repeat("0", 32)
			send(e)
			e = aVisit(r, shop, at)
			e.Host = "evil.test"
			send(e)
			send(aVisit(r, off, at))
			e = aVisit(r, shop, at)
			e.Visitor = "not a hash"
			send(e)
			send(aVisit(r, shop, time.Now().AddDate(0, 0, -8)))
		}
		switch i {
		case 400:
			docker("pause", pgID)
		case 800:
			time.Sleep(outage)
			docker("unpause", pgID)
		case 1000:
			stop1()
		}
	}
	for _, e := range again {
		send(e)
	}

	deadline := time.Now().Add(2 * time.Minute)
	for scalar(t, ctx, pool, `SELECT count(*) FROM site_events`) < total && time.Now().Before(deadline) {
		time.Sleep(500 * time.Millisecond)
	}
	marker := aVisit(r, blog, time.Now().UTC().Truncate(time.Microsecond)) // after everything else of its partition …
	last := aVisit(r, shop, time.Now().UTC().Truncate(time.Microsecond))   // … and of the other one
	for s, e := range map[string]visit.Event{blog.id: marker, shop.id: last} {
		send(e)
		count[s] = append(count[s], e)
	}
	for scalar(t, ctx, pool, `SELECT count(*) FROM site_events`) < total+2 && time.Now().Before(deadline) {
		time.Sleep(500 * time.Millisecond)
	}
	if n := scalar(t, ctx, pool, `SELECT count(*) FROM site_events`); n != total+2 {
		t.Fatalf("%d visits stored, want %d", n, total+2)
	}
	// A day is computed at most once a minute; nobody waits for that here.
	if _, err := pool.Exec(ctx, `UPDATE site_days_changed SET due_at = now()`); err != nil {
		t.Fatal(err)
	}
	for scalar(t, ctx, pool, `SELECT count(*) FROM site_days_changed`) > 0 && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}
	for _, s := range []website{shop, blog} {
		sameTotals(t, s.host, storedTotals(t, ctx, pool, s), expected(t, s, count[s.id]))
	}
	if n := scalar(t, ctx, pool, `SELECT count(*) FROM sites WHERE (last_visit_at IS NOT NULL) <> tracking`); n != 0 {
		t.Errorf("last visit is wrong for %d websites", n)
	}
	// A processor that stops between writing a dead letter and committing makes another one write it again, so
	// they are told apart by their place in the topic.
	dead, letters := map[string]string{}, 0
	for p := range visit.Partitions {
		r := kafka.NewReader(kafka.ReaderConfig{Brokers: brokers, Topic: visit.DLQTopic, Partition: p, MaxWait: 200 * time.Millisecond})
		for {
			rctx, rcancel := context.WithTimeout(ctx, 3*time.Second)
			m, err := r.ReadMessage(rctx)
			rcancel()
			if errors.Is(err, context.DeadlineExceeded) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			h := dlq.HeaderMap(m.Headers)
			dead[h["dlq.partition"]+"/"+h["dlq.offset"]] = h["dlq.reason"]
			letters++
			if h["dlq.reason"] != "invalid_visit" || !strings.Contains(string(m.Value), "not a hash") {
				t.Errorf("dead letter %v: %s", h, m.Value)
			}
		}
		_ = r.Close()
	}
	t.Logf("%d dead letters for %d visits", letters, len(dead))
	if len(dead) != 12 {
		t.Errorf("%d visits in the dead-letter topic, want the 12 unreadable ones", len(dead))
	}
}

// TestSiteTotalsAndRetention: days with a clock change, late visits, the 1,000 most viewed values, and what is
// deleted when.
// A flood of one website stores no more than its daily limit and takes nothing from the others.
func TestSiteVisitsDailyLimit(t *testing.T) {
	ctx := context.Background()
	requireDocker(t)
	pool, _ := startPG(t, ctx)
	s := &visits.Store{Pool: pool, Days: 7, Months: 13, PerDay: 100}
	flooded, calm := addWebsite(t, ctx, pool, "flooded.test", "UTC", true), addWebsite(t, ctx, pool, "calm.test", "UTC", true)
	r := mrand.New(mrand.NewSource(1))
	var wg sync.WaitGroup
	total := map[string]int{}
	var mu sync.Mutex
	for range 6 { // several processors at once
		var batch []visit.Event
		for i := range 40 {
			batch = append(batch, aVisit(r, flooded, time.Now()))
			if i < 5 {
				batch = append(batch, aVisit(r, calm, time.Now()))
			}
		}
		wg.Go(func() {
			n, err := s.Add(ctx, batch)
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			defer mu.Unlock()
			for k, v := range n {
				total[k] += v
			}
		})
	}
	wg.Wait()
	if total["stored"] != 130 || total["daily_limit"] != 140 {
		t.Errorf("outcomes %v", total)
	}
	for w, want := range map[website]int{flooded: 100, calm: 30} {
		if n := scalar(t, ctx, pool, `SELECT count(*) FROM site_events WHERE site_id = $1`, w.id); n != want {
			t.Errorf("%s: %d visits, want %d", w.host, n, want)
		}
	}
	if n := scalar(t, ctx, pool, `SELECT count(*) FROM sites WHERE visits_limited_at IS NOT NULL`); n != 1 {
		t.Errorf("%d websites were told", n)
	}
	// P2-6: a spike is a notice for the owner; the visits are treated like all others.
	marked, foreign := aVisit(r, calm, time.Now()), aVisit(r, calm, time.Now())
	marked.Spike, foreign.Spike, foreign.Key = true, true, flooded.key // foreign: the key of one website, the address of another
	if n, err := s.Add(ctx, []visit.Event{marked, foreign}); err != nil || n["stored"] != 1 || n["other_host"] != 1 {
		t.Errorf("spike: %v %v", n, err)
	}
	if n := scalar(t, ctx, pool, `SELECT count(*) FROM sites WHERE visits_spike_at IS NOT NULL AND site_id = $1`, calm.id); n != 1 {
		t.Error("the owner was not told about the spike")
	}
	if n := scalar(t, ctx, pool, `SELECT count(*) FROM sites WHERE visits_spike_at IS NOT NULL`); n != 1 {
		t.Errorf("%d websites have a spike", n)
	}
	// The next day begins at zero.
	if _, err := pool.Exec(ctx, `UPDATE sites SET visits_day = visits_day - 1`); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Add(ctx, []visit.Event{aVisit(r, flooded, time.Now())}); err != nil || n["stored"] != 1 {
		t.Errorf("the next day: %v %v", n, err)
	}
	if n := scalar(t, ctx, pool, `SELECT visits_today FROM sites WHERE site_id = $1`, flooded.id); n != 1 {
		t.Errorf("counted %d", n)
	}
}

func TestSiteTotalsAndRetention(t *testing.T) {
	requireDocker(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	pool, _ := startPG(t, ctx)
	s := &visits.Store{Pool: pool, Days: 7, Months: 13}
	reg := visits.NewMetrics(prometheus.NewRegistry())
	keep := func() {
		t.Helper()
		k := &visits.Keeper{Store: s, Metrics: reg, Log: quietLog()}
		if _, err := pool.Exec(ctx, `UPDATE site_days_changed SET due_at = now()`); err != nil {
			t.Fatal(err)
		}
		if err := k.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	add := func(want map[string]int, events ...visit.Event) {
		t.Helper()
		got, err := s.Add(ctx, events)
		if err != nil {
			t.Fatal(err)
		}
		for k, n := range want {
			if got[k] != n {
				t.Errorf("%s: %d, want %d (%v)", k, got[k], n, got)
			}
		}
	}
	r := mrand.New(mrand.NewSource(1))

	t.Run("clock changes", func(t *testing.T) {
		// Both are long ago, so the rows go in directly. The days have 23 and 25 hours.
		w := addWebsite(t, ctx, pool, "berlin.test", "Europe/Berlin", true)
		var all []visit.Event
		for at := time.Date(2026, 3, 28, 22, 30, 0, 0, time.UTC); at.Before(time.Date(2026, 3, 30, 1, 0, 0, 0, time.UTC)); at = at.Add(20 * time.Minute) {
			all = append(all, aVisit(r, w, at))
		}
		for at := time.Date(2026, 10, 24, 21, 30, 0, 0, time.UTC); at.Before(time.Date(2026, 10, 26, 1, 0, 0, 0, time.UTC)); at = at.Add(20 * time.Minute) {
			all = append(all, aVisit(r, w, at))
		}
		wide := &visits.Store{Pool: pool, Days: 100_000, Months: 13}
		if n, err := wide.Add(ctx, all); err != nil || n["stored"] != len(all) {
			t.Fatalf("%v %v", n, err)
		}
		sess, ok, err := wide.Begin(ctx)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		if _, ok, _ := s.Begin(ctx); ok {
			t.Error("two processors at work")
		}
		for more := true; more; {
			if more, err = sess.ComputeDay(ctx); err != nil {
				t.Fatal(err)
			}
		}
		sess.Close()
		want := expected(t, w, all)
		sameTotals(t, "berlin", storedTotals(t, ctx, pool, w), want)
		if _, err := pool.Exec(ctx, `DELETE FROM sites WHERE site_id = $1`, w.id); err != nil {
			t.Fatal(err)
		}
		for _, table := range []string{"site_events", "site_daily", "site_days_changed"} {
			if n := scalar(t, ctx, pool, `SELECT count(*) FROM `+table); n != 0 {
				t.Errorf("%d rows of a deleted website in %s", n, table)
			}
		}
	})

	t.Run("late visits and repetition", func(t *testing.T) {
		w := addWebsite(t, ctx, pool, "late.test", "Pacific/Auckland", true)
		day := time.Now().AddDate(0, 0, -3).UTC().Truncate(time.Microsecond)
		var all []visit.Event
		for range 50 {
			all = append(all, aVisit(r, w, day))
		}
		add(map[string]int{"stored": 30}, all[:30]...)
		keep()
		sameTotals(t, "before", storedTotals(t, ctx, pool, w), expected(t, w, all[:30]))
		add(map[string]int{"stored": 20, "duplicate": 30}, all...)
		keep()
		sameTotals(t, "after", storedTotals(t, ctx, pool, w), expected(t, w, all))
		add(map[string]int{"stored": 0, "duplicate": 50}, all...)
		if n := scalar(t, ctx, pool, `SELECT count(*) FROM site_days_changed`); n != 0 {
			t.Errorf("repeated visits marked %d days", n)
		}
	})

	t.Run("a visit during the computation is not forgotten", func(t *testing.T) {
		w := addWebsite(t, ctx, pool, "race.test", "UTC", true)
		var mu sync.Mutex
		var all []visit.Event
		var wg sync.WaitGroup
		for g := range 4 {
			wg.Go(func() {
				r := mrand.New(mrand.NewSource(int64(g)))
				for range 60 {
					e := aVisit(r, w, time.Now().AddDate(0, 0, -r.Intn(3)).UTC().Truncate(time.Microsecond))
					if _, err := s.Add(ctx, []visit.Event{e}); err != nil {
						t.Error(err)
						return
					}
					mu.Lock()
					all = append(all, e)
					mu.Unlock()
				}
			})
		}
		for range 20 {
			keep()
		}
		wg.Wait()
		keep()
		sameTotals(t, "race", storedTotals(t, ctx, pool, w), expected(t, w, all))
	})

	t.Run("only 1,000 values are kept by name", func(t *testing.T) {
		w := addWebsite(t, ctx, pool, "wide.test", "UTC", true)
		at := time.Now().UTC().Truncate(time.Microsecond)
		var all []visit.Event
		for i := range 1300 {
			for range 1 + i/1200 {
				e := aVisit(r, w, at)
				e.Type, e.Action, e.Path = visit.PageView, "", fmt.Sprintf("/p/%04d", i)
				all = append(all, e)
			}
		}
		add(map[string]int{"stored": 1400}, all...)
		keep()
		got := storedTotals(t, ctx, pool, w)
		pages, views := 0, 0
		for k, n := range got {
			if strings.Contains(k, "|page|") {
				pages++
				views += n[0]
			}
		}
		day := at.Format(time.DateOnly)
		if pages != 1001 || views != 1400 || got[day+"|page|(rest)"][0] != 300 || got[day+"|page|/p/1299"][0] != 2 {
			t.Errorf("%d pages, %d views, rest %v", pages, views, got[day+"|page|(rest)"])
		}
	})

	t.Run("deletion", func(t *testing.T) {
		w := addWebsite(t, ctx, pool, "old.test", "America/Los_Angeles", true)
		loc, _ := time.LoadLocation(w.zone)
		y, m, d := time.Now().In(loc).Date()
		midnight := func(daysAgo int) time.Time { return time.Date(y, m, d-daysAgo, 0, 0, 0, 0, loc) }
		old, kept := aVisit(r, w, midnight(6).Add(-time.Second)), aVisit(r, w, midnight(6))
		pending := aVisit(r, w, midnight(8))
		add(map[string]int{"too_late": 2, "stored": 1}, old, kept, aVisit(r, w, midnight(5)))
		wide := &visits.Store{Pool: pool, Days: 1000, Months: 13} // as if they had been stored in time
		if _, err := wide.Add(ctx, []visit.Event{old, kept}); err != nil {
			t.Fatal(err)
		}
		keep()
		if _, err := wide.Add(ctx, []visit.Event{pending}); err != nil {
			t.Fatal(err)
		}
		left := func(e visit.Event) bool {
			return scalar(t, ctx, pool, `SELECT count(*) FROM site_events WHERE event_id = $1`, e.ID) == 1
		}
		if left(old) || !left(kept) {
			t.Errorf("last second of the eighth day kept: %v, first moment of the seventh kept: %v", left(old), left(kept))
		}
		// Without computing first, the changed day stays.
		sess, _, err := s.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := sess.DeleteVisits(ctx, 100); err != nil || n != 0 || !left(pending) {
			t.Errorf("deleted %d visits whose total is not computed yet (%v)", n, err)
		}
		sess.Close()
		keep()
		if left(pending) {
			t.Error("old visit kept after its total was computed")
		}
		days := scalar(t, ctx, pool, `SELECT count(*) FROM site_daily WHERE site_id = $1 AND dimension = 'total'`, w.id)
		if days != 4 {
			t.Errorf("%d daily totals, want 4", days)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO site_daily (site_id, day, dimension, value, views, visitors) VALUES
			($1, now() - interval '14 months', 'total', '', 1, 1), ($1, now() - interval '12 months', 'total', '', 1, 1)`, w.id); err != nil {
			t.Fatal(err)
		}
		keep()
		if n := scalar(t, ctx, pool, `SELECT count(*) FROM site_daily WHERE site_id = $1 AND dimension = 'total'`, w.id); n != 5 {
			t.Errorf("%d daily totals after the cleanup, want 5", n)
		}
	})
}

// TestSiteVisitsStorage measures what a website of VISITS_PER_DAY page views costs: space, and the time to store
// visits and to compute a day. It checks nothing and runs only when asked.
func TestSiteVisitsStorage(t *testing.T) {
	perDay, _ := strconv.Atoi(os.Getenv("VISITS_PER_DAY"))
	if perDay == 0 {
		t.Skip("set VISITS_PER_DAY")
	}
	requireDocker(t)
	ctx := context.Background()
	pool, _ := startPG(t, ctx)
	s := &visits.Store{Pool: pool, Days: 7, Months: 13}
	w := addWebsite(t, ctx, pool, "big.test", "Europe/Berlin", true)
	r := mrand.New(mrand.NewSource(1))
	pages, sources := mrand.NewZipf(r, 1.2, 5, 2999), mrand.NewZipf(r, 1.3, 2, 299)
	var storing time.Duration
	for day := range 7 {
		batch := make([]visit.Event, 0, 500)
		for i := range perDay {
			e := aVisit(r, w, time.Now().AddDate(0, 0, -day).Add(-time.Duration(r.Intn(3600))*time.Second))
			e.Path = fmt.Sprintf("/products/category-%02d/item-%04d", i%20, pages.Uint64())
			if e.Entry {
				e.Referrer = fmt.Sprintf("site-%03d.example", sources.Uint64())
			}
			if e.Visitor != "" { // one visitor for four visits a day
				e.Visitor = visit.VisitorHash(w.key, fmt.Sprintf("%032x", r.Intn(perDay/4)+day*perDay/8))
			}
			if batch = append(batch, e); len(batch) == cap(batch) || i == perDay-1 {
				start := time.Now()
				if _, err := s.Add(ctx, batch); err != nil {
					t.Fatal(err)
				}
				storing += time.Since(start)
				batch = batch[:0]
			}
		}
	}
	if _, err := pool.Exec(ctx, `VACUUM ANALYZE site_events`); err != nil {
		t.Fatal(err)
	}
	sess, _, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	days := scalar(t, ctx, pool, `SELECT count(*) FROM site_days_changed`)
	start := time.Now()
	for more := true; more; {
		if more, err = sess.ComputeDay(ctx); err != nil {
			t.Fatal(err)
		}
	}
	computing := time.Since(start)
	stored := scalar(t, ctx, pool, `SELECT count(*) FROM site_events`)
	totals := scalar(t, ctx, pool, `SELECT count(*) FROM site_daily`)
	size := func(table string) int {
		return scalar(t, ctx, pool, `SELECT pg_total_relation_size($1::regclass)`, table)
	}
	ev, da := size("site_events"), size("site_daily")
	t.Logf("visits stored %d (%.0f a second), %d bytes each, %.1f MB", stored, float64(stored)/storing.Seconds(), ev/stored, float64(ev)/1e6)
	t.Logf("daily totals: %d rows for %d days, %d bytes each, %.2f MB a day; %.2f s to compute a day", totals, days, da/totals,
		float64(da)/1e6/float64(days), computing.Seconds()/float64(days))
}
