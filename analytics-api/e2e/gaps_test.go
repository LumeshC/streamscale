// Gaps closed on 2026-12-17: robots.txt with wildcards, and certificates that browsers reject.
package e2e_test

import (
	"context"
	"strings"
	"testing"
	"time"
)

func gapsSubtests(t *testing.T, ctx context.Context, e *xenv) {
	if _, err := e.auth.CreateUser(ctx, "rita@example.com", userPassword, "user"); err != nil {
		t.Fatal(err)
	}
	t.Run("gaps: the most specific rule of robots.txt counts, with wildcards", func(t *testing.T) {
		rita := e.login(t, "rita@example.com")
		rep := rita.startReport(t, rita.addSite(t, "http://rules.test/"), 20)
		rita.waitReport(t, rep, 2*time.Minute)
		pages := rita.reportPages(t, rep, "page")
		for path, want := range map[string]string{"/": "read", "/a": "read", "/admin/help": "read", "/a?print=1": "not_read", "/x.tmp": "not_read",
			"/admin/users": "not_read"} {
			if p := pages["http://rules.test"+path]; p == nil || p["status"] != want {
				t.Errorf("%s: %v, want %s", path, p, want)
			}
		}
		for _, path := range []string{"/a%3Fprint%3D1", "/x.tmp", "/admin/users"} {
			if n := e.fetches(t, "rules.test"+path); n != 0 {
				t.Errorf("%s was fetched %d times", path, n)
			}
		}
	})
	t.Run("gaps: an expired certificate is named", func(t *testing.T) {
		rita := e.login(t, "rita@example.com")
		rep := rita.startReport(t, rita.addSite(t, "https://expired.test/"), 20)
		m := rita.waitReport(t, rep, time.Minute)
		if m["end_reason"] != "start_page_failed" {
			t.Errorf("report %v", m)
		}
		_, f := rita.json(t, "GET", "/v1/reports/"+rep+"/findings?limit=50", nil)
		var got []string
		for _, v := range f["data"].([]any) {
			d := v.(map[string]any)
			code, _ := d["details"].(map[string]any)["error_code"].(string)
			got = append(got, d["check"].(string)+" "+code)
		}
		if !strings.Contains(strings.Join(got, ","), "certificate_invalid certificate_expired") {
			t.Errorf("findings %v", got)
		}
	})
}
