package extraction

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/auth"
	"github.com/LumeshC/streamscale/analytics-api/internal/handler"
	"github.com/LumeshC/streamscale/analytics-api/internal/httpx"
	"github.com/LumeshC/streamscale/pkg/extraction/contract"
	"github.com/LumeshC/streamscale/pkg/netguard"
)

const testKey = "test-key-0123456789abcdef"

func keySpec(id, key string) string {
	sum := sha256.Sum256([]byte(key))
	return id + ":" + hex.EncodeToString(sum[:])
}

// ---- fakes ----

type fakeStore struct {
	mu         sync.Mutex
	jobs       map[string]*Job
	sources    map[string][]Source
	results    map[string]*ResultRow
	byIdem     map[string]string
	createErr  error
	marked     []string
	lastFilter JobFilter
	deleted    []string
	search     []SearchHit
	lastSearch SearchQuery
}

func (f *fakeStore) ResultSummaries(_ context.Context, owner, jobID string) ([]SourceSummary, error) {
	j, ok := f.jobs[jobID]
	if !ok || j.Owner != owner || j.Status == "deleting" {
		return nil, ErrNotFound
	}
	var out []SourceSummary
	for _, src := range f.sources[jobID] {
		ss := SourceSummary{Source: src}
		if r, ok := f.results[src.ID]; ok {
			a := r.Attempt
			ss.ResultAttempt, ss.Title, ss.TextExcerpt, ss.TextLength = &a, r.Title, r.TextExcerpt, r.TextLength
			ss.RawObjectKey, ss.ResultObjectKey, ss.TextObjectKey = r.RawObjectKey, &r.ResultObjectKey, r.TextObjectKey
		}
		out = append(out, ss)
	}
	return out, nil
}

func (f *fakeStore) Retry(_ context.Context, owner, jobID string, ids []string, extra int) (*Job, []Source, error) {
	j, ok := f.jobs[jobID]
	if !ok || j.Owner != owner || j.Status == "deleting" {
		return nil, nil, ErrNotFound
	}
	var retry []Source
	failed := 0
	for i, src := range f.sources[jobID] {
		if src.Status != "failed" {
			continue
		}
		failed++
		if src.Attempts >= MaxAttemptsCap {
			continue
		}
		src.Status, src.MaxAttempts = "pending_dispatch", min(src.Attempts+extra, MaxAttemptsCap)
		f.sources[jobID][i] = src
		retry = append(retry, src)
	}
	if failed == 0 {
		return nil, nil, ErrNothingToRetry
	}
	if len(retry) == 0 {
		return nil, nil, ErrRetryLimit
	}
	return j, retry, nil
}

func (f *fakeStore) RequestDelete(_ context.Context, owner, jobID string, _ time.Time) error {
	j, ok := f.jobs[jobID]
	if !ok || j.Owner != owner {
		return ErrNotFound
	}
	j.Status = "deleting"
	f.deleted = append(f.deleted, jobID)
	return nil
}

func (f *fakeStore) Search(_ context.Context, owner string, q SearchQuery) ([]SearchHit, error) {
	f.lastSearch = q
	var out []SearchHit
	for _, h := range f.search {
		if f.jobs[h.JobID] != nil && f.jobs[h.JobID].Owner == owner {
			out = append(out, h)
		}
	}
	if q.Offset < len(out) {
		out = out[q.Offset:]
	} else {
		out = nil
	}
	if len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, nil
}

func newFakeStore() *fakeStore {
	return &fakeStore{jobs: map[string]*Job{}, sources: map[string][]Source{}, results: map[string]*ResultRow{}, byIdem: map[string]string{}}
}

func (f *fakeStore) CreateJob(_ context.Context, job Job, sources []Source, _ time.Duration) (*Job, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return nil, false, f.createErr
	}
	if job.IdempotencyKey != "" {
		if id, ok := f.byIdem[job.Owner+"/"+job.IdempotencyKey]; ok {
			return f.jobs[id], false, nil
		}
		f.byIdem[job.Owner+"/"+job.IdempotencyKey] = job.ID
	}
	j := job
	f.jobs[job.ID] = &j
	f.sources[job.ID] = append([]Source(nil), sources...)
	return nil, true, nil
}

