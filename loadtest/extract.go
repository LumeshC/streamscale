package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"strings"
	"time"
)

type extractResult struct {
	Test        string   `json:"test"`
	Run         string   `json:"run"`
	Render      string   `json:"render"`
	URL         string   `json:"url_template"`
	Sources     int      `json:"sources"`
	PerJob      int      `json:"sources_per_job"`
	Jobs        []string `json:"job_ids"`
	Submit      Dist     `json:"submit_latency"`
	RateLimited int      `json:"submits_rate_limited"`
	jobsResult
}

// runExtract submits -sources URLs in jobs of -per-job through the API, then waits for them
// (unless -no-wait) and reports throughput and per-source latency from the database.
func runExtract(args []string) (any, error) {
	fs := flag.NewFlagSet("extract", flag.ExitOnError)
	base := fs.String("base", env("API_URL", "http://localhost:8082"), "API base URL")
	run := fs.String("run", "", "run ID (required)")
	sources := fs.Int("sources", 300, "URLs to extract")
	perJob := fs.Int("per-job", 100, "URLs per job")
	tmpl := fs.String("url", "http://fixtures.test/fixtures/article.html?lt=%s-%d", "URL template (run ID, index)")
	render := fs.String("render", "auto", "render mode: auto, never, always")
	noWait := fs.Bool("no-wait", false, "only submit")
	timeout := fs.Duration("timeout", 15*time.Minute, "give up waiting after")
	_ = fs.Parse(args)
	if *run == "" {
		return nil, fmt.Errorf("-run is required")
	}
	s, err := login(*base)
	if err != nil {
		return nil, err
	}
	res := extractResult{Test: "extract", Run: *run, Render: *render, URL: *tmpl, Sources: *sources, PerJob: *perJob}
	var lat []time.Duration
	for i := 0; i < *sources; i += *perJob {
		urls := make([]string, 0, *perJob)
		for j := i; j < min(i+*perJob, *sources); j++ {
			urls = append(urls, fmt.Sprintf(*tmpl, *run, j))
		}
		body := map[string]any{"urls": urls, "render": *render}
		for {
			t0 := time.Now()
			code, b, err := s.do(http.MethodPost, "/v1/extractions", body)
			if err != nil {
				return res, err
			}
			if code == http.StatusTooManyRequests { // per-owner submit limit: wait as told
				res.RateLimited++
				time.Sleep(2 * time.Second)
				continue
			}
			if code != http.StatusAccepted && code != http.StatusCreated && code != http.StatusOK {
				return res, fmt.Errorf("submit: HTTP %d: %.200s", code, b)
			}
			lat = append(lat, time.Since(t0))
			var j struct {
				JobID string `json:"job_id"`
			}
			if err := json.Unmarshal(b, &j); err != nil || j.JobID == "" {
				return res, fmt.Errorf("submit: no job_id in %.200s", b)
			}
			res.Jobs = append(res.Jobs, j.JobID)
			break
		}
	}
	res.Submit = dist(lat)
	if *noWait {
		return res, nil
	}
	jr, err := waitJobs(res.Jobs, *timeout)
	res.jobsResult = jr
	return res, err
}

type jobsResult struct {
	Finished      bool    `json:"finished"`
	SourcesTotal  int64   `json:"sources_total"`
	Succeeded     int64   `json:"sources_succeeded"`
	Failed        int64   `json:"sources_failed"`
	Results       int64   `json:"result_rows"`
	MissingObject int64   `json:"results_with_missing_object"`
	Attempts      int64   `json:"attempts"`
	MaxAttempts   int64   `json:"max_attempts_per_source"`
	FailedCodes   string  `json:"failure_codes,omitempty"`
	Seconds       float64 `json:"first_submit_to_last_done_s"`
	PerSec        float64 `json:"sources_per_s"`
	Latency       Dist    `json:"source_submit_to_done_latency"`
}

