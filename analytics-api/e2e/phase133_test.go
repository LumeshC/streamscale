// Phase 13.3 end-to-end: what changed since the previous report.
package e2e_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"
)

func phase133Subtests(t *testing.T, ctx context.Context, e *xenv) {
	if _, err := e.auth.CreateUser(ctx, "liam@example.com", userPassword, "user"); err != nil {
		t.Fatal(err)
	}
	t.Run("phase 13.3: a report is compared with the previous one", func(t *testing.T) {
		liam := e.login(t, "liam@example.com")
		site := liam.addSite(t, "http://relaunch.test/")
		report := func(pages int) string {
			rep := liam.startReport(t, site, pages)
			if code, _ := liam.json(t, "GET", "/v1/reports/"+rep+"/compare", nil); code != 409 {
				t.Errorf("comparison of a running report: %d", code)
			}
			if m := liam.waitReport(t, rep, 2*time.Minute); m["status"] != "completed" {
				t.Fatalf("report %v", m)
			}
			return rep
		}
		compare := func(rep string) map[string]any {
			code, m := liam.json(t, "GET", "/v1/reports/"+rep+"/compare", nil)
			if code != 200 {
				t.Fatalf("compare: %d %v", code, m)
			}
			return m
		}
		// titles returns the pages of one kind of change whose title_missing finding changed.
		titles := func(m map[string]any, change string) []string {
			out := []string{}
			for _, v := range m["findings"].(map[string]any)[change].(map[string]any)["findings"].([]any) {
				if f := v.(map[string]any); f["check"] == "title_missing" {
					out = append(out, f["url"].(string))
				}
			}
			return out
		}
		count := func(m map[string]any, change string) float64 {
			return m["findings"].(map[string]any)[change].(map[string]any)["count"].(float64)
		}

		first := report(100)
		if m := compare(first); m["previous"] != nil || m["findings"] != nil {
			t.Errorf("first report: %v", m)
		}

		second := report(100)
		m := compare(second)
		if m["previous"].(map[string]any)["report_id"] != first {
			t.Fatalf("previous: %v", m["previous"])
		}
		if got := titles(m, "new"); !slices.Equal(got, []string{"http://relaunch.test/c"}) {
			t.Errorf("new: %v", got)
		}
		if got := titles(m, "resolved"); !slices.Equal(got, []string{"http://relaunch.test/a"}) {
			t.Errorf("resolved: %v", got)
		}
		if count(m, "first_checked") != 0 || count(m, "not_checked_again") != 0 || m["unchanged"].(float64) == 0 {
			t.Errorf("both reports read everything: %v", m)
		}
		for field, want := range map[string]string{"added_pages": "http://relaunch.test/d", "removed_pages": "http://relaunch.test/b"} {
			if p := m[field].(map[string]any); p["count"] != 1.0 || p["urls"].([]any)[0] != want {
				t.Errorf("%s: %v, want %s", field, p, want)
			}
		}

		// The start page only: nothing may be called resolved, no page may be called removed.
		m = compare(report(1))
		if count(m, "resolved") != 0 || count(m, "new") != 0 || count(m, "not_checked_again") == 0 || m["removed_pages"] != nil {
			t.Errorf("partial report: %v", m)
		}

		// A cancelled report is never what later ones are compared with.
		cancelled := liam.startReport(t, site, 100)
		liam.json(t, "POST", "/v1/reports/"+cancelled+"/cancel", nil)
		if prev := compare(report(100))["previous"].(map[string]any); prev["status"] != "completed" || prev["page_limit"] != 1.0 {
			t.Errorf("previous: %v", prev)
		}

		alice := e.login(t, "alice@example.com")
		if code, _ := alice.json(t, "GET", "/v1/reports/"+second+"/compare", nil); code != 404 {
			t.Errorf("comparison as another user: %d", code)
		}
	})

	t.Run("phase 13.3: a redirect does not lead a report to private or forbidden addresses", func(t *testing.T) {
		liam := e.login(t, "liam@example.com")
		rep := liam.startReport(t, liam.addSite(t, "http://traps.test/"), 100)
		if m := liam.waitReport(t, rep, 2*time.Minute); m["end_reason"] != "all_pages_read" {
			t.Fatalf("report %v", m)
		}
		pages := liam.reportPages(t, rep, "page")
		if len(pages) != 4 { // the linked private host is another website
			t.Errorf("pages: %v", pages)
		}
		for path, want := range map[string]string{"/a": "failed", "/b": "failed", "/c": "not_read"} {
			p := pages["http://traps.test"+path]
			if p == nil || p["status"] != want || p["http_status"] == 200.0 {
				t.Errorf("%s: %v, want %s", path, p, want)
			}
			t.Logf("%s: %v %v", path, p["status"], p["error_code"])
		}
		if n := e.fetches(t, "traps.test/secret/x"); n != 0 {
			t.Errorf("a page that robots.txt forbids was fetched %d times", n)
		}
	})

	t.Run("phase 13.3: a page refused by StreamScale's own limit is read later", func(t *testing.T) {
		liam := e.login(t, "liam@example.com")
		rep := liam.startReport(t, liam.addSite(t, "http://busy.test/"), 100)
		m := liam.waitReport(t, rep, 3*time.Minute)
		if c := m["pages"].(map[string]any); m["end_reason"] != "all_pages_read" || c["read"] != 24.0 || c["failed"] != 0.0 {
			t.Errorf("report %v", m)
		}
		var refused int
		if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM site_report_findings WHERE report_id = $1 AND check_id = 'not_checked'`,
			rep).Scan(&refused); err != nil || refused != 0 {
			t.Errorf("%d pages not checked (%v)", refused, err)
		}
	})

	// What an API process leaves behind when it dies in the middle of a step: the database ends its
	// transaction, and whatever was committed has not been dispatched to Kafka.
	t.Run("phase 13.3: an API crash loses no page and repeats none", func(t *testing.T) {
		liam := e.login(t, "liam@example.com")
		rep := liam.startReport(t, liam.addSite(t, "http://speed.test/"), 100)
		killed, status := 0, "running"
		for deadline := time.Now().Add(4 * time.Minute); status == "running"; {
			if time.Now().After(deadline) {
				t.Fatalf("report still running after %d crashes", killed)
			}
			if killed < 15 {
				var n int
				if err := e.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE pg_terminate_backend(pid)) FROM pg_stat_activity
					WHERE pid <> pg_backend_pid() AND xact_start IS NOT NULL AND query LIKE '%site_report_pages%'`).Scan(&n); err != nil {
					t.Fatal(err)
				}
				killed += n
			}
			if err := e.pool.QueryRow(ctx, `SELECT status FROM site_reports WHERE report_id = $1`, rep).Scan(&status); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Millisecond)
		}
		if killed == 0 {
			t.Fatal("no step was interrupted")
		}
		t.Logf("%d steps interrupted", killed)
		done := liam.waitReport(t, rep, time.Second)
		if c := done["pages"].(map[string]any); done["end_reason"] != "all_pages_read" || c["read"] != 100.0 || c["found"] != 100.0 {
			t.Fatalf("after the crashes: %v", done)
		}
		for i := 1; i < 100; i++ {
			if n := e.fetches(t, fmt.Sprintf("speed.test/p/%d", i)); n != 1 {
				t.Errorf("page %d fetched %d times", i, n)
			}
		}
	})
}