func (f *fakeStore) MarkDispatched(_ context.Context, ids []string, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.marked = append(f.marked, ids...)
	for jid, ss := range f.sources {
		for i := range ss {
			for _, id := range ids {
				if ss[i].ID == id {
					f.sources[jid][i].Status = contract.SourceQueued
				}
			}
		}
	}
	return nil
}

func (f *fakeStore) GetJob(_ context.Context, owner, jobID string) (*Job, []Source, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	j, ok := f.jobs[jobID]
	if !ok || j.Owner != owner || j.Status == "deleting" {
		return nil, nil, ErrNotFound
	}
	return j, f.sources[jobID], nil
}

func (f *fakeStore) ListJobs(_ context.Context, owner string, flt JobFilter, after *JobCursor, limit int) ([]Job, error) {
	f.lastFilter = flt
	var out []Job
	for _, j := range f.jobs {
		if j.Owner == owner && j.Status != "deleting" && (flt.Status == "" || j.Status == flt.Status) {
			out = append(out, *j)
		}
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeStore) GetResult(_ context.Context, owner, jobID, sourceID string) (*ResultRow, []Link, error) {
	j, ok := f.jobs[jobID]
	r, ok2 := f.results[sourceID]
	if !ok || !ok2 || j.Owner != owner || j.Status == "deleting" {
		return nil, nil, ErrNotFound
	}
	return r, []Link{{URL: "https://example.com/b", Kind: "anchor"}}, nil
}

func (f *fakeStore) Ping(context.Context) error { return nil }

type fakePub struct {
	mu   sync.Mutex
	msgs []Outgoing
	err  error
}

func (p *fakePub) Publish(_ context.Context, m []Outgoing) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return p.err
	}
	p.msgs = append(p.msgs, m...)
	return nil
}
func (p *fakePub) Close() error { return nil }

type fakeObjects map[string][]byte

func (o fakeObjects) Get(_ context.Context, key string) (io.ReadCloser, int64, error) {
	b, ok := o[key]
	if !ok {
		return nil, 0, ErrObjectNotFound
	}
	return io.NopCloser(bytes.NewReader(b)), int64(len(b)), nil
}
func (o fakeObjects) Size(_ context.Context, key string) (int64, error) {
	b, ok := o[key]
	if !ok {
		return 0, ErrObjectNotFound
	}
	return int64(len(b)), nil
}
func (o fakeObjects) Ping(context.Context) error { return nil }
func (o fakeObjects) DeleteExcept(_ context.Context, prefix string, extra []string, keep map[string]bool) error {
	for k := range o {
		if strings.HasPrefix(k, prefix) && !keep[k] {
			delete(o, k)
		}
	}
	for _, k := range extra {
		if !keep[k] {
			delete(o, k)
		}
	}
	return nil
}
func (o fakeObjects) DeleteKeys(_ context.Context, keys []string) error {
	for _, k := range keys {
		delete(o, k)
	}
	return nil
}
func (o fakeObjects) DeletePrefix(_ context.Context, prefix string) error {
	for k := range o {
		if strings.HasPrefix(k, prefix) {
			delete(o, k)
		}
	}
	return nil
}

type denyLimiter struct{}

func (denyLimiter) Allow(context.Context, string) (bool, time.Duration) {
	return false, 30 * time.Second
}

type tenv struct {
	store *fakeStore
	pub   *fakePub
	objs  fakeObjects
	h     http.Handler
	logs  *bytes.Buffer
	hd    *Handler
}

