// Phase 7.4 performance measurement (opt-in: EXTRACTION_PERF=1). Local fixture
// pages only — these are NOT internet-throughput numbers. Results are written as
// JSON to EXTRACTION_PERF_OUT (if set) and logged.
package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"testing"
	"time"
)

type perfRun struct {
	Workers              int     `json:"workers"`
	SubmitSamples        int     `json:"submit_samples"`
	SubmitP50Ms          float64 `json:"submit_single_url_p50_ms"`
	SubmitP95Ms          float64 `json:"submit_single_url_p95_ms"`
	BatchURLs            int     `json:"batch_urls"`
	BatchSubmitMs        float64 `json:"batch_submit_ms"`
	BatchTerminalSeconds float64 `json:"batch_time_to_terminal_s"`
	SourcesPerSecond     float64 `json:"sources_per_second"`
	FetchP50Ms           float64 `json:"fetch_p50_ms"`
	FetchP95Ms           float64 `json:"fetch_p95_ms"`
	ExtractP50Ms         float64 `json:"extract_p50_ms"`
	ExtractP95Ms         float64 `json:"extract_p95_ms"`
	SourceLatencyP50Ms   float64 `json:"source_submit_to_done_p50_ms"`
	SourceLatencyP95Ms   float64 `json:"source_submit_to_done_p95_ms"`
	Succeeded            int     `json:"succeeded"`
}

func pct(xs []float64, p float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	i := int(p*float64(len(s)-1) + 0.5)
	return s[i]
}

func TestExtractionPerf(t *testing.T) {
	if os.Getenv("EXTRACTION_PERF") != "1" {
		t.Skip("set EXTRACTION_PERF=1 to run the Phase 7 performance measurement")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
	defer cancel()
	e := setupExtraction(t, ctx)
	const batch = 100
	const singles = 50

	measure := func(run string, workers int) perfRun {
		r := perfRun{Workers: workers, SubmitSamples: singles, BatchURLs: batch}
		// 1) Single-URL submission latency (API only; extraction happens asynchronously).
		var lat []float64
		var singleJobs []string
		for i := 0; i < singles; i++ {
			start := time.Now()
			code, job, _ := e.call(t, "POST", "/v1/extractions",
				map[string]any{"urls": []string{fmt.Sprintf("http://%s/fixtures/article.html?perf=%s-s%d", fixHost, run, i)}}, nil)
			lat = append(lat, float64(time.Since(start).Microseconds())/1000)
			if code != 202 {
				t.Fatalf("single submit %d", code)
			}
			singleJobs = append(singleJobs, job["job_id"].(string))
		}
		r.SubmitP50Ms, r.SubmitP95Ms = pct(lat, 0.5), pct(lat, 0.95)
		for _, id := range singleJobs { // drain before the batch so runs don't overlap
			e.waitTerminal(t, id, 5*time.Minute)
		}

		// 2) 100-URL batch: submit latency and time until every source is terminal.
		urls := make([]string, batch)
		for i := range urls {
			urls[i] = fmt.Sprintf("http://%s/fixtures/article.html?perf=%s-b%d", fixHost, run, i)
		}
		start := time.Now()
		code, job, _ := e.call(t, "POST", "/v1/extractions", map[string]any{"urls": urls}, nil)
		r.BatchSubmitMs = float64(time.Since(start).Microseconds()) / 1000
		if code != 202 {
			t.Fatalf("batch submit %d", code)
		}
		jobID := job["job_id"].(string)
		for {
			_, j, _ := e.call(t, "GET", "/v1/extractions/"+jobID, nil, nil)
			if st := j["status"]; st == "succeeded" || st == "failed" || st == "partially_succeeded" {
				r.Succeeded = int(j["succeeded_count"].(float64))
				break
			}
			if time.Since(start) > 15*time.Minute {
				t.Fatalf("batch not terminal after 15 minutes")
			}
			time.Sleep(250 * time.Millisecond)
		}
		r.BatchTerminalSeconds = time.Since(start).Seconds()
		r.SourcesPerSecond = float64(batch) / r.BatchTerminalSeconds

		// 3) Per-source timings recorded by the worker and the database.
		rows, err := e.pool.Query(ctx, `
			SELECT a.fetch_ms, a.extract_ms, EXTRACT(EPOCH FROM (s.completed_at - s.created_at)) * 1000
			FROM extraction_attempts a JOIN extraction_sources s USING (source_id)
			WHERE s.job_id = $1 AND a.outcome = 'succeeded'`, jobID)
		if err != nil {
			t.Fatal(err)
		}
		var fetch, extract, done []float64
		for rows.Next() {
			var f, x *int
			var d float64
			if err := rows.Scan(&f, &x, &d); err != nil {
				t.Fatal(err)
			}
			if f != nil {
				fetch = append(fetch, float64(*f))
			}
			if x != nil {
				extract = append(extract, float64(*x))
			}
			done = append(done, d)
		}
		rows.Close()
		r.FetchP50Ms, r.FetchP95Ms = pct(fetch, 0.5), pct(fetch, 0.95)
		r.ExtractP50Ms, r.ExtractP95Ms = pct(extract, 0.5), pct(extract, 0.95)
		r.SourceLatencyP50Ms, r.SourceLatencyP95Ms = pct(done, 0.5), pct(done, 0.95)
		return r
	}

	// Warm-up (image layers, forkserver, robots cache) is excluded from the numbers.
	_ = measure("warmup", 1)
	one := measure("w1", 1)
	e.startWorker()
	e.startWorker()
	time.Sleep(10 * time.Second) // consumer-group rebalance across 3 workers
	three := measure("w3", 3)

	out, _ := json.MarshalIndent(map[string]any{"runs": []perfRun{one, three}}, "", "  ")
	t.Logf("phase 7 extraction performance:\n%s", out)
	if p := os.Getenv("EXTRACTION_PERF_OUT"); p != "" {
		if err := os.WriteFile(p, out, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []perfRun{one, three} {
		if r.Succeeded != batch {
			t.Errorf("%d workers: %d/%d sources succeeded", r.Workers, r.Succeeded, batch)
		}
	}
}
