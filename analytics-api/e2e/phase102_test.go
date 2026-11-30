// Phase 10.2 end-to-end: content-addressed storage (identical content stored once, unchanged
// refreshes store nothing), the cleanup job (grace period, objects still referenced are
// kept), retention policies, and account deletion removing everything.
package e2e_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/extraction"
	"github.com/minio/minio-go/v7"
)

func phase102Subtests(t *testing.T, ctx context.Context, e *xenv) {
	fx := "http://" + fixHost
	u, err := e.auth.CreateUser(ctx, "fay@example.com", userPassword, "user")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	owner := "user:" + u.ID
	sum := sha256.Sum256([]byte(owner))
	ownerPrefix := extraction.ObjectsPrefix + hex.EncodeToString(sum[:])[:16] + "/"

	cleanup := func(lc extraction.Lifecycle) extraction.CleanupReport {
		t.Helper()
		lc.Grace = time.Hour
		svc := &extraction.Service{Objects: e.objects, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			Settings: extraction.Settings{Lifecycle: lc}}
		rep := svc.RunCleanup(ctx, extraction.NewPostgres(e.pool))
		if rep.Error != "" {
			t.Fatalf("cleanup: %s", rep.Error)
		}
		return rep
	}
	registry := func() int {
		var n int
		if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM extraction_objects WHERE owner = $1`, owner).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	inS3 := func(prefix string) map[string]bool {
		out := map[string]bool{}
		for o := range e.mc.ListObjects(ctx, s3Bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
			if o.Err != nil {
				t.Fatal(o.Err)
			}
			out[o.Key] = true
		}
		return out
	}
	keys := func(sourceID string) (raw, text *string) {
		if err := e.pool.QueryRow(ctx, `SELECT raw_object_key, text_object_key FROM extraction_results WHERE source_id = $1`,
			sourceID).Scan(&raw, &text); err != nil {
			t.Fatal(err)
		}
		return raw, text
	}
	ageObjects := func() {
		if _, err := e.pool.Exec(ctx, `UPDATE extraction_objects SET last_referenced_at = now() - interval '2 hours'
			WHERE owner = $1`, owner); err != nil {
			t.Fatal(err)
		}
	}
	waitGone := func(jobID string) {
		t.Helper()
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

	t.Run("phase 10.2: storage, cleanup, retention and account deletion", func(t *testing.T) {
		fay := e.login(t, "fay@example.com")
		submit := func(body map[string]any) map[string]any {
			t.Helper()
			code, job := fay.json(t, "POST", "/v1/extractions", body)
			if code != 202 {
				t.Fatalf("submit %d %v", code, job)
			}
			return fay.waitTerminal(t, job["job_id"].(string))
		}

		// 1. Two different URLs with identical bytes: one stored copy, shared by both results.
		j1 := submit(map[string]any{"urls": []string{fx + "/fixtures/article.html"}})
		s1 := sourceOf(t, j1)
		n1 := registry()
		j2 := submit(map[string]any{"urls": []string{fx + "/fixtures/article.html?copy=1"}})
		s2 := sourceOf(t, j2)
		if s1["status"] != "succeeded" || s2["status"] != "succeeded" || s2["change_kind"] != "first" {
			t.Fatalf("sources %v / %v", s1, s2)
		}
		r1, _ := keys(s1["source_id"].(string))
		r2, _ := keys(s2["source_id"].(string))
		if n1 == 0 || registry() != n1 || r1 == nil || r2 == nil || *r1 != *r2 || !inS3(ownerPrefix)[*r1] {
			t.Fatalf("identical content stored twice: registry %d → %d, raw %v %v", n1, registry(), r1, r2)
		}

		// 2. Refresh with unchanged (normalized) content: the new result references the stored
		// version, nothing new is stored, although the raw bytes differ (clock time).
		path := fmt.Sprintf("/evolving/storage-%d", time.Now().UnixNano())
		ja := submit(map[string]any{"urls": []string{fx + path}})
		a := sourceOf(t, ja)
		before := registry()
		b := sourceOf(t, submit(map[string]any{"urls": []string{fx + path}, "refresh": true}))
		if b["change_kind"] != "unchanged" || e.fetches(t, path) != 2 {
			t.Fatalf("refresh: %v fetches=%d", b, e.fetches(t, path))
		}
		ra, ta := keys(a["source_id"].(string))
		rb, tb := keys(b["source_id"].(string))
		if registry() != before || *ra != *rb || *ta != *tb {
			t.Fatalf("unchanged refresh stored new objects: %d → %d", before, registry())
		}

		// 3. Deleting the two article jobs leaves their stored object unreferenced: the cleanup
		// keeps it during the grace period and deletes it afterwards. Objects of the evolving
		// page are still referenced and stay.
		for _, j := range []map[string]any{j1, j2} {
			if code, _ := fay.json(t, "DELETE", "/v1/extractions/"+j["job_id"].(string), nil); code != 202 {
				t.Fatalf("delete %d", code)
			}
			waitGone(j["job_id"].(string))
		}
		if !inS3(ownerPrefix)[*r1] {
			t.Fatal("purge deleted a content-addressed object (the cleanup owns those)")
		}
		if rep := cleanup(extraction.Lifecycle{}); inS3(ownerPrefix)[*r1] == false || rep.ObjectsDeleted != 0 {
			t.Fatalf("object deleted within the grace period: %+v", rep)
		}
		ageObjects()
		rep := cleanup(extraction.Lifecycle{})
		left := inS3(ownerPrefix)
		if rep.ObjectsDeleted == 0 || left[*r1] || !left[*ra] || !left[*ta] {
			t.Fatalf("garbage collection: %+v article=%v evolving=%v/%v", rep, left[*r1], left[*ra], left[*ta])
		}

		// 4. Raw-file retention: the old result loses its raw file (404 "expired"), keeps its
		// text; the file stays while the newer result still references it.
		if _, err := e.pool.Exec(ctx, `UPDATE extraction_results SET extracted_at = now() - interval '40 days'
			WHERE source_id = $1`, a["source_id"]); err != nil {
			t.Fatal(err)
		}
		if rep := cleanup(extraction.Lifecycle{RawDays: 30}); rep.RawExpired != 1 {
			t.Fatalf("raw retention: %+v", rep)
		}
		base := "/v1/extractions/" + ja["job_id"].(string) + "/sources/" + a["source_id"].(string)
		if code, body := fay.do(t, "GET", base+"/artifacts/raw", nil, false); code != 404 ||
			!contains(body, "raw file expired") {
			t.Fatalf("expired raw: %d %s", code, body)
		}
		if code, _ := fay.do(t, "GET", base+"/artifacts/text", nil, false); code != 200 {
			t.Fatalf("text after raw retention: %d", code)
		}
		ageObjects()
		cleanup(extraction.Lifecycle{})
		if !inS3(ownerPrefix)[*ra] {
			t.Fatal("raw file deleted while another result references it")
		}

		// 5. Version retention: a changed page makes version 2; keeping 1 prunes version 1.
		c := sourceOf(t, submit(map[string]any{"urls": []string{fx + path}, "refresh": true}))
		if c["version"].(float64) != 2 {
			t.Fatalf("changed: %v", c)
		}
		if rep := cleanup(extraction.Lifecycle{VersionsKeep: 1}); rep.VersionsPruned < 1 {
			t.Fatalf("version retention: %+v", rep)
		}
		code, doc := fay.json(t, "GET", "/v1/documents/"+c["document_id"].(string), nil)
		if vs, _ := doc["versions"].([]any); code != 200 || len(vs) != 1 || vs[0].(map[string]any)["version"].(float64) != 2 {
			t.Fatalf("versions after pruning: %d %v", code, doc["versions"])
		}

		// 6. Result retention: a job older than the limit is deleted with a reason.
		if _, err := e.pool.Exec(ctx, `UPDATE extraction_jobs SET created_at = now() - interval '400 days'
			WHERE job_id = $1`, ja["job_id"]); err != nil {
			t.Fatal(err)
		}
		if rep := cleanup(extraction.Lifecycle{ResultsDays: 365}); rep.JobsExpired != 1 {
			t.Fatalf("result retention: %+v", rep)
		}
		var reason string
		_ = e.pool.QueryRow(ctx, `SELECT coalesce(delete_reason, '') FROM extraction_jobs WHERE job_id = $1`,
			ja["job_id"]).Scan(&reason)
		if reason != "retention" && reason != "" {
			t.Fatalf("delete reason %q", reason)
		}
		waitGone(ja["job_id"].(string))

		// 7. Account deletion: wrong password refused (session kept), then everything goes.
		if code, _ := fay.json(t, "DELETE", "/v1/me", map[string]any{"password": "nope", "confirm": "DELETE"}); code != 403 {
			t.Fatalf("wrong password: %d", code)
		}
		if code, _ := fay.json(t, "GET", "/v1/auth/me", nil); code != 200 {
			t.Fatalf("session ended by a wrong password: %d", code)
		}
		code, del := fay.json(t, "DELETE", "/v1/me", map[string]any{"password": userPassword, "confirm": "DELETE"})
		if code != 200 || del["deleted"] != true {
			t.Fatalf("delete account: %d %v", code, del)
		}
		if code, _ := fay.json(t, "GET", "/v1/auth/me", nil); code != 401 {
			t.Fatalf("session after deletion: %d", code)
		}
		deadline := time.Now().Add(30 * time.Second)
		for {
			var jobs, docs, users int
			_ = e.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM extraction_jobs WHERE owner = $1),
				(SELECT count(*) FROM extraction_documents WHERE owner = $1),
				(SELECT count(*) FROM users WHERE user_id = $2)`, owner, u.ID).Scan(&jobs, &docs, &users)
			if jobs == 0 && docs == 0 && users == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("left after account deletion: jobs=%d documents=%d users=%d", jobs, docs, users)
			}
			time.Sleep(time.Second)
		}
		ageObjects()
		cleanup(extraction.Lifecycle{})
		if n, left := registry(), inS3(ownerPrefix); n != 0 || len(left) != 0 {
			t.Fatalf("stored objects left after account deletion: registry=%d s3=%d", n, len(left))
		}
		var ai int
		_ = e.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM ai_runs WHERE owner = $1) +
			(SELECT count(*) FROM ai_chunks WHERE owner = $1)`, owner).Scan(&ai)
		if ai != 0 {
			t.Fatalf("AI outputs left: %d", ai)
		}
	})
}

func contains(b []byte, s string) bool { return strings.Contains(string(b), s) }