func newTenv(t *testing.T, keys string) *tenv {
	t.Helper()
	k, err := auth.ParseEnvKeys(keys)
	if err != nil {
		t.Fatal(err)
	}
	logs := &bytes.Buffer{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	e := &tenv{store: newFakeStore(), pub: &fakePub{}, objs: fakeObjects{}, logs: logs}
	e.hd = &Handler{
		Service: &Service{Store: e.store, Publisher: e.pub, Log: log, Settings: Settings{
			MaxAttempts: 3, RetryBase: 30 * time.Second, RetryMax: 600 * time.Second,
			SweepInterval: time.Second, DispatchGrace: time.Second,
			Topics: Topics{Jobs: contract.TopicJobs, Retry: contract.TopicRetry,
				Documents: contract.TopicDocuments, DocumentsRetry: contract.TopicDocumentsRetry, Completed: contract.TopicCompleted,
				Failed: contract.TopicFailed, Processed: contract.TopicProcessed, DLQ: contract.TopicDLQ},
		}},
		Auth: &auth.Service{Env: k}, Limiter: NoLimit{}, Objects: e.objs, Policy: netguard.DefaultPolicy(),
		MaxURLsPerJob: 100, ArtifactTimeout: 5 * time.Second, Log: log,
	}
	e.h = handler.New(handler.Options{Log: log, MethodRoutes: e.hd.Routes(), SkipTimeout: IsArtifactRequest}).
		Router(log, 5*time.Second)
	return e
}

func (e *tenv) do(method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+testKey)
	for k, v := range hdr {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	return m
}

func errCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	m := decode(t, rec)
	e, _ := m["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

// ---- tests ----

func TestAuth(t *testing.T) {
	e := newTenv(t, keySpec("k1", testKey))
	body := `{"urls":["https://example.com/"]}`

	rec := e.do("POST", "/v1/extractions", body, map[string]string{"Authorization": ""})
	if rec.Code != 401 || rec.Header().Get("WWW-Authenticate") == "" || errCode(t, rec) != httpx.CodeUnauthorized {
		t.Fatalf("missing key: %d %s", rec.Code, rec.Body)
	}
	rec = e.do("POST", "/v1/extractions", body, map[string]string{"Authorization": "Bearer wrong"})
	if rec.Code != 401 {
		t.Fatalf("wrong key: %d", rec.Code)
	}
	rec = e.do("GET", "/v1/extractions", "", map[string]string{"Authorization": "Basic " + testKey})
	if rec.Code != 401 {
		t.Fatalf("basic scheme accepted: %d", rec.Code)
	}
	if rec = e.do("POST", "/v1/extractions", body, nil); rec.Code != 202 {
		t.Fatalf("valid key: %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(e.logs.String(), testKey) {
		t.Fatal("API key leaked into logs")
	}

	// Phase 8: with accounts, extraction is always mounted; no matching credential is 401.
	none := newTenv(t, "")
	if rec := none.do("POST", "/v1/extractions", body, nil); rec.Code != 401 || errCode(t, rec) != httpx.CodeUnauthorized {
		t.Fatalf("no keys configured: %d", rec.Code)
	}
}

func TestSubmitValidation(t *testing.T) {
	e := newTenv(t, keySpec("k1", testKey))
	rec := e.do("POST", "/v1/extractions",
		`{"urls":["https://example.com/","ftp://x.com/","http://127.0.0.1/","https://user:secretpw@example.com/","https://EXAMPLE.com/#x","http://postgres:5432/"],"profile":"weird","render":"sometimes"}`, nil)
	if rec.Code != 400 {
		t.Fatalf("status %d", rec.Code)
	}
	m := decode(t, rec)
	details := m["error"].(map[string]any)["details"].([]any)
	fields := map[string]bool{}
	for _, d := range details {
		fields[d.(map[string]any)["field"].(string)] = true
	}
	for _, f := range []string{"urls[1]", "urls[2]", "urls[3]", "urls[4]", "urls[5]", "profile", "render"} {
		if !fields[f] {
			t.Errorf("missing error for %s: %v", f, details)
		}
	}
	if strings.Contains(rec.Body.String(), "secretpw") {
		t.Fatal("URL credentials echoed in error body")
	}
	if len(e.store.jobs) != 0 || len(e.pub.msgs) != 0 {
		t.Fatal("invalid batch created something")
	}

	cases := []struct {
		name, body string
		hdr        map[string]string
		status     int
		code       string
	}{
		{"unknown field", `{"urls":["https://example.com/"],"depth":3}`, nil, 400, httpx.CodeInvalidParameter},
		{"empty urls", `{"urls":[]}`, nil, 400, httpx.CodeInvalidParameter},
		{"missing urls", `{}`, nil, 400, httpx.CodeInvalidParameter},
		{"not json", `{"urls":`, nil, 400, httpx.CodeInvalidParameter},
		{"two objects", `{"urls":["https://a.com/"]} {}`, nil, 400, httpx.CodeInvalidParameter},
		{"wrong content type", `{"urls":["https://a.com/"]}`, map[string]string{"Content-Type": "text/plain"}, 415, httpx.CodeUnsupportedMediaType},
		{"too large", `{"urls":["https://a.com/` + strings.Repeat("a", MaxBodyBytes) + `"]}`, nil, 413, httpx.CodePayloadTooLarge},
		{"bad idempotency key", `{"urls":["https://a.com/"]}`, map[string]string{"Idempotency-Key": "has space"}, 400, httpx.CodeInvalidParameter},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := e.do("POST", "/v1/extractions", c.body, c.hdr)
			if rec.Code != c.status || errCode(t, rec) != c.code {
				t.Fatalf("got %d %s", rec.Code, rec.Body)
			}
		})
	}

	urls := make([]string, 101)
	for i := range urls {
		urls[i] = fmt.Sprintf(`"https://example.com/%d"`, i)
	}
	if rec := e.do("POST", "/v1/extractions", `{"urls":[`+strings.Join(urls, ",")+`]}`, nil); rec.Code != 400 {
		t.Fatalf("101 urls: %d", rec.Code)
	}
	rec = e.do("POST", "/v1/extractions", `{"urls":["https://example.com/a","https://EXAMPLE.com/a#frag"]}`, nil)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "duplicate of urls[0]") {
		t.Fatalf("duplicate: %d %s", rec.Code, rec.Body)
	}
}

