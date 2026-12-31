// P1-4: the reports the AI guide is evaluated on. Scans the made-up websites of fixture-server/guide_sites.json with
// the whole pipeline, checks that each report finds exactly the planted faults, and writes what the guide gets to see
// of them to intelligence-worker/eval/guide/reports.json. Opt-in (make guide-reports): the file is committed, and a
// new one needs a new recording of the model's replies (make guide-eval-record).
package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"
	"time"
)

// guideCertificates are the days left of the certificates of the made-up websites, by host.
var guideCertificates map[string]int

type guideSite struct {
	Host     string         `json:"host"`
	Name     string         `json:"name"`
	Business *string        `json:"business"`
	HTTPS    bool           `json:"https"`
	CertDays int            `json:"cert_days"`
	Expect   map[string]int `json:"expect"` // findings by check
}

func TestGuideReports(t *testing.T) {
	out := os.Getenv("GUIDE_REPORTS_OUT")
	if out == "" {
		t.Skip("set GUIDE_REPORTS_OUT to make the reports of the guide evaluation")
	}
	b, err := os.ReadFile("testdata/fixture-server/guide_sites.json")
	if err != nil {
		t.Fatal(err)
	}
	var all []guideSite
	if err := json.Unmarshal(b, &all); err != nil {
		t.Fatal(err)
	}
	guideCertificates = map[string]int{}
	for _, s := range all {
		siteHosts = append(siteHosts, s.Host)
		if s.HTTPS {
			guideCertificates[s.Host] = s.CertDays
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
	defer cancel()
	e := setupExtraction(t, ctx)
	e.startWorker()
	e.runReports(1) // the start page is opened in a browser

	type entry struct {
		s    guideSite
		u    *session
		site string
		rep  string
	}
	var entries []entry
	for i, s := range all { // an owner each: the daily limits are per person
		mail := fmt.Sprintf("owner%d@example.com", i)
		if _, err := e.auth.CreateUser(ctx, mail, userPassword, "user"); err != nil {
			t.Fatal(err)
		}
		u := e.login(t, mail)
		scheme := "http://"
		if s.HTTPS {
			scheme = "https://"
		}
		site := u.addSite(t, scheme+s.Host+"/")
		change := map[string]any{"name": s.Name}
		if s.Business != nil {
			change["business"] = *s.Business
		}
		if code, m := u.json(t, "PATCH", "/v1/sites/"+site, change); code != 200 {
			t.Fatalf("%s: %d %v", s.Host, code, m)
		}
		entries = append(entries, entry{s, u, site, u.startReport(t, site, 50)})
	}

	type row struct {
		Host  string          `json:"host"`
		Input json.RawMessage `json:"input"` // of a question: website, report, findings, facts
		Pages json.RawMessage `json:"pages"` // of suggestions; null if no page needs one
	}
	var rows []row
	for _, x := range entries {
		done := x.u.waitReport(t, x.rep, 15*time.Minute)
		if done["status"] != "completed" || done["end_reason"] != "all_pages_read" {
			t.Errorf("%s: %v", x.s.Host, done)
			continue
		}
		got := map[string]int{}
		for _, v := range done["summary"].(map[string]any)["checks"].([]any) {
			c := v.(map[string]any)
			got[c["check"].(string)] = int(c["count"].(float64))
		}
		if !maps.Equal(got, x.s.Expect) {
			t.Errorf("%s: findings %v\nplanted %v", x.s.Host, got, x.s.Expect)
		}
		// The input as the API makes it for the worker.
		input := func(run map[string]any, field string) (raw json.RawMessage) {
			t.Helper()
			if err := e.pool.QueryRow(ctx, `SELECT CASE WHEN $2 = '' THEN input ELSE input->$2 END FROM site_guide_runs WHERE run_id = $1`,
				run["run_id"], field).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			return raw
		}
		code, run := x.u.json(t, "POST", "/v1/reports/"+x.rep+"/questions", map[string]any{"question": "What is wrong?"})
		if code != 202 {
			t.Fatalf("%s: question %d %v", x.s.Host, code, run)
		}
		r := row{Host: x.s.Host, Input: input(run, ""), Pages: json.RawMessage("null")}
		switch code, run = x.u.json(t, "POST", "/v1/reports/"+x.rep+"/guide", map[string]any{"kind": "suggestions"}); code {
		case 202:
			r.Pages = input(run, "pages")
		case 409: // nothing to suggest
		default:
			t.Fatalf("%s: suggestions %d %v", x.s.Host, code, run)
		}
		rows = append(rows, r)
	}
	if t.Failed() {
		return
	}
	slices.SortFunc(rows, func(a, b row) int {
		if a.Host < b.Host {
			return -1
		}
		return 1
	})
	b, err = json.MarshalIndent(rows, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d reports written to %s", len(rows), out)
}
