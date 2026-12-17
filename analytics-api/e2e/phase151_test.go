// Phase 15.1 end-to-end: load time in a real browser, what customers look for, and how the website appears.
package e2e_test

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	tcexec "github.com/testcontainers/testcontainers-go/exec"
)

func phase151Subtests(t *testing.T, ctx context.Context, e *xenv) {
	if _, err := e.auth.CreateUser(ctx, "nina@example.com", userPassword, "user"); err != nil {
		t.Fatal(err)
	}
	e.runReports(3)
	defer e.runReports(0)
	var site string
	// measuring waits until a report has read all pages and measures.
	measuring := func(t *testing.T, s *session, rep string) {
		t.Helper()
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
			_, m := s.json(t, "GET", "/v1/reports/"+rep, nil)
			if m["measuring"] == true {
				return
			}
			if m["status"] != "running" || time.Now().After(deadline) {
				t.Fatalf("never measured: %v", m)
			}
		}
	}

	t.Run("phase 15.1: load time, customers and appearance of a website", func(t *testing.T) {
		nina := e.login(t, "nina@example.com")
		site = nina.addSite(t, "http://insight.test/")
		rep := nina.startReport(t, site, 50)
		measuring(t, nina, rep)
		done := nina.waitReport(t, rep, 4*time.Minute)
		if c := done["pages"].(map[string]any); done["status"] != "completed" || done["end_reason"] != "all_pages_read" ||
			done["measuring"] != false || c["found"] != 3.0 || c["read"] != 3.0 {
			t.Fatalf("report %v", done)
		}
		sum := done["summary"].(map[string]any)
		speed := map[string]map[string]any{}
		for _, v := range sum["speed"].([]any) {
			p := v.(map[string]any)
			speed[p["url"].(string)] = p
		}
		start, fine, unwell := speed["http://insight.test/"], speed["http://insight.test/fine"], speed["http://insight.test/unwell"]
		if len(speed) != 3 || start == nil || fine == nil || unwell == nil {
			t.Fatalf("speed %v", speed)
		}
		t.Logf("start page, phone: %v", start["phone"])
		for _, device := range []string{"phone", "desktop"} {
			s, f := start[device].(map[string]any), fine[device].(map[string]any)
			if s["lcp_ms"].(float64) < 3000 || s["cls"].(float64) <= 0.1 || s["incomplete"] != false || s["script_errors"] != 1.0 ||
				s["missing_files"] != 2.0 {
				t.Errorf("start page on a %s: %v", device, s)
			}
			if f["lcp_ms"].(float64) >= 2500 || f["cls"] != 0.0 || f["bytes"].(float64) < 400 || f["load_ms"] == nil {
				t.Errorf("good page on a %s: %v", device, f)
			}
		}
		if unwell["error_code"] != "http_503" || unwell["phone"] != nil {
			t.Errorf("page that browsers do not get: %v", unwell)
		}

		got := map[string][]string{}
		_, m := nina.json(t, "GET", "/v1/reports/"+rep+"/findings?limit=500", nil)
		for _, v := range m["data"].([]any) {
			f := v.(map[string]any)
			u, _ := f["url"].(string)
			got[f["check"].(string)] = append(got[f["check"].(string)], strings.TrimPrefix(u, "http://insight.test"))
		}
		for check, want := range map[string][]string{"phone_slow": {"/"}, "desktop_slow": {"/"}, "layout_shift": {"/"},
			"files_missing": {"/"}, "script_errors": {"/"}, "phone_overflow": {"/"}, "share_image_missing": {"/"}, "privacy_missing": {""},
			"page_heavy": nil, "contact_missing": nil, "text_thin": nil, "viewport_missing": nil} {
			if !slices.Equal(got[check], want) {
				t.Errorf("%s: %v, want %v", check, got[check], want)
			}
		}

		items := map[string]map[string]any{}
		for _, v := range sum["customers"].([]any) {
			items[v.(map[string]any)["item"].(string)] = v.(map[string]any)
		}
		for item, want := range map[string]string{"phone": "found", "email": "found", "hours": "found", "contact": "found", "form": "not_found",
			"prices": "not_found", "privacy": "not_found", "map": "not_found"} {
			if items[item]["state"] != want {
				t.Errorf("%s: %v, want %s", item, items[item], want)
			}
		}
		if items["contact"]["url"] != "http://insight.test/fine" {
			t.Errorf("contact page: %v", items["contact"])
		}
		p := sum["profile"].(map[string]any)
		if p["title"] != "Harbour shop" || p["share_title"] != "Shop by the sea" || p["share_image"] != false ||
			p["languages"].([]any)[0] != "en" || p["social"].([]any)[0] != "instagram" || p["structured_data"].([]any)[0] != "Store" {
			t.Errorf("profile %v", p)
		}

		// Nothing of what was found is stored: neither the number, the address nor parameters of files.
		var leaks int
		if err := e.pool.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM site_report_pages WHERE report_id = $1 AND facts::text ~ '5550199|captain|secret') +
			(SELECT count(*) FROM site_report_findings WHERE report_id = $1 AND details::text ~ '5550199|captain|secret') +
			(SELECT count(*) FROM site_reports WHERE report_id = $1 AND summary::text ~ '5550199|captain|secret')`, rep).Scan(&leaks); err != nil || leaks != 0 {
			t.Errorf("%d rows with personal data or secrets (%v)", leaks, err)
		}
		if pages := nina.reportPages(t, rep, "page"); len(pages) != 3 {
			t.Errorf("measurements are listed as pages: %v", pages)
		}
		if code, _ := nina.json(t, "GET", "/v1/reports/"+rep+"/pages?kind=browser", nil); code != 400 {
			t.Errorf("internal rows can be asked for: %d", code)
		}
	})

	t.Run("phase 15.1: a second report compares, a cancelled one stops measuring, time running out is no failure", func(t *testing.T) {
		nina := e.login(t, "nina@example.com")
		// A report as an older version wrote it: nobody had looked at any of this.
		if _, err := e.pool.Exec(ctx, `WITH r AS (SELECT report_id FROM site_reports WHERE site_id = $1),
			f AS (DELETE FROM site_report_findings WHERE report_id IN (SELECT report_id FROM r) AND check_id = ANY($2)),
			b AS (DELETE FROM site_report_pages WHERE report_id IN (SELECT report_id FROM r) AND kind = 'browser'),
			p AS (UPDATE site_report_pages SET facts = facts - '{customer,share,words}'::text[] WHERE report_id IN (SELECT report_id FROM r) AND kind <> 'browser')
			UPDATE site_reports SET summary = summary - '{speed,customers,profile}'::text[] WHERE site_id = $1`, site,
			[]string{"phone_slow", "desktop_slow", "layout_shift", "files_missing", "script_errors", "phone_overflow", "share_image_missing",
				"privacy_missing"}); err != nil {
			t.Fatal(err)
		}
		rep := nina.startReport(t, site, 50)
		nina.waitReport(t, rep, 4*time.Minute)
		_, m := nina.json(t, "GET", "/v1/reports/"+rep+"/compare", nil)
		if n := m["findings"].(map[string]any); n["first_checked"].(map[string]any)["count"] != 8.0 || n["new"].(map[string]any)["count"] != 0.0 {
			t.Errorf("after an older report: %v", m)
		}
		if old := m["previous"].(map[string]any)["summary"].(map[string]any); old["speed"] != nil || old["customers"] != nil {
			t.Errorf("older report: %v", old)
		}

		rep = nina.startReport(t, site, 50)
		measuring(t, nina, rep)
		if code, m := nina.json(t, "POST", "/v1/reports/"+rep+"/cancel", nil); code != 200 || m["status"] != "cancelled" || m["measuring"] != false {
			t.Errorf("cancel while measuring: %d %v", code, m)
		}

		rep = nina.startReport(t, site, 2) // one page is left out
		measuring(t, nina, rep)
		if _, err := e.pool.Exec(ctx, `UPDATE site_reports SET deadline_at = now() WHERE report_id = $1`, rep); err != nil {
			t.Fatal(err)
		}
		if m := nina.waitReport(t, rep, 30*time.Second); m["status"] != "completed" || m["end_reason"] != "page_limit" {
			t.Errorf("time ran out while measuring: %v", m)
		}
	})

	// Dead processes count towards the container's process limit: with enough of them no browser starts any more.
	t.Run("phase 15.1: closed browsers leave no dead processes", func(t *testing.T) {
		var got string
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(time.Second) {
			code, out, err := e.renderer.Exec(ctx, []string{"python", "-c", `
import glob
n = 0
for f in glob.glob("/proc/[0-9]*/stat"):
    try:
        n += open(f).read().rsplit(")", 1)[1].split()[0] == "Z"
    except OSError:
        pass
print(n)
`}, tcexec.Multiplexed())
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(out)
			if got = strings.TrimSpace(string(b)); code == 0 && got == "0" {
				return
			}
		}
		t.Errorf("dead processes in the renderer: %s", got)
	})

	t.Run("phase 15.1: the measuring browser reaches no private address", func(t *testing.T) {
		code, out, err := e.renderer.Exec(ctx, []string{"python", "-c", `
import urllib.request, urllib.error
o = urllib.request.build_opener(urllib.request.ProxyHandler({"http": "http://egress-proxy:3129"}))
for u in ("http://169.254.169.254/latest/", "http://127.0.0.1:8083/metrics", "http://egress-proxy:8083/healthz", "http://insight.test/fine"):
    try:
        print(o.open(u, timeout=10).status)
    except urllib.error.HTTPError as e:
        print(e.headers.get("X-StreamScale-Egress-Error"))
`}, tcexec.Multiplexed())
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(out)
		if got := strings.Fields(string(b)); code != 0 || !slices.Equal(got, []string{"blocked_destination", "blocked_destination", "blocked_destination", "200"}) {
			t.Errorf("through the entrance for measurements: %q", b)
		}
	})
}