func TestSubmitDispatchesValidMessages(t *testing.T) {
	e := newTenv(t, keySpec("k1", testKey))
	rec := e.do("POST", "/v1/extractions",
		`{"urls":["https://example.com/a?token=abc","https://example.org/b"],"profile":"news","options":{"ocr":true}}`,
		map[string]string{"X-Request-ID": "req-123"})
	if rec.Code != 202 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	m := decode(t, rec)
	if rec.Header().Get("Location") != "/v1/extractions/"+m["job_id"].(string) {
		t.Fatal("Location header")
	}
	srcs := m["sources"].([]any)
	if len(srcs) != 2 || srcs[0].(map[string]any)["status"] != contract.SourceQueued {
		t.Fatalf("sources %v", srcs)
	}
	if len(e.pub.msgs) != 2 {
		t.Fatalf("published %d", len(e.pub.msgs))
	}
	for i, msg := range e.pub.msgs {
		if msg.Topic != contract.TopicDocuments || msg.Key != srcs[i].(map[string]any)["source_id"] {
			t.Errorf("topic/key %s/%s", msg.Topic, msg.Key)
		}
		if err := contract.Validate(contract.SchemaJob, msg.Value); err != nil {
			t.Errorf("message %d invalid: %v", i, err)
		}
		if len(msg.Value) >= 64<<10 || msg.Headers["schema_version"] != "1" || msg.Headers["request_id"] != "req-123" {
			t.Errorf("headers/size: %v %d", msg.Headers, len(msg.Value))
		}
		var jm contract.JobMessage
		_ = json.Unmarshal(msg.Value, &jm)
		if jm.Profile != "news" || !jm.Options.OCR || jm.Attempt != 1 || jm.APIKeyID != "k1" ||
			jm.MessageID != contract.MessageID(jm.SourceID, 1, contract.TypeJob) {
			t.Errorf("payload %+v", jm)
		}
	}
	if strings.Contains(e.logs.String(), "token=abc") {
		t.Fatal("submitted URL query leaked into logs")
	}
}

