// Phase 8 end-to-end: accounts and sessions, CSRF, ownership across users,
// per-user and legacy keys, retry, export, full-text search, and permanent
// deletion (database rows AND stored objects) against the real stack.
package e2e_test

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/auth"
	"github.com/minio/minio-go/v7"
)

const userPassword = "correct horse battery staple"

type session struct {
	e      *xenv
	cookie *http.Cookie
	csrf   string
	bearer string
}

func (e *xenv) login(t *testing.T, email string) *session {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"email": email, "password": userPassword})
	resp, err := http.Post(e.api.URL+"/v1/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&m)
	if resp.StatusCode != 200 {
		t.Fatalf("login %s: %d %v", email, resp.StatusCode, m)
	}
	s := &session{e: e, csrf: m["csrf_token"].(string)}
	for _, c := range resp.Cookies() {
		if c.Name == auth.SessionCookie {
			s.cookie = c
		}
	}
	if s.cookie == nil || !s.cookie.HttpOnly {
		t.Fatalf("session cookie missing or not HttpOnly: %+v", resp.Cookies())
	}
	return s
}

// do sends a request as this session (cookie + CSRF), or as a bearer key.
func (s *session) do(t *testing.T, method, path string, body any, csrf bool) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, s.e.api.URL+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if s.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+s.bearer)
	} else {
		req.AddCookie(s.cookie)
		if csrf {
			req.Header.Set(auth.CSRFHeader, s.csrf)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (s *session) json(t *testing.T, method, path string, body any) (int, map[string]any) {
	code, b := s.do(t, method, path, body, true)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return code, m
}

func (s *session) waitTerminal(t *testing.T, jobID string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		_, j := s.json(t, "GET", "/v1/extractions/"+jobID, nil)
		switch j["status"] {
		case "succeeded", "failed", "partially_succeeded":
			return j
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s not terminal: %v", jobID, j)
		}
		time.Sleep(time.Second)
	}
}

func phase8Subtests(t *testing.T, ctx context.Context, e *xenv) {
	fx := "http://" + fixHost
	for _, email := range []string{"alice@example.com", "bob@example.com"} {
		if _, err := e.auth.CreateUser(ctx, email, userPassword, "user"); err != nil {
			t.Fatalf("create user: %v", err)
		}
	}

	t.Run("phase 8: accounts, ownership, retry, export, search, delete", func(t *testing.T) {
		alice, bob := e.login(t, "alice@example.com"), e.login(t, "bob@example.com")
		flaky := fmt.Sprintf("%s/flaky/%d", fx, time.Now().UnixNano())
		body := map[string]any{"urls": []string{fx + "/fixtures/news.html?u=alice", flaky}}

		// CSRF is required for session mutations.
		if code, _ := alice.do(t, "POST", "/v1/extractions", body, false); code != 403 {
			t.Fatalf("submit without CSRF: %d", code)
		}
		code, job := alice.json(t, "POST", "/v1/extractions", body)
		if code != 202 {
			t.Fatalf("submit %d %v", code, job)
		}
		jobID := job["job_id"].(string)
		j := alice.waitTerminal(t, jobID)
		if j["status"] != "partially_succeeded" {
			t.Fatalf("first run status %v", j["status"])
		}

		// Ownership: Bob and the legacy service key cannot see Alice's job; search is scoped.
		if code, _ := bob.json(t, "GET", "/v1/extractions/"+jobID, nil); code != 404 {
			t.Errorf("bob reads alice's job: %d", code)
		}
		if code, _, _ := e.call(t, "GET", "/v1/extractions/"+jobID, nil, nil); code != 404 {
			t.Errorf("service key reads alice's job: %d", code)
		}
		_, bs := bob.json(t, "GET", "/v1/search?q=rainfall", nil)
		if len(bs["data"].([]any)) != 0 {
			t.Errorf("bob's search returned alice's data: %v", bs["data"])
		}
		code, as := alice.json(t, "GET", "/v1/search?q=record+rainfall&source_type=html", nil)
		hits, _ := as["data"].([]any)
		if code != 200 || len(hits) == 0 {
			t.Fatalf("alice search: %d %v", code, as)
		}
		hit := hits[0].(map[string]any)
		if hit["job_id"] != jobID || !strings.Contains(hit["snippet"].(string), "[[") {
			t.Errorf("search hit %v", hit)
		}

		// Retry: the failed (flaky) source runs again and now succeeds.
		code, rj := alice.json(t, "POST", "/v1/extractions/"+jobID+"/retry", nil)
		if code != 202 {
			t.Fatalf("retry %d %v", code, rj)
		}
		j = alice.waitTerminal(t, jobID)
		var flakyAttempts float64
		for _, s := range j["sources"].([]any) {
			src := s.(map[string]any)
			if src["url"] == flaky {
				flakyAttempts = src["attempts"].(float64)
				if src["status"] != "succeeded" {
					t.Errorf("retried source %v", src)
				}
			}
		}
		if j["status"] != "succeeded" || flakyAttempts != 2 {
			t.Errorf("after retry: status=%v attempts=%v", j["status"], flakyAttempts)
		}
		if code, _ := alice.json(t, "POST", "/v1/extractions/"+jobID+"/retry", nil); code != 409 {
			t.Errorf("second retry with nothing failed: %d", code)
		}

		// Job result summary and exports.
		_, sum := alice.json(t, "GET", "/v1/extractions/"+jobID+"/result", nil)
		if len(sum["sources"].([]any)) != 2 {
			t.Errorf("summary %v", sum)
		}
		code, csvBody := alice.do(t, "GET", "/v1/extractions/"+jobID+"/download?format=csv", nil, false)
		rows, _ := csv.NewReader(bytes.NewReader(csvBody)).ReadAll()
		if code != 200 || len(rows) != 3 {
			t.Errorf("csv export %d rows=%d", code, len(rows))
		}
		code, jsonBody := alice.do(t, "GET", "/v1/extractions/"+jobID+"/download?format=json", nil, false)
		var exp struct {
			Sources []struct {
				Result map[string]any `json:"result"`
			} `json:"sources"`
		}
		if code != 200 || json.Unmarshal(jsonBody, &exp) != nil || len(exp.Sources) != 2 || exp.Sources[0].Result == nil {
			t.Errorf("json export %d %.200s", code, jsonBody)
		}

		// A per-user API key acts as Alice.
		code, k := alice.json(t, "POST", "/v1/auth/keys", map[string]string{"name": "e2e"})
		if code != 201 {
			t.Fatalf("create key %d %v", code, k)
		}
		aliceKey := &session{e: e, bearer: k["token"].(string)}
		if code, _ := aliceKey.json(t, "GET", "/v1/extractions/"+jobID, nil); code != 200 {
			t.Errorf("alice's key cannot read her job: %d", code)
		}

		// List filters and keyset pagination against PostgreSQL: three jobs paged one at a time.
		mine := map[string]bool{jobID: true}
		for i := 0; i < 2; i++ {
			code, more := alice.json(t, "POST", "/v1/extractions", map[string]any{"urls": []string{fmt.Sprintf("%s/fixtures/news.html?u=alice-%d", fx, i)}})
			if code != 202 {
				t.Fatalf("submit %d %v", code, more)
			}
			id := more["job_id"].(string)
			mine[id] = true
			alice.waitTerminal(t, id)
		}
		seen := map[string]int{}
		cursor := ""
		for page := 0; page < 10; page++ {
			path := "/v1/extractions?limit=1&status=succeeded"
			if cursor != "" {
				path += "&cursor=" + cursor
			}
			code, lst := alice.json(t, "GET", path, nil)
			if code != 200 {
				t.Fatalf("list %d %v", code, lst)
			}
			for _, d := range lst["data"].([]any) {
				seen[d.(map[string]any)["job_id"].(string)]++
			}
			next, _ := lst["page"].(map[string]any)["next_cursor"].(string)
			if next == "" {
				break
			}
			cursor = next
		}
		if len(seen) != len(mine) {
			t.Errorf("paged list returned %v, want alice's %v", seen, mine)
		}
		for id, n := range seen {
			if !mine[id] || n != 1 {
				t.Errorf("paged list: job %s seen %d times (alice's: %v)", id, n, mine[id])
			}
		}
		for _, q := range []string{"status=failed", "created_from=" + time.Now().Add(time.Hour).UTC().Format(time.RFC3339)} {
			if code, lst := alice.json(t, "GET", "/v1/extractions?"+q, nil); code != 200 || len(lst["data"].([]any)) != 0 {
				t.Errorf("list ?%s: %d %v", q, code, lst["data"])
			}
		}
		if _, lst := bob.json(t, "GET", "/v1/extractions", nil); len(lst["data"].([]any)) != 0 {
			t.Errorf("bob's list shows other users' jobs: %v", lst["data"])
		}

		// Delete: hidden at once, then rows and stored objects are purged.
		prefix := "extraction/v1/" + jobID + "/"
		before := 0
		for range e.mc.ListObjects(ctx, s3Bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
			before++
		}
		if before == 0 {
			t.Fatal("expected stored objects before delete")
		}
		if code, _ := bob.json(t, "DELETE", "/v1/extractions/"+jobID, nil); code != 404 {
			t.Errorf("bob deletes alice's job: %d", code)
		}
		if code, d := alice.json(t, "DELETE", "/v1/extractions/"+jobID, nil); code != 202 || d["status"] != "deleting" {
			t.Fatalf("delete %d %v", code, d)
		}
		if code, _ := alice.json(t, "GET", "/v1/extractions/"+jobID, nil); code != 404 {
			t.Errorf("deleted job still readable: %d", code)
		}
		deadline := time.Now().Add(30 * time.Second)
		for {
			var rows int
			_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM extraction_jobs WHERE job_id = $1`, jobID).Scan(&rows)
			objs := 0
			for range e.mc.ListObjects(ctx, s3Bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
				objs++
			}
			if rows == 0 && objs == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("not purged: %d job rows, %d objects (had %d)", rows, objs, before)
			}
			time.Sleep(time.Second)
		}
		var orphans int
		_ = e.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM extraction_sources WHERE job_id = $1)
			+ (SELECT count(*) FROM extraction_results WHERE job_id = $1)`, jobID).Scan(&orphans)
		if orphans != 0 {
			t.Errorf("%d orphan rows after purge", orphans)
		}

		// Logout ends the session.
		if code, _ := alice.do(t, "POST", "/v1/auth/logout", nil, true); code != 204 {
			t.Errorf("logout %d", code)
		}
		if code, _ := alice.json(t, "GET", "/v1/auth/me", nil); code != 401 {
			t.Errorf("session after logout: %d", code)
		}
	})
}
