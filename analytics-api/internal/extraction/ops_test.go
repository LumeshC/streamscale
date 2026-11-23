package extraction

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
	"github.com/LumeshC/streamscale/pkg/extraction/contract"
)

const otherKey = "other-key-abcdefghijklmnop"

var errTestPublish = errors.New("kafka down")

func twoKeyEnv(t *testing.T) *tenv {
	return newTenv(t, keySpec("k1", testKey)+","+keySpec("k2", otherKey))
}

func asOther() map[string]string { return map[string]string{"Authorization": "Bearer " + otherKey} }

func submitOne(t *testing.T, e *tenv, url string) (jobID, sourceID string) {
	t.Helper()
	rec := e.do("POST", "/v1/extractions", `{"urls":["`+url+`"]}`, nil)
	if rec.Code != 202 {
		t.Fatalf("submit %d %s", rec.Code, rec.Body)
	}
	m := decode(t, rec)
	return m["job_id"].(string), m["sources"].([]any)[0].(map[string]any)["source_id"].(string)
}

func TestListFilters(t *testing.T) {
	e := twoKeyEnv(t)
	submitOne(t, e, "https://example.com/a")
	if rec := e.do("GET", "/v1/extractions?status=queued&created_from=2026-01-01T00:00:00Z&created_to=2027-01-01T00:00:00Z", "", nil); rec.Code != 200 {
		t.Fatalf("filters: %d %s", rec.Code, rec.Body)
	}
	if e.store.lastFilter.Status != "queued" || e.store.lastFilter.CreatedFrom == nil || e.store.lastFilter.CreatedTo == nil {
		t.Fatalf("filter not passed: %+v", e.store.lastFilter)
	}
	for _, q := range []string{"status=bogus", "created_from=yesterday",
		"created_from=2027-01-01T00:00:00Z&created_to=2026-01-01T00:00:00Z", "unknown=1"} {
		if rec := e.do("GET", "/v1/extractions?"+q, "", nil); rec.Code != 400 {
			t.Errorf("%s: %d", q, rec.Code)
		}
	}
}

func TestJobResultSummary(t *testing.T) {
	e := twoKeyEnv(t)
	jobID, sourceID := seedResult(t, e, 10)
	rec := e.do("GET", "/v1/extractions/"+jobID+"/result", "", nil)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	m := decode(t, rec)
	src := m["sources"].([]any)[0].(map[string]any)
	if src["source_id"] != sourceID || src["result_href"] == nil || len(src["artifacts"].([]any)) != 3 {
		t.Fatalf("summary %v", src)
	}
	if rec := e.do("GET", "/v1/extractions/"+jobID+"/result", "", asOther()); rec.Code != 404 {
		t.Fatalf("other owner: %d", rec.Code)
	}
}

func setFailed(e *tenv, jobID string, attempts int) {
	for i := range e.store.sources[jobID] {
		s := &e.store.sources[jobID][i]
		s.Status, s.Attempts, s.MaxAttempts = "failed", attempts, attempts
	}
}

func TestRetry(t *testing.T) {
	e := twoKeyEnv(t)
	jobID, sourceID := submitOne(t, e, "https://example.com/r")
	if rec := e.do("POST", "/v1/extractions/"+jobID+"/retry", "", nil); rec.Code != 409 ||
		errCode(t, rec) != httpx.CodeNothingToRetry {
		t.Fatalf("nothing to retry: %d %s", rec.Code, rec.Body)
	}
	setFailed(e, jobID, 3)
	before := len(e.pub.msgs)
	rec := e.do("POST", "/v1/extractions/"+jobID+"/retry", `{"source_ids":["`+sourceID+`"]}`, nil)
	if rec.Code != 202 {
		t.Fatalf("retry %d %s", rec.Code, rec.Body)
	}
	msgs := e.pub.msgs[before:]
	if len(msgs) != 1 || msgs[0].Topic != contract.TopicJobs {
		t.Fatalf("published %v", msgs)
	}
	if err := contract.Validate(contract.SchemaJob, msgs[0].Value); err != nil {
		t.Fatal(err)
	}
	var jm contract.JobMessage
	_ = json.Unmarshal(msgs[0].Value, &jm)
	if jm.Attempt != 4 || jm.MaxAttempts != 6 || jm.SourceID != sourceID {
		t.Fatalf("retry message attempt=%d max=%d", jm.Attempt, jm.MaxAttempts)
	}
	setFailed(e, jobID, MaxAttemptsCap)
	if rec := e.do("POST", "/v1/extractions/"+jobID+"/retry", "", nil); rec.Code != 409 ||
		errCode(t, rec) != httpx.CodeRetryLimit {
		t.Fatalf("retry limit: %d", rec.Code)
	}
	for _, body := range []string{`{"source_ids":["nope"]}`, `{"extra":1}`} {
		if rec := e.do("POST", "/v1/extractions/"+jobID+"/retry", body, nil); rec.Code != 400 {
			t.Errorf("%s: %d", body, rec.Code)
		}
	}
	if rec := e.do("POST", "/v1/extractions/"+jobID+"/retry", "", asOther()); rec.Code != 404 {
		t.Fatalf("other owner retry: %d", rec.Code)
	}
}