// Documents and their retries have their own topics; everything else is unchanged.
func TestSubmitRoutesByWorkload(t *testing.T) {
	e := newTenv(t, keySpec("k1", testKey))
	if rec := e.do("POST", "/v1/extractions", `{"urls":["https://example.com/a","https://example.org/b.pdf"]}`, nil); rec.Code != 202 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(e.pub.msgs) != 2 || e.pub.msgs[0].Topic != contract.TopicJobs || e.pub.msgs[1].Topic != contract.TopicDocuments {
		t.Fatalf("messages %+v", e.pub.msgs)
	}
	full := Topics{Jobs: "j", Retry: "r", Documents: "d", DocumentsRetry: "dr"}
	if full.job(true, true) != "dr" || full.job(false, true) != "r" {
		t.Fatal("retry topics")
	}
	if one := (Topics{Jobs: "j", Retry: "r"}); one.job(true, false) != "j" || one.job(true, true) != "r" {
		t.Fatal("without document topics everything uses jobs and retry")
	}
}

func TestSubmitWithKafkaDownStaysPending(t *testing.T) {
	e := newTenv(t, keySpec("k1", testKey))
	e.pub.err = errors.New("kafka: broker unreachable")
	rec := e.do("POST", "/v1/extractions", `{"urls":["https://example.com/"]}`, nil)
	if rec.Code != 202 {
		t.Fatalf("%d", rec.Code)
	}
	src := decode(t, rec)["sources"].([]any)[0].(map[string]any)
	if src["status"] != contract.SourcePendingDispatch || len(e.store.marked) != 0 {
		t.Fatalf("status %v marked %v", src["status"], e.store.marked)
	}
	if !strings.Contains(e.logs.String(), "sweeper will retry") {
		t.Fatal("dispatch failure not logged")
	}
}

func TestIdempotency(t *testing.T) {
	e := newTenv(t, keySpec("k1", testKey))
	h := map[string]string{"Idempotency-Key": "order-42"}
	first := e.do("POST", "/v1/extractions", `{"urls":["https://example.com/"]}`, h)
	again := e.do("POST", "/v1/extractions", `{"urls":["https://EXAMPLE.com/"]}`, h) // same after normalization
	if first.Code != 202 || again.Code != 200 || again.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("first %d again %d", first.Code, again.Code)
	}
	if decode(t, first)["job_id"] != decode(t, again)["job_id"] || len(e.pub.msgs) != 1 {
		t.Fatal("replay created a new job or re-dispatched")
	}
	conflict := e.do("POST", "/v1/extractions", `{"urls":["https://example.org/"]}`, h)
	if conflict.Code != 409 || errCode(t, conflict) != httpx.CodeIdempotencyConflict {
		t.Fatalf("conflict %d", conflict.Code)
	}
}

func TestOwnershipAndNotFound(t *testing.T) {
	e := newTenv(t, keySpec("k1", testKey)+","+keySpec("k2", "other-key-abcdefghijklmnop"))
	rec := e.do("POST", "/v1/extractions", `{"urls":["https://example.com/"]}`, nil)
	jobID := decode(t, rec)["job_id"].(string)

	if r := e.do("GET", "/v1/extractions/"+jobID, "", nil); r.Code != 200 {
		t.Fatalf("owner read %d", r.Code)
	}
	if r := e.do("GET", "/v1/extractions/"+jobID, "", map[string]string{"Authorization": "Bearer other-key-abcdefghijklmnop"}); r.Code != 404 {
		t.Fatalf("other key read %d (must be 404)", r.Code)
	}
	if r := e.do("GET", "/v1/extractions/not-a-uuid", "", nil); r.Code != 404 {
		t.Fatalf("bad id %d", r.Code)
	}
	list := e.do("GET", "/v1/extractions?limit=5", "", map[string]string{"Authorization": "Bearer other-key-abcdefghijklmnop"})
	if list.Code != 200 || len(decode(t, list)["data"].([]any)) != 0 {
		t.Fatalf("other key list %d %s", list.Code, list.Body)
	}
	if r := e.do("GET", "/v1/extractions?limit=0", "", nil); r.Code != 400 {
		t.Fatalf("limit=0 %d", r.Code)
	}
	if r := e.do("PUT", "/v1/extractions/"+jobID, "", nil); r.Code != 405 || r.Header().Get("Allow") != "GET, DELETE" {
		t.Fatalf("PUT %d allow %q", r.Code, r.Header().Get("Allow"))
	}
	if r := e.do("GET", "/v1/extractions/"+jobID+"/nope", "", nil); r.Code != 404 || errCode(t, r) != httpx.CodeNotFound {
		t.Fatalf("unknown subpath %d", r.Code)
	}
}

