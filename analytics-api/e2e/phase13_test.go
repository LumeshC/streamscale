// Phase 13.1 end-to-end: website reports (one read per page, limits, other users, cancel, time
// limit, worker crash, account deletion) against whole fixture websites.
package e2e_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/auth"
)

// Websites of the fixture server (testdata/fixture-server/sites.go).
var siteHosts = []string{"shop.test", "www.shop.test", "other.test", "big.test", "down.test", "faults.test", "good.test",
	"relaunch.test", "speed.test", "traps.test", "busy.test", "visits.test", "insight.test", "watch.test", "rules.test", "expired.test"}

func (s *session) addSite(t *testing.T, url string) string {
	t.Helper()
	code, m := s.json(t, "POST", "/v1/sites", map[string]any{"url": url, "authorized": true})
	if code != 201 {
		t.Fatalf("add site %s: %d %v", url, code, m)
	}
	// P0-2: these tests are about reports and checks, so their websites count as verified. Verification itself
	// is tested in p0_sites_test.go.
	if _, err := s.e.pool.Exec(context.Background(), `UPDATE site_verifications v SET verified_at = now(), method = 'file'
		FROM sites s WHERE s.site_id = $1 AND v.owner = s.owner AND v.host = s.host AND v.verified_at IS NULL`,
		m["site_id"]); err != nil {
		t.Fatal(err)
	}
	return m["site_id"].(string)
}

func (s *session) startReport(t *testing.T, site string, pages int) string {
	t.Helper()
	code, m := s.json(t, "POST", "/v1/sites/"+site+"/reports", map[string]any{"page_limit": pages})
	if code != 202 || m["status"] != "running" {
		t.Fatalf("start report: %d %v", code, m)
	}
	return m["report_id"].(string)
}

func (s *session) waitReport(t *testing.T, id string, timeout time.Duration) map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		_, m := s.json(t, "GET", "/v1/reports/"+id, nil)
		if m["status"] != "running" {
			return m
		}
		if time.Now().After(deadline) {
			t.Fatalf("report still running: %v", m)
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// reportPages returns a report's addresses of one kind by URL, read in small pages.
func (s *session) reportPages(t *testing.T, id, kind string) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	cursor := ""
	for {
		code, m := s.json(t, "GET", "/v1/reports/"+id+"/pages?limit=7&kind="+kind+cursor, nil)
		if code != 200 {
			t.Fatalf("pages: %d %v", code, m)
		}
		for _, v := range m["data"].([]any) {
			p := v.(map[string]any)
			u := p["url"].(string)
			if out[u] != nil {
				t.Fatalf("%s listed twice", u)
			}
			out[u] = p
		}
		next, _ := m["page"].(map[string]any)["next_cursor"].(string)
		if next == "" {
			return out
		}
		cursor = "&cursor=" + next
	}
}