func TestDelete(t *testing.T) {
	e := twoKeyEnv(t)
	jobID, _ := submitOne(t, e, "https://example.com/d")
	if rec := e.do("DELETE", "/v1/extractions/"+jobID, "", asOther()); rec.Code != 404 {
		t.Fatalf("other owner delete: %d", rec.Code)
	}
	rec := e.do("DELETE", "/v1/extractions/"+jobID, "", nil)
	if rec.Code != 202 || decode(t, rec)["status"] != "deleting" {
		t.Fatalf("delete %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", "/v1/extractions/"+jobID, "", nil); rec.Code != 404 {
		t.Fatalf("deleted job still readable: %d", rec.Code)
	}
	if rec := e.do("DELETE", "/v1/extractions/"+jobID, "", nil); rec.Code != 202 {
		t.Fatalf("repeat delete must be idempotent: %d", rec.Code)
	}
}

func TestDownloadExports(t *testing.T) {
	e := twoKeyEnv(t)
	jobID, _ := seedResult(t, e, 10)
	src := &e.store.sources[jobID][0]
	title := "=HYPERLINK(\"http://evil\")"
	e.store.results[src.ID].Title = &title

	rec := e.do("GET", "/v1/extractions/"+jobID+"/download?format=csv", "", nil)
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv") ||
		!strings.HasPrefix(rec.Header().Get("Content-Disposition"), "attachment") ||
		rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("csv headers %d %v", rec.Code, rec.Header())
	}
	rows, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	if err != nil || len(rows) != 2 || rows[0][0] != "url" {
		t.Fatalf("csv %v %v", rows, err)
	}
	if !strings.HasPrefix(rows[1][4], "'=") {
		t.Fatalf("formula not neutralized: %q", rows[1][4])
	}

	rec = e.do("GET", "/v1/extractions/"+jobID+"/download", "", nil)
	var doc struct {
		JobID   string `json:"job_id"`
		Sources []struct {
			Result map[string]any `json:"result"`
		} `json:"sources"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || doc.JobID != jobID || len(doc.Sources) != 1 ||
		doc.Sources[0].Result["schema_version"] != contract.ResultSchemaVersion {
		t.Fatalf("json export %v %s", err, rec.Body)
	}
	if rec := e.do("GET", "/v1/extractions/"+jobID+"/download?format=xml", "", nil); rec.Code != 400 {
		t.Fatalf("bad format: %d", rec.Code)
	}
	if rec := e.do("GET", "/v1/extractions/"+jobID+"/download", "", asOther()); rec.Code != 404 {
		t.Fatalf("other owner export: %d", rec.Code)
	}
}

func TestSearch(t *testing.T) {
	e := twoKeyEnv(t)
	jobID, sourceID := submitOne(t, e, "https://example.com/s")
	otherJob := ""
	{
		rec := e.do("POST", "/v1/extractions", `{"urls":["https://example.org/x"]}`, asOther())
		otherJob = decode(t, rec)["job_id"].(string)
	}
	title := "Rivers rise"
	for i := 0; i < 3; i++ {
		e.store.search = append(e.store.search, SearchHit{JobID: jobID, SourceID: sourceID, URL: "https://example.com/s",
			Title: &title, SourceType: "html", Snippet: "the [[rivers]] rise", Extracted: time.Now()})
	}
	e.store.search = append(e.store.search, SearchHit{JobID: otherJob, SourceID: sourceID, URL: "https://example.org/x",
		SourceType: "html", Snippet: "secret"})

	rec := e.do("GET", "/v1/search?q=rivers&limit=2&source_type=html", "", nil)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	m := decode(t, rec)
	data := m["data"].([]any)
	next := m["page"].(map[string]any)["next_cursor"]
	if len(data) != 2 || next == nil || e.store.lastSearch.SourceType != "html" {
		t.Fatalf("page 1: %d next=%v", len(data), next)
	}
	rec = e.do("GET", "/v1/search?q=rivers&limit=2&cursor="+next.(string), "", nil)
	if data := decode(t, rec)["data"].([]any); len(data) != 1 || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("page 2: %s", rec.Body)
	}
	for _, q := range []string{"q=a", "q=" + strings.Repeat("x", 201), "", "q=ok&source_type=exe", "q=ok&job_id=1",
		"q=ok&limit=51", "q=ok&cursor=zzz"} {
		if rec := e.do("GET", "/v1/search?"+q, "", nil); rec.Code != 400 {
			t.Errorf("%s: %d", q, rec.Code)
		}
	}
	if rec := e.do("GET", "/v1/search?q=rivers", "", map[string]string{"Authorization": ""}); rec.Code != 401 {
		t.Fatalf("unauthenticated search: %d", rec.Code)
	}
}

// Retried sources must be committed before their message is published, and the
// sweeper must re-dispatch them with attempt n+1 (not 1).
func TestRetryDispatchOrderAndSweeperAttempt(t *testing.T) {
	e := twoKeyEnv(t)
	jobID, _ := submitOne(t, e, "https://example.com/o")
	setFailed(e, jobID, 2)
	e.pub.err = errTestPublish
	if rec := e.do("POST", "/v1/extractions/"+jobID+"/retry", "", nil); rec.Code != 202 {
		t.Fatalf("retry with Kafka down must still be accepted (sweeper dispatches): %d", rec.Code)
	}
	if st := e.store.sources[jobID][0].Status; st != "pending_dispatch" {
		t.Fatalf("status after failed publish %q", st)
	}
	svc := e.hd.Service
	ps := PendingSource{Source: e.store.sources[jobID][0], Job: *e.store.jobs[jobID]}
	var jm contract.JobMessage
	_ = json.Unmarshal(svc.jobMessage(ps.Job, ps.Source, ps.Attempts+1, nil, nil).Value, &jm)
	if jm.Attempt != 3 {
		t.Fatalf("re-dispatch attempt %d, want 3", jm.Attempt)
	}
}