func TestRateLimited(t *testing.T) {
	e := newTenv(t, keySpec("k1", testKey))
	e.hd.Limiter = denyLimiter{}
	rec := e.do("POST", "/v1/extractions", `{"urls":["https://example.com/"]}`, nil)
	if rec.Code != 429 || rec.Header().Get("Retry-After") == "" || errCode(t, rec) != httpx.CodeRateLimited {
		t.Fatalf("%d %v", rec.Code, rec.Header())
	}
}

func seedResult(t *testing.T, e *tenv, textLen int) (jobID, sourceID string) {
	rec := e.do("POST", "/v1/extractions", `{"urls":["https://example.com/"]}`, nil)
	m := decode(t, rec)
	jobID = m["job_id"].(string)
	sourceID = m["sources"].([]any)[0].(map[string]any)["source_id"].(string)
	text := strings.Repeat("t", textLen)
	excerpt := text
	if len(excerpt) > 4096 {
		excerpt = excerpt[:4096]
	}
	textKey := "k/text.txt"
	e.objs["k/raw"] = []byte("<html><script>alert(1)</script></html>")
	e.objs["k/result.json"] = []byte(`{"source_url":"https://example.com/","final_url":"https://example.com/","redirect_chain":[],"declared_content_type":"text/html","timings":{"fetch_ms":1,"extract_ms":2}}`)
	e.objs[textKey] = []byte(text)
	e.store.results[sourceID] = &ResultRow{
		SourceID: sourceID, JobID: jobID, Attempt: 1, SchemaVersion: contract.ResultSchemaVersion, Status: "succeeded",
		SourceType: "html", ContentType: "text/html", Profile: "generic", TextExcerpt: &excerpt, TextLength: int64(textLen),
		Metadata: json.RawMessage(`{"http_status":200}`), Warnings: json.RawMessage(`[]`),
		ContentHash: "sha256:" + strings.Repeat("a", 64), RawObjectKey: func() *string { k := "k/raw"; return &k }(), ResultObjectKey: "k/result.json",
		TextObjectKey: &textKey, ConnectorName: "html", ConnectorVersion: "1.0.0", ExtractedAt: time.Now(),
	}
	return jobID, sourceID
}

func TestResultAndArtifacts(t *testing.T) {
	e := newTenv(t, keySpec("k1", testKey))
	for _, n := range []int{10, 5000, InlineTextLimit + 1} {
		jobID, sourceID := seedResult(t, e, n)
		rec := e.do("GET", "/v1/extractions/"+jobID+"/sources/"+sourceID+"/result", "", nil)
		if rec.Code != 200 {
			t.Fatalf("result %d %s", rec.Code, rec.Body)
		}
		m := decode(t, rec)
		text, _ := m["extracted_text"].(string)
		if n <= InlineTextLimit && (len(text) != n || m["text_truncated"] != false) {
			t.Errorf("len %d: inline text %d truncated %v", n, len(text), m["text_truncated"])
		}
		if n > InlineTextLimit && (m["extracted_text"] != nil || m["text_truncated"] != true) {
			t.Errorf("len %d: expected truncated", n)
		}
		if m["final_url"] != "https://example.com/" || len(m["artifacts"].([]any)) != 3 {
			t.Errorf("stored fields/artifacts: %v %v", m["final_url"], m["artifacts"])
		}
	}

	jobID, sourceID := seedResult(t, e, 10)
	rec := e.do("GET", "/v1/extractions/"+jobID+"/sources/"+sourceID+"/artifacts/raw", "", nil)
	h := rec.Header()
	if rec.Code != 200 || h.Get("Content-Type") != "application/octet-stream" || h.Get("X-Content-Type-Options") != "nosniff" ||
		!strings.HasPrefix(h.Get("Content-Disposition"), "attachment") || !strings.Contains(h.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("raw artifact headers: %d %v", rec.Code, h)
	}
	if rec := e.do("GET", "/v1/extractions/"+jobID+"/sources/"+sourceID+"/artifacts/structured", "", nil); rec.Code != 404 {
		t.Fatalf("missing structured artifact: %d", rec.Code)
	}
	if rec := e.do("GET", "/v1/extractions/"+jobID+"/sources/"+sourceID+"/artifacts/passwd", "", nil); rec.Code != 404 {
		t.Fatalf("unknown artifact: %d", rec.Code)
	}
	if rec := e.do("GET", "/v1/extractions/"+jobID+"/sources/"+sourceID+"/result", "", map[string]string{"Authorization": "Bearer nope"}); rec.Code != 401 {
		t.Fatalf("unauthenticated result %d", rec.Code)
	}
}

