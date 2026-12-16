// Phase 10.3 end-to-end: dead letters (recorded, listed, replayed, discarded, deleted with
// their job), stale recovery of a source whose Kafka message was lost, the refresh endpoint,
// and dns_not_found as a permanent failure.
package e2e_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/extraction"
	"github.com/LumeshC/streamscale/pkg/extraction/contract"
	"github.com/segmentio/kafka-go"
)

// dropPublisher accepts messages and loses them (a Kafka outage after the dispatch commit).
type dropPublisher struct{}

func (dropPublisher) Publish(context.Context, []extraction.Outgoing) error { return nil }
func (dropPublisher) Close() error                                         { return nil }

func phase103Subtests(t *testing.T, ctx context.Context, e *xenv) {
	fx := "http://" + fixHost
	if _, err := e.auth.CreateUser(ctx, "gus@example.com", userPassword, "user"); err != nil {
		t.Fatalf("create user: %v", err)
	}
	if _, err := e.auth.CreateUser(ctx, "ops@example.com", userPassword, "admin"); err != nil {
		t.Fatalf("create admin: %v", err)
	}

	t.Run("phase 10.3: dead letters are recorded, replayed and discarded", func(t *testing.T) {
		gus, ops := e.login(t, "gus@example.com"), e.login(t, "ops@example.com")
		tok := fmt.Sprintf("dlq-%d", time.Now().UnixNano())
		submit := func(url string) map[string]any {
			t.Helper()
			code, job := gus.json(t, "POST", "/v1/extractions", map[string]any{"urls": []string{url}})
			if code != 202 {
				t.Fatalf("submit %d %v", code, job)
			}
			return gus.waitTerminal(t, job["job_id"].(string))
		}
		// Retries exhausted (3 attempts of a 503) → failed source + a DLQ record.
		healJob := submit(fx + "/broken/" + tok)
		discardJob := submit(fx + "/broken/" + tok + "-forever")
		hs, ds := sourceOf(t, healJob), sourceOf(t, discardJob)
		if hs["status"] != "failed" || hs["attempts"].(float64) != 3 {
			t.Fatalf("source %v", hs)
		}
		if code, _ := gus.json(t, "GET", "/v1/admin/dead-letters", nil); code != 403 {
			t.Fatalf("non-admin lists dead letters: %d", code)
		}
		find := func(sourceID string) map[string]any {
			t.Helper()
			deadline := time.Now().Add(30 * time.Second)
			for {
				_, list := ops.json(t, "GET", "/v1/admin/dead-letters?status=all&limit=200", nil)
				for _, it := range list["data"].([]any) {
					d := it.(map[string]any)
					if d["source_id"] == sourceID {
						return d
					}
				}
				if time.Now().After(deadline) {
					t.Fatalf("no dead letter for source %s: %v", sourceID, list)
				}
				time.Sleep(500 * time.Millisecond)
			}
		}
		dl := find(hs["source_id"].(string))
		if dl["reason"] != "retries_exhausted" || dl["status"] != "open" || dl["topic"] != contract.TopicDLQ ||
			dl["job_id"] != healJob["job_id"] || dl["attempts"].(float64) != 3 {
			t.Fatalf("dead letter %v", dl)
		}
		id := fmt.Sprintf("%.0f", dl["id"].(float64))
		code, one := ops.json(t, "GET", "/v1/admin/dead-letters/"+id, nil)
		if code != 200 || one["payload"].(map[string]any)["source_id"] != hs["source_id"] {
			t.Fatalf("detail %d %v", code, one)
		}

		// Fix the cause, replay: the source is re-queued with a fresh budget and succeeds.
		resp, err := http.Get(e.fixURL + "/heal?token=" + tok)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		code, rep := ops.json(t, "POST", "/v1/admin/dead-letters/"+id+"/replay", nil)
		if code != 200 || rep["mode"] != "requeued" || rep["source_id"] != hs["source_id"] {
			t.Fatalf("replay %d %v", code, rep)
		}
		done := gus.waitTerminal(t, healJob["job_id"].(string))
		if s := sourceOf(t, done); done["status"] != "succeeded" || s["attempts"].(float64) != 4 {
			t.Fatalf("after replay: %v / %v", done["status"], s)
		}
		// Idempotent: a second replay is refused.
		if code, body := ops.json(t, "POST", "/v1/admin/dead-letters/"+id+"/replay", nil); code != 409 {
			t.Fatalf("second replay %d %v", code, body)
		}

		// Discard keeps the record; deleting the job removes it (no URLs left behind).
		dd := find(ds["source_id"].(string))
		did := fmt.Sprintf("%.0f", dd["id"].(float64))
		if code, body := ops.json(t, "POST", "/v1/admin/dead-letters/"+did+"/discard", map[string]any{"note": "site gone"}); code != 200 {
			t.Fatalf("discard %d %v", code, body)
		}
		if code, _ := ops.json(t, "POST", "/v1/admin/dead-letters/"+did+"/replay", nil); code != 409 {
			t.Fatalf("replay after discard: %d", code)
		}
		_, list := ops.json(t, "GET", "/v1/admin/dead-letters?status=discarded", nil)
		if len(list["data"].([]any)) == 0 || len(list["counts"].([]any)) == 0 {
			t.Fatalf("discarded list %v", list)
		}
		if code, _ := gus.json(t, "DELETE", "/v1/extractions/"+discardJob["job_id"].(string), nil); code != 202 {
			t.Fatal("delete")
		}
		deadline := time.Now().Add(30 * time.Second)
		for {
			var n int
			_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM dead_letters WHERE source_id = $1`, ds["source_id"]).Scan(&n)
			if n == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("dead letter survived its job")
			}
			time.Sleep(time.Second)
		}
		var events int
		_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM extraction_events WHERE kind = 'dlq_replayed' AND source_id = $1`,
			hs["source_id"]).Scan(&events)
		if events != 1 {
			t.Fatalf("replay events %d", events)
		}
	})

	// 2026-12-15 review: a page PostgreSQL could not store was retried forever and blocked the
	// jobs behind it.
	t.Run("phase 10.3: unstorable pages do not block the queue", func(t *testing.T) {
		gus := e.login(t, "gus@example.com")
		tok := time.Now().UnixNano()
		urls := []string{fmt.Sprintf("%s/unstorable/%d.json", fx, tok), fmt.Sprintf("%s/unstorable/%d.csv", fx, tok)}
		for i := range 10 {
			urls = append(urls, fmt.Sprintf("%s/fixtures/article.html?after=%d-%d", fx, tok, i))
		}
		code, job := gus.json(t, "POST", "/v1/extractions", map[string]any{"urls": urls})
		if code != 202 {
			t.Fatalf("submit %d %v", code, job)
		}
		done := gus.waitTerminal(t, job["job_id"].(string))
		if done["status"] != "succeeded" {
			t.Fatalf("job %v: %v", done["status"], done["sources"])
		}
		for _, s := range done["sources"].([]any) {
			if a := s.(map[string]any)["attempts"].(float64); a != 1 {
				t.Errorf("%v took %v attempts", s.(map[string]any)["url"], a)
			}
		}
		var cleaned int
		_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM extraction_results r JOIN extraction_sources s USING (source_id)
			WHERE s.job_id = $1 AND r.warnings @> '[{"code":"content_cleaned"}]'`, job["job_id"]).Scan(&cleaned)
		if cleaned != 2 {
			t.Fatalf("%d results report replaced characters, want 2", cleaned)
		}
	})

	t.Run("phase 10.3: an odd dead letter does not stop the recording", func(t *testing.T) {
		kw := &kafka.Writer{Addr: kafka.TCP(e.brokers...), Topic: contract.TopicDLQ, RequiredAcks: kafka.RequireAll,
			Balancer: kafka.BalancerFunc(func(kafka.Message, ...int) int { return 0 })}
		defer func() { _ = kw.Close() }()
		reason := fmt.Sprintf("odd-%d", time.Now().UnixNano())
		hdr := func(k, v string) kafka.Header { return kafka.Header{Key: k, Value: []byte(v)} }
		if err := kw.WriteMessages(ctx,
			kafka.Message{Key: []byte("a\x00\xff"), Value: []byte("x\x00"),
				Headers: []kafka.Header{hdr("dlq.reason", reason), hdr("dlq.error", "e\x00"), hdr("h\x00", "\x00")}},
			kafka.Message{Key: []byte("good"), Value: []byte("{}"), Headers: []kafka.Header{hdr("dlq.reason", reason)}},
		); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(30 * time.Second)
		for n := 0; n != 2; time.Sleep(300 * time.Millisecond) {
			_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM dead_letters WHERE reason = $1`, reason).Scan(&n)
			if n != 2 && time.Now().After(deadline) {
				t.Fatalf("%d of 2 dead letters recorded", n)
			}
		}
		if _, err := e.pool.Exec(ctx, `DELETE FROM dead_letters WHERE reason = $1`, reason); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("phase 10.3: a lost dispatch is recovered by stale detection", func(t *testing.T) {
		u, err := e.auth.CreateUser(ctx, fmt.Sprintf("stale-%d@example.com", time.Now().UnixNano()), userPassword, "user")
		if err != nil {
			t.Fatal(err)
		}
		owner := "user:" + u.ID
		lossy := &extraction.Service{Store: e.svc.Store, Publisher: dropPublisher{}, Log: e.svc.Log, Settings: e.svc.Settings}
		url := fx + "/fixtures/article.html?stale=1"
		res, err := lossy.Submit(ctx, owner, "e2e", "", &extraction.Submission{URLs: []string{url},
			NormalizedURLs: []string{url}, Profile: "auto", RenderMode: "auto", Refresh: true, RequestHash: "stale-e2e"})
		if err != nil {
			t.Fatal(err)
		}
		jobID, srcID := res.Job.ID, res.Sources[0].ID
		var status string
		_ = e.pool.QueryRow(ctx, `SELECT status FROM extraction_sources WHERE source_id = $1`, srcID).Scan(&status)
		if status != "queued" {
			t.Fatalf("lost dispatch should leave the source queued: %s", status)
		}
		if _, err := e.pool.Exec(ctx, `UPDATE extraction_sources SET dispatched_at = now() - interval '2 hours'
			WHERE source_id = $1`, srcID); err != nil {
			t.Fatal(err)
		}
		settings := e.svc.Settings
		settings.StaleAfter = time.Hour
		sweeper := &extraction.Service{Store: e.svc.Store, Publisher: e.pub, Log: e.svc.Log, Settings: settings}
		deadline := time.Now().Add(60 * time.Second)
		for {
			// The background sweeper may hold the leader lock; retry until a sweep ran here.
			if _, _, err := sweeper.SweepOnce(ctx, extraction.NewPostgres(e.pool)); err != nil {
				t.Fatalf("sweep: %v", err)
			}
			_ = e.pool.QueryRow(ctx, `SELECT status FROM extraction_sources WHERE source_id = $1`, srcID).Scan(&status)
			if status == "succeeded" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("stale source not recovered: %s", status)
			}
			time.Sleep(time.Second)
		}
		var attempts, events int
		_ = e.pool.QueryRow(ctx, `SELECT attempts FROM extraction_sources WHERE source_id = $1`, srcID).Scan(&attempts)
		_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM extraction_events WHERE kind = 'stale_recovered' AND source_id = $1`,
			srcID).Scan(&events)
		if attempts != 1 || events != 1 {
			t.Fatalf("attempts %d (want 1: no duplicate work), stale events %d", attempts, events)
		}
		var jobStatus string
		_ = e.pool.QueryRow(ctx, `SELECT status FROM extraction_jobs WHERE job_id = $1`, jobID).Scan(&jobStatus)
		if jobStatus != "succeeded" {
			t.Fatalf("job %s", jobStatus)
		}
		ops := e.login(t, "ops@example.com")
		code, rep := ops.json(t, "GET", "/v1/admin/stale", nil)
		if code != 200 || rep["stale_after_s"] == nil {
			t.Fatalf("stale report %d %v", code, rep)
		}
	})

	t.Run("phase 10.3: refresh creates a new job and keeps history", func(t *testing.T) {
		gus := e.login(t, "gus@example.com")
		path := fmt.Sprintf("/evolving/refresh-%d", time.Now().UnixNano())
		code, j := gus.json(t, "POST", "/v1/extractions", map[string]any{"urls": []string{fx + path}})
		if code != 202 {
			t.Fatalf("submit %d", code)
		}
		first := gus.waitTerminal(t, j["job_id"].(string))
		code, r := gus.json(t, "POST", "/v1/extractions/"+first["job_id"].(string)+"/refresh", nil)
		if code != 202 || r["refresh_of"] != first["job_id"] || r["job_id"] == first["job_id"] {
			t.Fatalf("refresh %d %v", code, r)
		}
		second := gus.waitTerminal(t, r["job_id"].(string))
		s1, s2 := sourceOf(t, first), sourceOf(t, second)
		if s2["change_kind"] != "unchanged" || s2["document_id"] != s1["document_id"] || e.fetches(t, path) != 2 {
			t.Fatalf("refresh result %v fetches=%d", s2, e.fetches(t, path))
		}
		if code, _ := gus.json(t, "GET", "/v1/extractions/"+first["job_id"].(string), nil); code != 200 {
			t.Fatal("original job gone after refresh")
		}
		bob := e.login(t, "bob@example.com")
		if code, _ := bob.json(t, "POST", "/v1/extractions/"+first["job_id"].(string)+"/refresh", nil); code != 404 {
			t.Fatalf("refresh of another user's job: %d", code)
		}
	})

	// Runs last among the Phase 10.3 subtests: it replaces the worker container (e.worker).
	t.Run("phase 10.3: a worker crash mid-fetch loses no work and duplicates none", func(t *testing.T) {
		gus := e.login(t, "gus@example.com")
		path := fmt.Sprintf("/hang/crash-%d", time.Now().UnixNano())
		code, j := gus.json(t, "POST", "/v1/extractions", map[string]any{"urls": []string{fx + path}})
		if code != 202 {
			t.Fatalf("submit %d", code)
		}
		srcID := sourceOf(t, j)["source_id"].(string)
		deadline := time.Now().Add(60 * time.Second)
		for e.fetches(t, path) < 1 { // the worker is now inside the hanging fetch
			if time.Now().After(deadline) {
				t.Fatal("worker never fetched the page")
			}
			time.Sleep(200 * time.Millisecond)
		}
		zero := time.Duration(0)
		if err := e.worker.Stop(ctx, &zero); err != nil { // SIGKILL: no clean shutdown
			t.Fatalf("kill worker: %v", err)
		}
		e.worker = e.startWorker()
		done := gus.waitTerminal(t, j["job_id"].(string))
		s := sourceOf(t, done)
		var lost, results int
		_ = e.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE error_code = 'worker_lost') FROM extraction_attempts
			WHERE source_id = $1`, srcID).Scan(&lost)
		_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM extraction_results WHERE source_id = $1`, srcID).Scan(&results)
		if done["status"] != "succeeded" || s["attempts"].(float64) != 2 || lost != 1 || results != 1 ||
			e.fetches(t, path) != 2 {
			t.Fatalf("after crash: status %v attempts %v worker_lost %d results %d fetches %d",
				done["status"], s["attempts"], lost, results, e.fetches(t, path))
		}
	})

	t.Run("phase 10.3: an unknown host fails at once as dns_not_found", func(t *testing.T) {
		gus := e.login(t, "gus@example.com")
		code, j := gus.json(t, "POST", "/v1/extractions",
			map[string]any{"urls": []string{"http://no-such-host-streamscale-e2e.example/"}})
		if code != 202 {
			t.Fatalf("submit %d %v", code, j)
		}
		s := sourceOf(t, gus.waitTerminal(t, j["job_id"].(string)))
		errV, _ := s["last_error"].(map[string]any)
		if s["status"] != "failed" || errV["code"] != "dns_not_found" || errV["class"] != "permanent" ||
			s["attempts"].(float64) != 1 {
			t.Fatalf("unknown host: %v", s)
		}
	})
}
