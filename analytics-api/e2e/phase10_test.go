// Phase 10 end-to-end: document identity, reuse of fresh results, refresh, concurrent
// duplicate submissions (one fetch), unchanged vs changed content and version history,
// comparison, and safe deletion of objects shared by reused results.
package e2e_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
)

func (e *xenv) fetches(t *testing.T, path string) int {
	t.Helper()
	resp, err := http.Get(e.fixURL + "/fetches?path=" + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return n
}

func sourceOf(t *testing.T, job map[string]any) map[string]any {
	t.Helper()
	srcs, _ := job["sources"].([]any)
	if len(srcs) != 1 {
		t.Fatalf("want one source: %v", job)
	}
	return srcs[0].(map[string]any)
}

func phase10Subtests(t *testing.T, ctx context.Context, e *xenv) {
	fx := "http://" + fixHost
	if _, err := e.auth.CreateUser(ctx, "erin@example.com", userPassword, "user"); err != nil {
		t.Fatalf("create user: %v", err)
	}

	t.Run("phase 10: reuse, refresh, unchanged and changed versions, compare", func(t *testing.T) {
		erin := e.login(t, "erin@example.com")
		path := fmt.Sprintf("/evolving/birds-%d", time.Now().UnixNano())
		submit := func(body map[string]any) map[string]any {
			t.Helper()
			code, job := erin.json(t, "POST", "/v1/extractions", body)
			if code != 202 {
				t.Fatalf("submit %d %v", code, job)
			}
			return job
		}

		// 1. First extraction: version 1.
		a := erin.waitTerminal(t, submit(map[string]any{"urls": []string{fx + path}})["job_id"].(string))
		sa := sourceOf(t, a)
		if sa["version"].(float64) != 1 || sa["change_kind"] != "first" || e.fetches(t, path) != 1 {
			t.Fatalf("first: %v fetches=%d", sa, e.fetches(t, path))
		}
		docID := sa["document_id"].(string)

		// 2. Same URL within the hour, with tracking parameters: reused, no fetch.
		jb := submit(map[string]any{"urls": []string{fx + path + "?utm_source=newsletter&fbclid=x"}})
		sb := sourceOf(t, jb)
		if jb["status"] != "succeeded" || sb["change_kind"] != "reused" || sb["reused_from_source_id"] != sa["source_id"] {
			t.Fatalf("reuse: %v / %v", jb["status"], sb)
		}
		if e.fetches(t, path) != 1 {
			t.Fatalf("reuse fetched: %d", e.fetches(t, path))
		}
		code, res := erin.json(t, "GET", "/v1/extractions/"+jb["job_id"].(string)+"/sources/"+sb["source_id"].(string)+"/result", nil)
		if code != 200 || res["title"] != "Coastal Birds" {
			t.Errorf("reused result %d %v", code, res["title"])
		}

		// 3. refresh: fetched again; only a clock time and tracking parameter differ: unchanged.
		c := erin.waitTerminal(t, submit(map[string]any{"urls": []string{fx + path}, "refresh": true})["job_id"].(string))
		sc := sourceOf(t, c)
		if sc["change_kind"] != "unchanged" || sc["version"].(float64) != 1 || e.fetches(t, path) != 2 {
			t.Fatalf("unchanged: %v fetches=%d", sc, e.fetches(t, path))
		}

		// 4. refresh again: the page really changed: version 2.
		d := erin.waitTerminal(t, submit(map[string]any{"urls": []string{fx + path}, "refresh": true})["job_id"].(string))
		sd := sourceOf(t, d)
		if sd["change_kind"] != "changed" || sd["version"].(float64) != 2 || sd["document_id"] != docID {
			t.Fatalf("changed: %v", sd)
		}

		code, doc := erin.json(t, "GET", "/v1/documents/"+docID, nil)
		if code != 200 {
			t.Fatalf("document %d %v", code, doc)
		}
		versions := doc["versions"].([]any)
		if len(versions) != 2 {
			t.Fatalf("versions %v", versions)
		}
		v2, v1 := versions[0].(map[string]any), versions[1].(map[string]any)
		if v1["checks"].(float64) != 2 || v1["change_kind"] != "first" || v2["change_kind"] != "changed" {
			t.Errorf("history %v %v", v1, v2)
		}
		sum := v2["change_summary"].(map[string]any)
		text := sum["text"].(map[string]any)
		if text["paragraphs_added"].(float64) < 1 || sum["links"].(map[string]any)["added"].(float64) < 1 ||
			sum["metadata"].(map[string]any)["changed"].(float64) < 1 {
			t.Errorf("summary %v", sum)
		}

		code, cmp := erin.json(t, "GET", "/v1/documents/"+docID+"/compare?from=1&to=2", nil)
		if code != 200 {
			t.Fatalf("compare %d %v", code, cmp)
		}
		diff := cmp["diff"].(map[string]any)
		if diff["unchanged"] == true || diff["text"].(map[string]any)["paragraphs_added"].(float64) < 1 {
			t.Errorf("diff %v", diff)
		}
		joined := fmt.Sprint(diff["text"].(map[string]any)["hunks"])
		if !strings.Contains(joined, "ospreys") || strings.Contains(joined, "09:05") {
			t.Errorf("hunks must show the new paragraph and never a clock time: %s", joined)
		}
		if code, _ := erin.json(t, "GET", "/v1/documents/"+docID+"/compare?from=1&to=9", nil); code != 404 {
			t.Errorf("missing version: %d", code)
		}

		// Other users see nothing of erin's documents.
		bob := e.login(t, "bob@example.com")
		if code, _ := bob.json(t, "GET", "/v1/documents/"+docID, nil); code != 404 {
			t.Errorf("bob reads erin's document: %d", code)
		}

		// 5. Deleting the job that holds the stored files keeps them while a reused result
		// still references them; deleting that job too removes them.
		prefixA := "extraction/v1/" + a["job_id"].(string) + "/"
		countObjects := func() int {
			n := 0
			for range e.mc.ListObjects(ctx, s3Bucket, minio.ListObjectsOptions{Prefix: prefixA, Recursive: true}) {
				n++
			}
			return n
		}
		before := countObjects()
		if code, _ := erin.json(t, "DELETE", "/v1/extractions/"+a["job_id"].(string), nil); code != 202 {
			t.Fatalf("delete a %d", code)
		}
		waitGone := func(jobID string) {
			deadline := time.Now().Add(30 * time.Second)
			for {
				var n int
				_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM extraction_jobs WHERE job_id = $1`, jobID).Scan(&n)
				if n == 0 {
					return
				}
				if time.Now().After(deadline) {
					t.Fatalf("job %s not purged", jobID)
				}
				time.Sleep(time.Second)
			}
		}
		waitGone(a["job_id"].(string))
		if got := countObjects(); got == 0 || got > before {
			t.Fatalf("objects shared with the reused result were deleted: %d of %d left", got, before)
		}
		code, _ = erin.do(t, "GET", "/v1/extractions/"+jb["job_id"].(string)+"/sources/"+sb["source_id"].(string)+"/artifacts/raw", nil, false)
		if code != 200 {
			t.Errorf("reused result's raw file after deleting the original job: %d", code)
		}
		// The version history survives job deletion (content of v1's own source is gone).
		if code, doc := erin.json(t, "GET", "/v1/documents/"+docID, nil); code != 200 || len(doc["versions"].([]any)) != 2 {
			t.Errorf("history after delete: %d", code)
		}
		if code, _ := erin.json(t, "DELETE", "/v1/extractions/"+jb["job_id"].(string), nil); code != 202 {
			t.Fatalf("delete b %d", code)
		}
		waitGone(jb["job_id"].(string))
		if got := countObjects(); got != 0 {
			t.Errorf("%d objects left after the last referencing job was deleted", got)
		}
	})

	t.Run("phase 10: concurrent duplicate submissions fetch once", func(t *testing.T) {
		erin := e.login(t, "erin@example.com")
		path := fmt.Sprintf("/evolving/concurrent-%d", time.Now().UnixNano())
		const n = 6
		ids := make([]string, n)
		var wg sync.WaitGroup
		errs := make(chan string, n)
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				code, job := erin.json(t, "POST", "/v1/extractions", map[string]any{"urls": []string{fx + path}})
				if code != 202 {
					errs <- fmt.Sprintf("submit %d: %d %v", i, code, job)
					return
				}
				ids[i] = job["job_id"].(string)
			}(i)
		}
		wg.Wait()
		close(errs)
		for msg := range errs {
			t.Fatal(msg)
		}
		fetched, reused := 0, 0
		for _, id := range ids {
			s := sourceOf(t, erin.waitTerminal(t, id))
			if s["status"] != "succeeded" {
				t.Fatalf("source %v", s)
			}
			switch s["change_kind"] {
			case "first":
				fetched++
			case "reused":
				reused++
			}
		}
		if fetched != 1 || reused != n-1 || e.fetches(t, path) != 1 {
			t.Errorf("fetched=%d reused=%d server fetches=%d", fetched, reused, e.fetches(t, path))
		}
	})
}