func TestArtifactRouteSkipsGlobalTimeout(t *testing.T) {
	var deadline time.Time
	var has bool
	h := httpx.ChainSkipTimeout(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deadline, has = r.Context().Deadline()
	}), slog.New(slog.NewTextHandler(io.Discard, nil)), 10*time.Millisecond, IsArtifactRequest)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/v1/extractions/a/sources/b/artifacts/raw", nil))
	if has {
		t.Fatalf("artifact request got the global deadline %v", deadline)
	}
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/v1/extractions/a", nil))
	if !has {
		t.Fatal("other routes must keep the global deadline")
	}
}

func TestLeaseMessagesValidate(t *testing.T) {
	e := newTenv(t, keySpec("k1", testKey))
	svc := e.hd.Service
	now := time.Now().UTC()
	ps := PendingSource{
		Source: Source{ID: "0a1b2c3d-0000-4000-8000-0000000000aa", JobID: "0a1b2c3d-0000-4000-8000-0000000000bb",
			SubmittedURL: "https://example.com/", NormalizedURL: "https://example.com/", Attempts: 2, MaxAttempts: 3},
		Job: Job{ID: "0a1b2c3d-0000-4000-8000-0000000000bb", Owner: "key:k1", APIKeyID: "k1", Profile: "auto", RenderMode: "auto", CreatedAt: now},
	}
	d := svc.decideLease(ps, now)
	if !d.Retry || d.NextAttemptAt.Before(now.Add(96*time.Second)) || d.NextAttemptAt.After(now.Add(144*time.Second)) {
		t.Fatalf("retry decision %+v (attempt 2 → 120s ±20%%)", d)
	}
	msgs := svc.leaseMessages(ps, d, contract.JobRunning, now)
	if len(msgs) != 2 || msgs[0].Topic != contract.TopicFailed || msgs[1].Topic != contract.TopicRetry {
		t.Fatalf("retry msgs %v", msgs)
	}
	for _, m := range msgs {
		var env contract.Envelope
		_ = json.Unmarshal(m.Value, &env)
		if err := contract.Validate(contract.SchemaFor(env.MessageType), m.Value); err != nil {
			t.Errorf("%s: %v", m.Topic, err)
		}
	}
	var retry contract.JobMessage
	_ = json.Unmarshal(msgs[1].Value, &retry)
	if retry.Attempt != 3 || retry.NotBefore == nil || retry.PreviousError.Code != "worker_lost" {
		t.Fatalf("retry message %+v", retry)
	}

	ps.Attempts = 3
	d = svc.decideLease(ps, now)
	msgs = svc.leaseMessages(ps, d, contract.JobFailed, now)
	topics := []string{}
	for _, m := range msgs {
		topics = append(topics, m.Topic)
		if m.Topic == contract.TopicDLQ {
			if m.Headers["dlq.reason"] != "retries_exhausted" || m.Headers["dlq.source_id"] != ps.ID {
				t.Errorf("dlq headers %v", m.Headers)
			}
			continue
		}
		var env contract.Envelope
		_ = json.Unmarshal(m.Value, &env)
		if err := contract.Validate(contract.SchemaFor(env.MessageType), m.Value); err != nil {
			t.Errorf("%s: %v", m.Topic, err)
		}
	}
	if d.Retry || strings.Join(topics, ",") != "extraction.failed,extraction.processed,extraction.dlq" {
		t.Fatalf("exhausted: retry=%v topics %v", d.Retry, topics)
	}
}