func phase13Subtests(t *testing.T, ctx context.Context, e *xenv) {
	users := map[string]*auth.User{}
	for _, n := range []string{"hana", "ivan", "judy"} {
		u, err := e.auth.CreateUser(ctx, n+"@example.com", userPassword, "user")
		if err != nil {
			t.Fatal(err)
		}
		users[n] = u
	}
	deadLetters := func() (n int) {
		if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM dead_letters`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// purged waits until nothing of the reports' extraction jobs is left.
	// A page that a worker held when its report ended goes after the worker's lease (60 s here).
	purged := func(t *testing.T) {
		t.Helper()
		deadline := time.Now().Add(100 * time.Second)
		for {
			var jobs, results int
			if err := e.pool.QueryRow(ctx, `SELECT count(*), (SELECT count(*) FROM extraction_results r
				JOIN extraction_jobs j USING (job_id) WHERE j.purpose = 'site_report')
				FROM extraction_jobs WHERE purpose = 'site_report'`).Scan(&jobs, &results); err != nil {
				t.Fatal(err)
			}
			if jobs == 0 && results == 0 {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("not purged: %d jobs, %d results", jobs, results)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}

	t.Run("phase 13.1: a report reads the whole website once and only the website", func(t *testing.T) {
		hana, ivan := e.login(t, "hana@example.com"), e.login(t, "ivan@example.com")
		before := deadLetters()
		site := hana.addSite(t, "http://www.shop.test/start")
		if code, m := hana.json(t, "POST", "/v1/sites", map[string]any{"url": "http://shop.test", "authorized": true}); code != 409 {
			t.Fatalf("same website twice: %d %v", code, m)
		}
		rep := hana.startReport(t, site, 100)
		if code, _ := hana.json(t, "POST", "/v1/sites/"+site+"/reports", nil); code != 409 {
			t.Fatalf("second report at once: %d", code)
		}

		// Another user sees and changes nothing.
		for _, c := range [][2]string{{"GET", "/v1/sites/" + site}, {"DELETE", "/v1/sites/" + site},
			{"GET", "/v1/sites/" + site + "/reports"}, {"POST", "/v1/sites/" + site + "/reports"}, {"GET", "/v1/reports/" + rep},
			{"GET", "/v1/reports/" + rep + "/pages"}, {"POST", "/v1/reports/" + rep + "/cancel"}, {"GET", "/v1/sites/nonsense"}} {
			if code, m := ivan.json(t, c[0], c[1], nil); code != 404 {
				t.Errorf("%s %s as another user: %d %v", c[0], c[1], code, m)
			}
		}

		done := hana.waitReport(t, rep, 3*time.Minute)
		if done["status"] != "completed" || done["end_reason"] != "all_pages_read" || done["host"] != "shop.test" || done["truncated"] != true {
			t.Fatalf("report %v", done)
		}
		pages := hana.reportPages(t, rep, "page")
		want := map[string]string{"http://shop.test/": "read", "http://shop.test/about": "read", "http://shop.test/team": "read",
			"http://shop.test/new": "read", "http://shop.test/old": "redirect", "http://shop.test/out": "external",
			"http://shop.test/missing": "failed", "http://shop.test/broken": "failed", "http://shop.test/private/x": "not_read",
			"http://shop.test/only-in-map": "read", "http://www.shop.test/start": "redirect"}
		for i := range 20 { // the endless calendar stops after 20 variants
			want[fmt.Sprintf("http://shop.test/calendar?day=%d", i)] = "read"
		}
		for u, st := range want {
			if p := pages[u]; p == nil || p["status"] != st {
				t.Errorf("%s: %v, want %s", u, p, st)
			}
		}
		for u, p := range pages {
			if want[u] == "" {
				t.Errorf("unexpected page %s: %v", u, p)
			}
		}
		if t.Failed() {
			t.FailNow()
		}
		if p := pages["http://shop.test/missing"]; p["http_status"] != 404.0 || p["error_code"] != "not_found" || p["depth"] != 1.0 {
			t.Errorf("missing page: %v", p)
		}
		if p := pages["http://shop.test/team"]; p["depth"] != 2.0 || p["title"] != "team" || p["http_status"] != 200.0 ||
			p["bytes"].(float64) < 100 || p["fetch_ms"] == nil || p["read_at"] == nil {
			t.Errorf("team page: %v", p)
		}
		if p := pages["http://shop.test/only-in-map"]; p["depth"] != nil {
			t.Errorf("page that only the sitemap lists: %v", p)
		}
		if f := hana.reportPages(t, rep, "file"); len(f) != 1 || f["http://shop.test/brochure.pdf"] == nil {
			t.Errorf("files: %v", f)
		}
		if m := hana.reportPages(t, rep, "sitemap"); len(m) != 3 {
			t.Errorf("sitemaps: %v", m)
		}
		c := done["pages"].(map[string]any)
		if c["found"] != float64(len(want)) || c["failed"] != 2.0 || c["files"] != 1.0 || c["waiting"] != 0.0 {
			t.Errorf("counts: %v", c)
		}

		// Every page was fetched once, a failing one twice, forbidden and foreign ones never.
		for path, n := range map[string]int{"shop.test/": 1, "shop.test/about": 1, "shop.test/new": 1, "shop.test/calendar?day=7": 1,
			"shop.test/missing": 1, "shop.test/broken": 2, "shop.test/private/x": 0, "shop.test/brochure.pdf": 0,
			"shop.test/calendar?day=20": 0, "other.test/": 0, "other.test/never-follow-me": 0} {
			if got := e.fetches(t, strings.ReplaceAll(path, "?", "%3F")); got != n {
				t.Errorf("%s fetched %d times, want %d", path, got, n)
			}
		}

		// The user's own lists, documents and search do not know about it.
		for _, path := range []string{"/v1/extractions", "/v1/documents", "/v1/search?q=harbour"} {
			code, m := hana.json(t, "GET", path, nil)
			if list, _ := m["data"].([]any); code != 200 || len(list) != 0 {
				t.Errorf("%s: %d %v", path, code, m)
			}
		}
		purged(t)
		if n := deadLetters(); n != before {
			t.Errorf("a report made %d dead letters", n-before)
		}
		_, m := hana.json(t, "GET", "/v1/sites", nil)
		list := m["data"].([]any)
		if m["counts_visitors"] != true {
			t.Errorf("list with a collector: %v", m["counts_visitors"])
		}
		if len(list) != 1 || list[0].(map[string]any)["latest_report"].(map[string]any)["report_id"] != rep {
			t.Errorf("site list: %v", m)
		}
		if code, _ := hana.json(t, "DELETE", "/v1/sites/"+site, nil); code != 204 {
			t.Errorf("delete: %d", code)
		}
		if code, _ := hana.json(t, "GET", "/v1/reports/"+rep, nil); code != 404 {
			t.Errorf("report of a deleted website: %d", code)
		}
	})

	t.Run("phase 13.1: page limit, start page failure and cancel", func(t *testing.T) {
		ivan := e.login(t, "ivan@example.com")
		big := ivan.addSite(t, "http://big.test")
		for _, n := range []int{0, 501} {
			if code, _ := ivan.json(t, "POST", "/v1/sites/"+big+"/reports", map[string]any{"page_limit": n}); code != 400 {
				t.Errorf("page_limit %d: %d", n, code)
			}
		}
		rep := ivan.startReport(t, big, 15)
		done := ivan.waitReport(t, rep, 2*time.Minute)
		c := done["pages"].(map[string]any)
		if done["status"] != "completed" || done["end_reason"] != "page_limit" || c["read"] != 15.0 || c["not_read"].(float64) < 1 {
			t.Fatalf("page limit: %v", done)
		}
		for u, p := range ivan.reportPages(t, rep, "page") { // nearest first
			if p["status"] == "read" && p["depth"].(float64) > 4 {
				t.Errorf("%s read at depth %v", u, p["depth"])
			}
		}

		down := ivan.addSite(t, "http://down.test/")
		done = ivan.waitReport(t, ivan.startReport(t, down, 10), time.Minute)
		if done["status"] != "failed" || done["end_reason"] != "start_page_failed" {
			t.Fatalf("unreachable website: %v", done)
		}

		rep = ivan.startReport(t, big, 400)
		deadline := time.Now().Add(time.Minute)
		for {
			_, m := ivan.json(t, "GET", "/v1/reports/"+rep, nil)
			if m["pages"].(map[string]any)["read"].(float64) >= 3 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("no progress: %v", m)
			}
			time.Sleep(200 * time.Millisecond)
		}
		code, m := ivan.json(t, "POST", "/v1/reports/"+rep+"/cancel", nil)
		if c = m["pages"].(map[string]any); code != 200 || m["status"] != "cancelled" || c["waiting"] != 0.0 || c["read"].(float64) < 3 {
			t.Fatalf("cancel: %d %v", code, m)
		}
		if code, again := ivan.json(t, "POST", "/v1/reports/"+rep+"/cancel", nil); code != 200 || again["completed_at"] != m["completed_at"] {
			t.Fatalf("cancel twice: %d %v", code, again)
		}
		purged(t)
		_, m = ivan.json(t, "GET", "/v1/reports/"+rep, nil)
		if m["status"] != "cancelled" || m["pages"].(map[string]any)["read"] != c["read"] {
			t.Fatalf("a cancelled report changed: %v, was %v", m, c)
		}
	})

	t.Run("phase 13.1: time limit and the number of kept reports", func(t *testing.T) {
		ivan := e.login(t, "ivan@example.com")
		_, m := ivan.json(t, "GET", "/v1/sites", nil)
		big := ""
		for _, s := range m["data"].([]any) {
			if s.(map[string]any)["host"] == "big.test" {
				big = s.(map[string]any)["site_id"].(string)
			}
		}
		for range 11 {
			rep := ivan.startReport(t, big, 500)
			if _, err := e.pool.Exec(ctx, `UPDATE site_reports SET deadline_at = now() WHERE report_id = $1`, rep); err != nil {
				t.Fatal(err)
			}
			if done := ivan.waitReport(t, rep, 30*time.Second); done["status"] != "completed" || done["end_reason"] != "time_limit" {
				t.Fatalf("time limit: %v", done)
			}
		}
		if _, m := ivan.json(t, "GET", "/v1/sites/"+big+"/reports", nil); len(m["data"].([]any)) != 10 {
			t.Fatalf("%d reports kept", len(m["data"].([]any)))
		}
	})

	t.Run("phase 13.1: a worker crash loses no page", func(t *testing.T) {
		ivan := e.login(t, "ivan@example.com")
		_, m := ivan.json(t, "GET", "/v1/sites", nil)
		var big string
		for _, s := range m["data"].([]any) {
			if s.(map[string]any)["host"] == "big.test" {
				big = s.(map[string]any)["site_id"].(string)
			}
		}
		rep := ivan.startReport(t, big, 30)
		deadline := time.Now().Add(time.Minute)
		for {
			_, m := ivan.json(t, "GET", "/v1/reports/"+rep, nil)
			if m["pages"].(map[string]any)["read"].(float64) >= 5 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("no progress: %v", m)
			}
			time.Sleep(100 * time.Millisecond)
		}
		zero := time.Duration(0)
		if err := e.worker.Stop(ctx, &zero); err != nil { // SIGKILL
			t.Fatal(err)
		}
		e.worker = e.startWorker()
		done := ivan.waitReport(t, rep, 4*time.Minute)
		if c := done["pages"].(map[string]any); done["end_reason"] != "page_limit" || c["read"] != 30.0 || c["failed"] != 0.0 {
			t.Fatalf("after the crash: %v", done)
		}
	})

	t.Run("phase 13.1: deleting an account in the middle of a report", func(t *testing.T) {
		judy := e.login(t, "judy@example.com")
		site := judy.addSite(t, "http://big.test/")
		judy.startReport(t, site, 200)
		time.Sleep(2 * time.Second)
		if code, b := judy.do(t, http.MethodGet, "/v1/sites", nil, false); code != 200 {
			t.Fatalf("%d %s", code, b)
		}
		if _, err := e.auth.Store.DeleteUser(ctx, users["judy"].ID, "user_deleted"); err != nil {
			t.Fatal(err)
		}
		var left int
		if err := e.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM sites WHERE owner = $1)
			+ (SELECT count(*) FROM site_reports WHERE owner = $1)`, "user:"+users["judy"].ID).Scan(&left); err != nil || left != 0 {
			t.Fatalf("%d rows left (%v)", left, err)
		}
		purged(t)
	})
}
