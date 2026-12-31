// Phase 14.2 end-to-end: the visits of the browser in phase 14.1 as the website's owner sees them.
package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/auth"
	"github.com/LumeshC/streamscale/pkg/dbroles"
	"github.com/LumeshC/streamscale/pkg/visit"
	"github.com/google/uuid"
	"github.com/segmentio/kafka-go"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

func phase142Subtests(t *testing.T, ctx context.Context, e *xenv) {
	vera, victor := e.login(t, "vera@example.com"), e.login(t, "victor@example.com")
	var id, key string
	if err := e.pool.QueryRow(ctx, `SELECT site_id::text, tracking_key FROM sites WHERE host = 'visits.test'`).Scan(&id, &key); err != nil {
		t.Fatal(err)
	}
	path := "/v1/sites/" + id + "/stats"
	get := func(t *testing.T, p string) map[string]any {
		t.Helper()
		code, m := vera.json(t, "GET", p, nil)
		if code != 200 {
			t.Fatalf("%s: %d %v", p, code, m)
		}
		return m
	}
	// flat makes "value count visitors" lines of a list.
	flat := func(m map[string]any) string {
		var out []string
		for _, v := range m["data"].([]any) {
			x := v.(map[string]any)
			out = append(out, fmt.Sprintf("%v %v %v", x["value"], x["count"], x["visitors"]))
		}
		return strings.Join(out, ", ")
	}
	count := func(q string, args ...any) (n int) {
		t.Helper()
		if err := e.pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	waitFor := func(t *testing.T, what string, done func() bool) {
		t.Helper()
		for end := time.Now().Add(60 * time.Second); !done(); time.Sleep(300 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("waited too long for %s", what)
			}
		}
	}

	proc, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			FromDockerfile: e.build("stream-processor/Dockerfile", ""),
			Env: map[string]string{"KAFKA_BROKERS": "kafka:9092", "REDIS_ENABLED": "false",
				// Its own role, which cannot change the schema: it waits for the migrations, as in production (P0-3).
				"DATABASE_URL": inNetwork(e.roles[dbroles.Processor]) + "?sslmode=disable", "DATABASE_MIGRATE": "false"},
			Networks:   []string{e.public},
			WaitingFor: wait.ForHTTP("/healthz").WithPort("8081/tcp"), ExposedPorts: []string{"8081/tcp"},
		}, Started: true})
	if err != nil {
		if proc != nil {
			if r, lerr := proc.Logs(context.Background()); lerr == nil {
				b, _ := io.ReadAll(r)
				t.Logf("---- stream-processor logs ----\n%s", b)
			}
		}
		t.Fatalf("processor: %v", err)
	}
	defer func() { _ = proc.Terminate(context.Background()) }()

	t.Run("phase 14.2: the owner sees what the browser did", func(t *testing.T) {
		waitFor(t, "12 visits", func() bool { return count(`SELECT count(*) FROM site_events WHERE site_id = $1`, id) == 12 })
		m := get(t, path)
		if m["active_visitors"] != 2.0 || len(m["days"].([]any)) != 7 || m["time_zone"] != "UTC" {
			t.Errorf("%v", m)
		}
		tot := m["totals"].(map[string]any)
		if tot["page_views"] != 6.0 || tot["visitors"] != 2.0 || tot["returning_visitors"] != 0.0 {
			t.Errorf("totals %v", tot)
		}
		for dim, want := range map[string]string{
			"pages":       "/app/one 1 1, /about 1 1, /granted 1 1, / 1 0, /last 1 0, /no-referrer 1 0",
			"entry-pages": "/about 1 1, /granted 1 1, / 1 0, /last 1 0, /no-referrer 1 0",
			"referrers":   " 4 2, search.test 1 0",
			"sources":     "news 1 0",
			"mediums":     "email 1 0",
			"campaigns":   "",
			"countries":   "IN 6 2",
			"devices":     "desktop 5 2, mobile 1 0",
			"browsers":    "Chrome 5 2, Safari 1 0",
		} {
			got := strings.Split(flat(get(t, path+"/"+dim)), ", ")
			exp := strings.Split(want, ", ")
			if !sameSet(got, exp) {
				t.Errorf("%s: %q, want %q", dim, got, exp)
			}
		}
		if a := flat(get(t, path+"/actions")); !strings.Contains(a, "signed-up 1 0") || !strings.Contains(a, "early /about 1 1") {
			t.Errorf("actions %s", a)
		}
		if m := get(t, path+"/pages?limit=2"); len(m["data"].([]any)) != 2 || m["other"] != 4.0 {
			t.Errorf("limited: %v", m)
		}
		if code, m := vera.json(t, "GET", "/v1/sites/"+id, nil); code != 200 || m["last_visit_at"] == nil {
			t.Errorf("last visit: %d %v", code, m)
		} else if m["visits_spike_at"] == nil { // P2-6: from the collector through Kafka and the processor's own role
			t.Errorf("no notice of the spike: %v", m)
		}
	})

	w := &kafka.Writer{Addr: kafka.TCP(e.brokers...), Topic: visit.Topic, Balancer: &kafka.Hash{}, BatchTimeout: 5 * time.Millisecond}
	defer func() { _ = w.Close() }()
	send := func(t *testing.T, at time.Time, page, who string, fresh bool) {
		t.Helper()
		v := visit.Event{Version: 1, ID: uuid.NewString(), Key: key, Time: at, Type: visit.PageView, Host: "visits.test", Path: page,
			Device: "desktop", Browser: "Firefox", Entry: true, New: fresh}
		if who != "" {
			v.Visitor = visit.VisitorHash(key, who)
		}
		b, _ := json.Marshal(v)
		if err := w.WriteMessages(ctx, kafka.Message{Key: []byte(key), Value: b}); err != nil {
			t.Fatal(err)
		}
	}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	day := func(n int) string { return today.AddDate(0, 0, -n).Format(time.DateOnly) }

	t.Run("phase 14.2: periods", func(t *testing.T) {
		// Anna came for the first time two days ago and again yesterday; Ben's cookie is from before.
		send(t, today.AddDate(0, 0, -2).Add(23*time.Hour), "/", "anna", true)
		send(t, today.AddDate(0, 0, -1).Add(time.Hour), "/", "anna", false)
		send(t, today.AddDate(0, 0, -1).Add(time.Hour), "/b", "ben", false)
		waitFor(t, "15 visits", func() bool { return count(`SELECT count(*) FROM site_events WHERE site_id = $1`, id) == 15 })
		numbers := func(m map[string]any) []any {
			x := m["totals"].(map[string]any)
			return []any{x["page_views"], x["visitors"], x["returning_visitors"]}
		}
		for q, want := range map[string][]any{
			"?from=" + day(2) + "&to=" + day(1): {3.0, 2.0, 1.0}, // Anna once, and new in this period
			"?from=" + day(1) + "&to=" + day(1): {2.0, 2.0, 2.0},
			"?to=" + day(-5):                    {9.0, 4.0, 1.0}, // the future is left out
		} {
			if got := numbers(get(t, path+q)); !reflect.DeepEqual(got, want) {
				t.Errorf("%s: %v, want %v", q, got, want)
			}
		}
		// Totals of a day whose single visits are gone.
		if _, err := e.pool.Exec(ctx, `INSERT INTO site_daily (site_id, day, dimension, value, rest, views, visitors, new_visitors) VALUES
			($1, $2, 'total', '', false, 100, 30, 12), ($1, $2, 'page', '/', false, 60, 20, 0), ($1, $2, 'page', '', true, 40, 15, 0)`,
			id, today.AddDate(0, 0, -20)); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "daily totals", func() bool {
			return count(`SELECT count(*) FROM site_daily WHERE site_id = $1 AND dimension = 'total'`, id) == 4
		})
		m := get(t, path+"?from="+day(20))
		tot := m["totals"].(map[string]any)
		if tot["page_views"] != 109.0 || tot["visitors"] != nil || tot["returning_visitors"] != nil || len(m["days"].([]any)) != 21 ||
			fmt.Sprintf("%.4f", tot["visitors_per_day"]) != fmt.Sprintf("%.4f", 35.0/21) { // 30 + 1 + 2 + 2
			t.Errorf("long period: %v", tot)
		}
		// Days before the first visit do not lower the average.
		if x := get(t, path+"?from="+day(60))["totals"].(map[string]any); x["visitors_per_day"] != tot["visitors_per_day"] {
			t.Errorf("average with days before the first visit: %v, without %v", x, tot)
		}
		a, b := get(t, path+"/pages?from="+day(20))["data"].([]any)[0], get(t, path+"/pages?from="+day(60))["data"].([]any)[0]
		if !reflect.DeepEqual(a, b) {
			t.Errorf("average of a page: %v and %v", a, b)
		}
		if first := m["days"].([]any)[0].(map[string]any); first["visitors"] != 30.0 || first["returning_visitors"] != 18.0 {
			t.Errorf("first day: %v", first)
		}
		if got := numbers(get(t, path+"?from="+day(20)+"&to="+day(20))); !reflect.DeepEqual(got, []any{100.0, 30.0, 18.0}) {
			t.Errorf("one old day: %v", got)
		}
		pages := get(t, path+"/pages?limit=1&from="+day(20))
		if x := pages["data"].([]any)[0].(map[string]any); x["value"] != "/" || x["count"] != 63.0 || x["visitors"] != nil || pages["other"] != 46.0 {
			t.Errorf("pages of the long period: %v", pages)
		}
		for _, bad := range []string{"?from=2026-13-01", "?from=yesterday", "?from=" + day(0) + "&to=" + day(1), "?from=" + day(400), "?days=3"} {
			if code, _ := vera.json(t, "GET", path+bad, nil); code != 400 {
				t.Errorf("%s: %d", bad, code)
			}
		}
		if code, _ := vera.json(t, "GET", path+"/pages?limit=0", nil); code != 400 {
			t.Errorf("limit 0: %d", code)
		}
		if code, _ := vera.json(t, "GET", path+"/visitors", nil); code != 404 {
			t.Errorf("unknown statistic: %d", code)
		}
	})

	t.Run("phase 14.2: a new time zone moves the days", func(t *testing.T) {
		// 23:00 UTC is the next day in Kolkata.
		if code, m := vera.json(t, "PATCH", "/v1/sites/"+id, map[string]any{"time_zone": "Asia/Kolkata"}); code != 200 {
			t.Fatalf("%d %v", code, m)
		}
		waitFor(t, "new totals", func() bool {
			return count(`SELECT COALESCE(sum(views), 0) FROM site_daily WHERE site_id = $1 AND dimension = 'total' AND day = $2`, id, today.AddDate(0, 0, -1)) == 3
		})
		if n := count(`SELECT count(*) FROM site_daily WHERE site_id = $1 AND day = $2`, id, today.AddDate(0, 0, -2)); n != 0 {
			t.Errorf("%d rows left on the day that is now empty", n)
		}
		if tot := get(t, path+"?from="+day(1)+"&to="+day(1))["totals"].(map[string]any); tot["page_views"] != 3.0 || tot["visitors"] != 2.0 {
			t.Errorf("%v", tot)
		}
	})

	t.Run("phase 14.2: nothing that identifies a visitor", func(t *testing.T) {
		var dump string
		if err := e.pool.QueryRow(ctx, `SELECT (SELECT string_agg(e::text, E'\n') FROM site_events e) || (SELECT string_agg(d::text, E'\n') FROM site_daily d)`).Scan(&dump); err != nil {
			t.Fatal(err)
		}
		logs, err := proc.Logs(ctx)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(logs)
		for what, text := range map[string]string{"the database": dump, "the processor's log": string(bytes.ToValidUTF8(b, nil))} {
			for _, never := range []string{"secret", "token", "Mozilla", "172.", "192.168.", "anna"} {
				if strings.Contains(text, never) {
					t.Errorf("%s contains %q", what, never)
				}
			}
		}
	})

	t.Run("phase 14.2: others see and delete nothing", func(t *testing.T) {
		before := count(`SELECT count(*) FROM site_events`)
		for _, c := range [][2]string{{"GET", path}, {"GET", path + "/pages"}, {"DELETE", path}} {
			if code, m := victor.json(t, c[0], c[1], nil); code != 404 {
				t.Errorf("%v as another user: %d %v", c, code, m)
			}
		}
		if n := count(`SELECT count(*) FROM site_events`); n != before {
			t.Errorf("%d visits, before %d", n, before)
		}
	})

	t.Run("phase 14.3: only admins see the demo analytics", func(t *testing.T) {
		if _, err := e.auth.CreateUser(ctx, "operator@example.com", userPassword, "admin"); err != nil {
			t.Fatal(err)
		}
		admin := e.login(t, "operator@example.com")
		for _, p := range []string{"/v1/demo/metrics/overview", "/v1/demo/metrics/events", "/v1/demo/metrics/regions", "/v1/demo/errors", "/v1/demo/anomalies"} {
			if code, _ := victor.json(t, "GET", p, nil); code != 403 {
				t.Errorf("%s as a user: %d", p, code)
			}
			if code, m := admin.json(t, "GET", p, nil); code != 200 {
				t.Errorf("%s as an admin: %d %v", p, code, m)
			}
		}
	})

	if perDay, _ := strconv.Atoi(os.Getenv("VISITS_PER_DAY")); perDay > 0 {
		t.Run("phase 14.2: how long large statistics take", func(t *testing.T) {
			big := "/v1/sites/" + vera.addSite(t, "http://other2.test/")
			if _, err := e.pool.Exec(ctx, `INSERT INTO site_events (event_id, site_id, at, kind, path, entry, referrer, device, browser, country, visitor)
				SELECT gen_random_uuid(), $1, now() - (random() * 6) * interval '1 day', 'pageview', '/products/item-' || floor(3000 * random() * random() * random()),
				       random() < 0.3, 'site-' || floor(300 * random() * random()), 'desktop', 'Chrome', 'DE',
				       CASE WHEN random() < 0.7 THEN decode(md5(floor(random() * $2)::text), 'hex') END
				  FROM generate_series(1, 7 * $2::int)`, strings.TrimPrefix(big, "/v1/sites/"), perDay); err != nil {
				t.Fatal(err)
			}
			for _, c := range [][2]string{{"GET", big + "/stats"}, {"GET", big + "/stats/pages"}, {"GET", big + "/stats/referrers"},
				{"GET", big + "/stats/devices"}, {"DELETE", big + "/stats"}} {
				start := time.Now()
				code, _ := vera.json(t, c[0], c[1], nil)
				t.Logf("%d visits: %s %s: %d in %s", 7*perDay, c[0], strings.TrimPrefix(c[1], big), code, time.Since(start).Round(time.Millisecond))
			}
		})
	}

	t.Run("phase 14.2: deletion", func(t *testing.T) {
		rows := func() int {
			return count(`SELECT (SELECT count(*) FROM site_events WHERE site_id = $1) + (SELECT count(*) FROM site_daily WHERE site_id = $1)
				+ (SELECT count(*) FROM site_days_changed WHERE site_id = $1)`, id)
		}
		if code, m := vera.json(t, "DELETE", path, nil); code != 204 {
			t.Fatalf("%d %v", code, m)
		}
		if n := rows(); n != 0 {
			t.Errorf("%d rows left", n)
		}
		if _, m := vera.json(t, "GET", "/v1/sites/"+id, nil); m["last_visit_at"] != nil || m["visits_spike_at"] != nil {
			t.Errorf("last visit %v, spike %v", m["last_visit_at"], m["visits_spike_at"])
		}
		send(t, time.Now(), "/new", "anna", false)
		waitFor(t, "a visit after the deletion", func() bool { return rows() > 0 })
		if m := get(t, path); m["totals"].(map[string]any)["page_views"] != 1.0 {
			t.Errorf("%v", m)
		}
		if code, m := vera.json(t, "DELETE", "/v1/sites/"+id, nil); code != 204 {
			t.Fatalf("%d %v", code, m)
		}
		if n := rows(); n != 0 {
			t.Errorf("%d rows of a deleted website", n)
		}

		// An account takes its websites and their visits with it.
		id = vera.addSite(t, "http://visits.test/")
		if err := e.pool.QueryRow(ctx, `SELECT tracking_key FROM sites WHERE site_id = $1`, id).Scan(&key); err != nil {
			t.Fatal(err)
		}
		send(t, time.Now(), "/new", "anna", false)
		waitFor(t, "a visit of the new website", func() bool { return rows() > 0 })
		var user string
		if err := e.pool.QueryRow(ctx, `SELECT user_id::text FROM users WHERE email = 'vera@example.com'`).Scan(&user); err != nil {
			t.Fatal(err)
		}
		if _, err := auth.NewPostgres(e.pool).DeleteUser(ctx, user, "test"); err != nil {
			t.Fatal(err)
		}
		if n := rows(); n != 0 {
			t.Errorf("%d rows of a deleted account", n)
		}
	})
}

func sameSet(a, b []string) bool {
	n := map[string]int{}
	for _, x := range a {
		n[x]++
	}
	for _, x := range b {
		n[x]--
	}
	for _, v := range n {
		if v != 0 {
			return false
		}
	}
	return true
}
