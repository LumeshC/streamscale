// Phase 15.2 end-to-end: regular checks through the egress proxy, outages, uptime and the weekly report.
package e2e_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/sites"
	"github.com/LumeshC/streamscale/pkg/netguard"
)

const checkEvery = 2 * time.Second // three missed checks, 6 s, are a gap

func phase152Subtests(t *testing.T, ctx context.Context, e *xenv) {
	for _, u := range []string{"olga", "wim"} {
		if _, err := e.auth.CreateUser(ctx, u+"@example.com", userPassword, "user"); err != nil {
			t.Fatal(err)
		}
	}
	// watch runs two monitors, as with two API processes, until the returned function is called.
	watch := func(t *testing.T, references ...string) (stop func()) {
		t.Helper()
		runCtx, cancel := context.WithCancel(ctx)
		var wg sync.WaitGroup
		for range 2 {
			p, err := sites.NewProber(e.visitProxy, references, netguard.DefaultPolicy())
			if err != nil {
				t.Fatal(err)
			}
			p.Repeat = 100 * time.Millisecond
			m := &sites.Monitor{Store: e.siteStore, Prober: p, Policy: netguard.DefaultPolicy(), Every: checkEvery,
				Tick: 100 * time.Millisecond, Pages: 10, Timeout: time.Minute, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
			wg.Go(func() { m.Run(runCtx) })
		}
		var once sync.Once
		stop = func() { once.Do(func() { cancel(); wg.Wait() }) }
		t.Cleanup(stop)
		return stop
	}
	answer := func(t *testing.T, state string) {
		t.Helper()
		res, err := http.Get(e.fixURL + "/watch?state=" + state)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
	}
	reliability := func(t *testing.T, s *session, site string) (m map[string]any) {
		t.Helper()
		code, m := s.json(t, "GET", "/v1/sites/"+site+"/reliability", nil)
		if code != 200 {
			t.Fatalf("reliability: %d %v", code, m)
		}
		return m
	}
	until := func(t *testing.T, s *session, site, state string) map[string]any {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			m := reliability(t, s, site)
			if m["monitoring"].(map[string]any)["state"] == state {
				return m
			}
			if time.Now().After(deadline) {
				t.Fatalf("never %s: %v", state, m["monitoring"])
			}
		}
	}
	set := func(t *testing.T, s *session, site string, on bool) map[string]any {
		t.Helper()
		code, m := s.json(t, "PATCH", "/v1/sites/"+site, map[string]any{"monitoring": on})
		if code != 200 {
			t.Fatalf("monitoring %v: %d %v", on, code, m)
		}
		return m["monitoring"].(map[string]any)
	}
	var site string

	t.Run("phase 15.2: nothing is checked unless the owner wants it", func(t *testing.T) {
		olga, wim := e.login(t, "olga@example.com"), e.login(t, "wim@example.com")
		site = olga.addSite(t, "http://watch.test/")
		stop := watch(t)
		time.Sleep(3 * checkEvery / 2)
		stop()
		m := reliability(t, olga, site)
		if m["monitoring"].(map[string]any)["state"] != "off" || len(m["outages"].([]any)) != 0 || e.fetches(t, "watch.test/") != 0 {
			t.Errorf("a new website: %v", m)
		}
		for _, r := range [][2]string{{"GET", "/reliability"}, {"GET", "/weeks"}, {"PATCH", ""}} {
			var body any
			if r[0] == "PATCH" {
				body = map[string]any{"monitoring": true}
			}
			if code, _ := wim.json(t, r[0], "/v1/sites/"+site+r[1], body); code != 404 {
				t.Errorf("somebody else: %v: %d", r, code)
			}
		}
		if code, _ := olga.json(t, "GET", "/v1/sites/"+site+"/reliability?period=1y", nil); code != 400 {
			t.Errorf("unknown period: %d", code)
		}
	})

	t.Run("phase 15.2: an outage begins and ends; a refusal, a redirect inside and a pause are none", func(t *testing.T) {
		olga := e.login(t, "olga@example.com")
		if m := set(t, olga, site, true); m["state"] != "starting" || m["next_report_at"] == nil {
			t.Errorf("switched on: %v", m)
		}
		stop := watch(t)
		m := until(t, olga, site, "up")
		if v := m["monitoring"].(map[string]any); v["http_status"] != 200.0 || v["response_ms"] == nil {
			t.Errorf("up: %v", v)
		}
		answer(t, "403")
		if v := until(t, olga, site, "unknown")["monitoring"].(map[string]any); v["error_code"] != "http_403" {
			t.Errorf("refused: %v", v)
		}
		answer(t, "private")
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			v := reliability(t, olga, site)["monitoring"].(map[string]any)
			if v["error_code"] == "blocked_destination" && v["state"] == "unknown" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("redirect to a private address: %v", v)
			}
		}
		if m := reliability(t, olga, site); len(m["outages"].([]any)) != 0 {
			t.Errorf("outages without a failure: %v", m["outages"])
		}

		answer(t, "503")
		v := until(t, olga, site, "down")["monitoring"].(map[string]any)
		if v["error_code"] != "http_503" || v["down_since"] == nil {
			t.Errorf("down: %v", v)
		}
		time.Sleep(2 * checkEvery)
		answer(t, "ok")
		out := until(t, olga, site, "up")["outages"].([]any)
		if len(out) != 1 {
			t.Fatalf("outages %v", out)
		}
		if o := out[0].(map[string]any); o["ended_at"] == nil || o["end_known"] != true || o["http_status"] != 503.0 || o["checks"].(float64) < 2 {
			t.Errorf("outage %v", o)
		}

		// StreamScale stops in the middle of an outage and comes back after the website did.
		answer(t, "503")
		until(t, olga, site, "down")
		stop()
		until(t, olga, site, "not_checked")
		answer(t, "ok")
		watch(t)
		out = until(t, olga, site, "up")["outages"].([]any)
		if len(out) != 2 {
			t.Fatalf("outages %v", out)
		}
		if o := out[0].(map[string]any); o["end_known"] != false || o["ended_at"] != o["last_down_at"] {
			t.Errorf("an outage whose end nobody saw: %v", o)
		}

		// A page that answers, but with something else than the owner expects.
		if code, _ := olga.json(t, "PATCH", "/v1/sites/"+site, map[string]any{"expected_text": " x "}); code != 400 {
			t.Errorf("one letter as expected text: %d", code)
		}
		if code, m := olga.json(t, "PATCH", "/v1/sites/"+site, map[string]any{"expected_text": "WATCHED"}); code != 200 || m["expected_text"] != "WATCHED" {
			t.Fatalf("expected text: %d %v", code, m)
		}
		time.Sleep(checkEvery)
		until(t, olga, site, "up")
		answer(t, "sorry")
		if v := until(t, olga, site, "down")["monitoring"].(map[string]any); v["error_code"] != "text_missing" {
			t.Errorf("out of order: %v", v)
		}
		if _, m := olga.json(t, "PATCH", "/v1/sites/"+site, map[string]any{"expected_text": ""}); m["expected_text"] != nil {
			t.Errorf("no more text: %v", m)
		}
		until(t, olga, site, "up")
		answer(t, "ok")

		// Two processes: every check was made once, in its rhythm.
		var doubles, checks int
		if err := e.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE at - before < interval '1 second'), count(*)
			FROM (SELECT at, lag(at) OVER (ORDER BY at) AS before FROM site_checks WHERE site_id = $1) c`, site).Scan(&doubles, &checks); err != nil ||
			doubles > 2 || checks < 8 { // a new expected text is checked at once
			t.Errorf("%d of %d checks too early (%v)", doubles, checks, err)
		}

		// Switched off during an outage: no more checks, and the outage has an unknown end.
		answer(t, "503")
		until(t, olga, site, "down")
		set(t, olga, site, false)
		before := e.fetches(t, "watch.test/")
		time.Sleep(3 * checkEvery / 2)
		if n := e.fetches(t, "watch.test/"); n > before+1 { // the repetition of a running check may still come
			t.Errorf("%d checks after they were switched off", n-before)
		}
		m = reliability(t, olga, site)
		if o := m["outages"].([]any)[0].(map[string]any); m["monitoring"].(map[string]any)["state"] != "off" || o["ended_at"] == nil || o["end_known"] != false {
			t.Errorf("switched off: %v", m)
		}
		possible := m["uptime"].(map[string]any)["24h"].(map[string]any)["possible"]
		time.Sleep(2 * checkEvery)
		if again := reliability(t, olga, site)["uptime"].(map[string]any)["24h"].(map[string]any)["possible"]; again != possible {
			t.Errorf("possible checks grow while they are switched off: %v, then %v", possible, again)
		}
		answer(t, "ok")
	})

	t.Run("phase 15.2: StreamScale's own lost connection is no outage, a website that is gone is one", func(t *testing.T) {
		olga := e.login(t, "olga@example.com")
		gone := olga.addSite(t, "http://gone.invalid-host.test/")
		set(t, olga, gone, true)
		stop := watch(t, "http://nowhere.invalid-host.test/") // the reference does not answer either
		if m := until(t, olga, gone, "unknown"); m["monitoring"].(map[string]any)["error_code"] != "no_connection" || len(m["outages"].([]any)) != 0 {
			t.Errorf("offline: %v", m)
		}
		stop()
		stop = watch(t, "http://other.test/")
		m := until(t, olga, gone, "down")
		stop()
		t.Logf("a website that is gone: %v", m["monitoring"].(map[string]any)["error_code"])
		if len(m["outages"].([]any)) != 1 {
			t.Errorf("outages %v", m["outages"])
		}
		if code, _ := olga.json(t, "DELETE", "/v1/sites/"+gone, nil); code != 204 {
			t.Errorf("delete: %d", code)
		}
		var left int
		if err := e.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM site_monitors WHERE site_id = $1) +
			(SELECT count(*) FROM site_checks WHERE site_id = $1) + (SELECT count(*) FROM site_outages WHERE site_id = $1)`, gone).Scan(&left); err != nil || left != 0 {
			t.Errorf("%d rows of a deleted website (%v)", left, err)
		}
	})

	t.Run("phase 15.2: one weekly report, summed up and compared", func(t *testing.T) {
		olga := e.login(t, "olga@example.com")
		set(t, olga, site, true)
		for _, zone := range []string{"Pacific/Auckland", "America/Los_Angeles", "Asia/Kolkata"} {
			code, m := olga.json(t, "PATCH", "/v1/sites/"+site, map[string]any{"time_zone": zone})
			if code != 200 {
				t.Fatalf("%d %v", code, m)
			}
			loc, _ := time.LoadLocation(zone)
			next, _ := time.Parse(time.RFC3339, m["monitoring"].(map[string]any)["next_report_at"].(string))
			if l := next.In(loc); l.Weekday() != time.Monday || l.Hour() < 3 || l.Hour() > 4 || time.Until(next) < 24*time.Hour {
				t.Errorf("next report in %s: %v", zone, l)
			}
		}
		olga.waitReport(t, olga.startReport(t, site, 7), time.Minute)
		// Two weeks of checks every 5 minutes are too many for the test's rhythm of 2 s; every hour is enough: the week before
		// last without a failure, last week with 2 of 168 failed, and twice as slow.
		if _, err := e.pool.Exec(ctx, `WITH w AS (SELECT (date_trunc('week', now() AT TIME ZONE 'Asia/Kolkata') - interval '14 days') AT TIME ZONE 'Asia/Kolkata' AS from_at),
			c AS (SELECT w.from_at + i * interval '1 hour' AS at, i FROM w, generate_series(0, 335) i),
			o AS (INSERT INTO site_outages (site_id, started_at, last_down_at, ended_at, end_known, checks)
				SELECT $1, from_at + interval '200 hours', from_at + interval '201 hours', from_at + interval '202 hours', true, 2 FROM w)
			INSERT INTO site_checks (site_id, at, result, response_ms)
			SELECT $1, at, CASE WHEN i IN (200, 201) THEN 'down' ELSE 'up' END, CASE WHEN i IN (200, 201) THEN NULL WHEN i < 168 THEN 300 ELSE 600 END FROM c`, site); err != nil {
			t.Fatal(err)
		}
		reports := func() (n int) {
			if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM site_reports WHERE site_id = $1`, site).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		had := reports()
		if _, err := e.pool.Exec(ctx, `UPDATE site_monitors SET next_report_at = now() - interval '1 minute' WHERE site_id = $1`, site); err != nil {
			t.Fatal(err)
		}
		stop := watch(t)
		var week map[string]any
		for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			code, m := olga.json(t, "GET", "/v1/sites/"+site+"/weeks", nil)
			if code != 200 {
				t.Fatalf("weeks: %d %v", code, m)
			}
			if d := m["data"].([]any); len(d) == 1 && d[0].(map[string]any)["digest"] != nil {
				week = d[0].(map[string]any)
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("no summary: %v", m)
			}
		}
		stop()
		watch(t) // a restart makes no second one
		time.Sleep(checkEvery)
		if n := reports(); n != had+1 {
			t.Errorf("%d weekly reports", n-had)
		}
		zone, _ := time.LoadLocation("Asia/Kolkata")
		from, _ := time.Parse(time.RFC3339, week["from"].(string))
		to, _ := time.Parse(time.RFC3339, week["to"].(string))
		if l := from.In(zone); l.Weekday() != time.Monday || l.Hour() != 0 || l.Minute() != 0 || to.Sub(from) != 7*24*time.Hour || to.After(time.Now()) {
			t.Errorf("week %v to %v", l, to)
		}
		d := week["digest"].(map[string]any)
		up, before, rep := d["uptime"].(map[string]any), d["before"].(map[string]any), d["report"].(map[string]any)
		if up["up"] != 166.0 || up["down"] != 2.0 || up["response_ms"] != 600.0 || before["up"] != 168.0 || before["down"] != 0.0 ||
			d["outages"] != 1.0 || d["down_seconds"] != 7200.0 {
			t.Errorf("summary %v", d)
		}
		if rep["status"] != "completed" || rep["checked_pages"] != 2.0 || rep["compared_with"] == nil || rep["new"] != 0.0 {
			t.Errorf("its report %v", rep)
		}
		var changes string
		for _, v := range d["changes"].([]any) {
			c := v.(map[string]any)
			changes += fmt.Sprintf("%v %v;", c["item"], c["change"])
		}
		if changes != "uptime worse;response worse;" {
			t.Errorf("changes %q: %v", changes, d["changes"])
		}
		var limit int
		var next time.Time
		if err := e.pool.QueryRow(ctx, `SELECT r.page_limit, m.next_report_at FROM site_reports r JOIN site_monitors m USING (site_id)
			WHERE r.report_id = $1`, week["report_id"]).Scan(&limit, &next); err != nil {
			t.Fatal(err)
		}
		if l := next.In(zone); limit != 7 || l.Weekday() != time.Monday || l.Hour() < 3 || l.Hour() > 4 || !next.After(time.Now()) {
			t.Errorf("page limit %d, next one %v", limit, l)
		}

		// A report of the owner's is running: the weekly one waits.
		answer(t, "ok")
		busy := olga.addSite(t, "http://big.test/")
		set(t, olga, busy, true)
		running := olga.startReport(t, busy, 400)
		if _, err := e.pool.Exec(ctx, `UPDATE site_monitors SET next_report_at = now() - interval '1 minute' WHERE site_id = $1`, busy); err != nil {
			t.Fatal(err)
		}
		time.Sleep(checkEvery)
		var waits bool
		if err := e.pool.QueryRow(ctx, `SELECT m.next_report_at BETWEEN now() AND now() + interval '5 minutes' AND
			(SELECT count(*) FROM site_reports r WHERE r.site_id = m.site_id) = 1 FROM site_monitors m WHERE site_id = $1`, busy).Scan(&waits); err != nil || !waits {
			t.Errorf("a weekly report beside a running one (%v)", err)
		}
		if code, _ := olga.json(t, "POST", "/v1/reports/"+running+"/cancel", nil); code != 200 {
			t.Errorf("cancel: %d", code)
		}
	})
}
