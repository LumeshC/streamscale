// Phase 13.3 measurement: how long a report of 100 pages takes with the limits of the Compose stack,
// and what it does to a user's extraction job that runs at the same time. Opt-in
// (make test-report-perf); results are written up in docs/benchmarks/phase-13-reports.md.
package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"
)

type reportRun struct {
	Workers         int       `json:"workers"`
	ReportSeconds   []float64 `json:"report_100_pages_s"`
	PagesRead       []float64 `json:"report_pages_read"`
	ReportWithJobs  float64   `json:"report_100_pages_with_user_jobs_s"`
	JobAloneSeconds []float64 `json:"user_job_10_urls_alone_s"`
	JobWithReport   []float64 `json:"user_job_10_urls_during_report_s"`
}

func TestSiteReportPerf(t *testing.T) {
	if os.Getenv("SITE_REPORT_PERF") != "1" {
		t.Skip("set SITE_REPORT_PERF=1 to measure website reports")
	}
	productionLimits = true
	defer func() { productionLimits = false }()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
	defer cancel()
	e := setupExtraction(t, ctx)
	if _, err := e.auth.CreateUser(ctx, "perf@example.com", userPassword, "user"); err != nil {
		t.Fatal(err)
	}
	user := e.login(t, "perf@example.com")
	site := user.addSite(t, "http://speed.test/")

	// seconds returns how long a finished report took by its own timestamps.
	seconds := func(m map[string]any) float64 {
		at := func(k string) time.Time {
			v, err := time.Parse(time.RFC3339Nano, m[k].(string))
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
		return at("completed_at").Sub(at("created_at")).Seconds()
	}
	finished := func(rep string) map[string]any {
		m := user.waitReport(t, rep, 15*time.Minute)
		if m["end_reason"] != "all_pages_read" || m["pages"].(map[string]any)["read"] != 100.0 {
			t.Fatalf("report: %v", m)
		}
		return m
	}
	n := 0
	job := func() float64 { // another website than the report's, so only StreamScale itself is shared
		n++
		urls := make([]string, 10)
		for i := range urls {
			urls[i] = fmt.Sprintf("http://%s/fixtures/article.html?perf=%d-%d", fixHost, n, i)
		}
		start := time.Now()
		code, j, _ := e.call(t, "POST", "/v1/extractions", map[string]any{"urls": urls}, nil)
		if code != 202 {
			t.Fatalf("submit: %d %v", code, j)
		}
		for {
			_, j, _ = e.call(t, "GET", "/v1/extractions/"+j["job_id"].(string), nil, nil)
			if j["status"] == "succeeded" {
				return time.Since(start).Seconds()
			}
			if j["status"] == "failed" || j["status"] == "partially_succeeded" || time.Since(start) > 10*time.Minute {
				t.Fatalf("user job: %v", j)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	const pause = 5 * time.Second // lets the per-website request budget (20, 5 per second) fill up again

	measure := func(workers int) (r reportRun) {
		r.Workers = workers
		for range 3 {
			m := finished(user.startReport(t, site, 100))
			r.ReportSeconds = append(r.ReportSeconds, seconds(m))
			r.PagesRead = append(r.PagesRead, m["pages"].(map[string]any)["read"].(float64))
			time.Sleep(pause)
		}
		for range 5 {
			r.JobAloneSeconds = append(r.JobAloneSeconds, job())
			time.Sleep(pause)
		}
		rep := user.startReport(t, site, 100)
		for {
			time.Sleep(pause)
			if _, m := user.json(t, "GET", "/v1/reports/"+rep, nil); m["status"] != "running" {
				break
			}
			s := job()
			if _, m := user.json(t, "GET", "/v1/reports/"+rep, nil); m["status"] != "running" {
				break // the report ended first: this job was not slowed all the time
			}
			r.JobWithReport = append(r.JobWithReport, s)
		}
		r.ReportWithJobs = seconds(finished(rep))
		return r
	}

	job() // warm-up: sandbox, robots.txt cache, database pools
	user.waitReport(t, user.startReport(t, site, 20), 5*time.Minute)
	time.Sleep(pause)
	runs := []reportRun{measure(1)}
	e.startWorker()
	e.startWorker()
	time.Sleep(10 * time.Second) // the consumer group spreads over 3 workers
	runs = append(runs, measure(3))

	out, _ := json.MarshalIndent(map[string]any{"runs": runs}, "", "  ")
	t.Logf("website reports:\n%s", out)
	if p := os.Getenv("SITE_REPORT_PERF_OUT"); p != "" {
		if err := os.WriteFile(p, append(out, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