// runJobs waits for existing jobs and checks them: every source finished, one result row per
// succeeded source, and every stored object present.
func runJobs(args []string) (any, error) {
	fs := flag.NewFlagSet("jobs", flag.ExitOnError)
	ids := fs.String("ids", "", "comma-separated job IDs")
	timeout := fs.Duration("timeout", 15*time.Minute, "give up after")
	_ = fs.Parse(args)
	jr, err := waitJobs(strings.Split(*ids, ","), *timeout)
	return struct {
		Test string `json:"test"`
		jobsResult
	}{"jobs", jr}, err
}

func waitJobs(ids []string, timeout time.Duration) (jobsResult, error) {
	ctx := context.Background()
	var res jobsResult
	db, err := connect(ctx)
	if err != nil {
		return res, err
	}
	defer db.Close(ctx)
	deadline := time.Now().Add(timeout)
	for {
		var open int64
		if err := db.QueryRow(ctx, `SELECT count(*) FROM extraction_jobs WHERE job_id = ANY($1::uuid[]) AND completed_at IS NULL`, ids).Scan(&open); err != nil {
			return res, err
		}
		if open == 0 {
			res.Finished = true
			break
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Second)
	}
	var first, last *time.Time
	var secs []float64
	err = db.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE s.status = 'succeeded'), count(*) FILTER (WHERE s.status = 'failed'),
		       min(s.created_at), max(s.completed_at),
		       percentile_cont(ARRAY[0.5, 0.95, 0.99, 1.0]) WITHIN GROUP (ORDER BY extract(epoch FROM s.completed_at - s.created_at))
		FROM extraction_sources s WHERE s.job_id = ANY($1::uuid[])`, ids).
		Scan(&res.SourcesTotal, &res.Succeeded, &res.Failed, &first, &last, &secs)
	if err != nil {
		return res, err
	}
	err = db.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM extraction_results r JOIN extraction_sources s USING (source_id) WHERE s.job_id = ANY($1::uuid[])),
		       (SELECT count(*) FROM extraction_results r JOIN extraction_sources s USING (source_id)
		         WHERE s.job_id = ANY($1::uuid[])
		           AND EXISTS (SELECT 1 FROM unnest(ARRAY[r.raw_object_key, r.text_object_key, r.structured_object_key]) k
		                       WHERE k IS NOT NULL AND NOT EXISTS (SELECT 1 FROM extraction_objects o WHERE o.object_key = k AND o.state = 'live'))),
		       (SELECT count(*) FROM extraction_attempts a JOIN extraction_sources s USING (source_id) WHERE s.job_id = ANY($1::uuid[])),
		       (SELECT COALESCE(max(attempts), 0) FROM extraction_sources s WHERE s.job_id = ANY($1::uuid[])),
		       (SELECT COALESCE(string_agg(c || '=' || n, ', '), '') FROM (
		          SELECT COALESCE(s.last_error_code, '?') c, count(*) n FROM extraction_sources s
		          WHERE s.job_id = ANY($1::uuid[]) AND s.status = 'failed' GROUP BY 1) x)`, ids).
		Scan(&res.Results, &res.MissingObject, &res.Attempts, &res.MaxAttempts, &res.FailedCodes)
	if err != nil {
		return res, err
	}
	if first != nil && last != nil {
		res.Seconds = round(last.Sub(*first).Seconds())
		if res.Seconds > 0 {
			res.PerSec = round(float64(res.SourcesTotal) / res.Seconds)
		}
	}
	if len(secs) == 4 {
		ms := func(s float64) float64 { return round(s * 1000) }
		res.Latency = Dist{N: int(res.SourcesTotal), P50: ms(secs[0]), P95: ms(secs[1]), P99: ms(secs[2]), Max: ms(secs[3])}
	}
	switch {
	case !res.Finished:
		return res, fmt.Errorf("jobs not finished after %s", timeout)
	case res.Results != res.Succeeded:
		return res, fmt.Errorf("%d result rows for %d succeeded sources", res.Results, res.Succeeded)
	case res.MissingObject > 0:
		return res, fmt.Errorf("%d results point to missing objects", res.MissingObject)
	}
	return res, nil
}
