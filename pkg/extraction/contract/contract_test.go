package contract

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const (
	jobID    = "0a1b2c3d-0000-4000-8000-000000000001"
	sourceID = "0a1b2c3d-0000-4000-8000-000000000002"
)

var now = time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) >= 64*1024 {
		t.Fatalf("message is %d bytes; must be < 64 KiB", len(b))
	}
	return b
}

func job() JobMessage {
	return JobMessage{
		Envelope:      NewEnvelope(TypeJob, jobID, sourceID, 1, "req-1", now),
		URL:           "https://example.com/a",
		NormalizedURL: "https://example.com/a",
		Profile:       "auto",
		RenderMode:    "auto",
		MaxAttempts:   3,
		SubmittedAt:   now,
		APIKeyID:      "local",
	}
}

func TestGoMessagesValidateAgainstSchemas(t *testing.T) {
	j := job()
	if err := Validate(SchemaJob, mustJSON(t, j)); err != nil {
		t.Fatalf("job: %v", err)
	}

	nb := now.Add(30 * time.Second)
	r := job()
	r.Envelope = NewEnvelope(TypeJob, jobID, sourceID, 2, "", now)
	r.NotBefore = &nb
	r.PreviousError = &ErrorRef{Code: "worker_lost", Class: ClassTransient}
	if err := Validate(SchemaJob, mustJSON(t, r)); err != nil {
		t.Fatalf("retry: %v", err)
	}

	f := AttemptFailed{
		Envelope:      NewEnvelope(TypeAttemptFailed, jobID, sourceID, 1, "", now),
		Error:         Error{Code: "worker_lost", Class: ClassTransient, Message: "lease expired", Retryable: true},
		WillRetry:     true,
		NextAttemptAt: &nb,
	}
	if err := Validate(SchemaAttemptFailed, mustJSON(t, f)); err != nil {
		t.Fatalf("failed: %v", err)
	}

	p := SourceProcessed{
		Envelope:    NewEnvelope(TypeSourceProcessed, jobID, sourceID, 3, "", now),
		FinalStatus: "failed",
		Error:       &Error{Code: "worker_lost", Class: ClassTransient, Message: "x", Retryable: false},
		Attempts:    3,
		JobStatus:   JobFailed,
	}
	if err := Validate(SchemaSourceProcessed, mustJSON(t, p)); err != nil {
		t.Fatalf("processed: %v", err)
	}
}

func TestSchemasRejectBadMessages(t *testing.T) {
	good := mustJSON(t, job())
	var m map[string]any
	_ = json.Unmarshal(good, &m)

	mutate := func(f func(map[string]any)) []byte {
		c := map[string]any{}
		for k, v := range m {
			c[k] = v
		}
		f(c)
		b, _ := json.Marshal(c)
		return b
	}
	cases := map[string][]byte{
		"wrong version":     mutate(func(c map[string]any) { c["schema_version"] = 2 }),
		"unknown field":     mutate(func(c map[string]any) { c["body"] = "<html>" }),
		"bad profile":       mutate(func(c map[string]any) { c["profile"] = "x" }),
		"missing source_id": mutate(func(c map[string]any) { delete(c, "source_id") }),
		"non-http url":      mutate(func(c map[string]any) { c["normalized_url"] = "file:///etc/passwd" }),
		"attempt 0":         mutate(func(c map[string]any) { c["attempt"] = 0 }),
	}
	for name, b := range cases {
		if err := Validate(SchemaJob, b); err == nil {
			t.Errorf("%s: expected schema violation", name)
		}
	}
}

func TestMessageIDDeterministic(t *testing.T) {
	a := MessageID(sourceID, 1, TypeJob)
	if a != MessageID(sourceID, 1, TypeJob) {
		t.Fatal("not deterministic")
	}
	if a == MessageID(sourceID, 2, TypeJob) || a == MessageID(sourceID, 1, TypeAttemptFailed) {
		t.Fatal("collision across attempt/type")
	}
}

func TestErrorCatalog(t *testing.T) {
	want := map[string]string{
		"blocked_destination": ClassPermanent, "robots_disallowed": ClassPermanent,
		"worker_lost": ClassTransient, "malformed_message": ClassMalformed,
		"http_404": ClassPermanent, "http_429": ClassTransient, "http_503": ClassTransient,
		"http_418": ClassPermanent, "http_599": ClassTransient, "no_such_code": ClassPermanent,
	}
	for code, cls := range want {
		if got := ClassOf(code); got != cls {
			t.Errorf("ClassOf(%s)=%s want %s", code, got, cls)
		}
	}
	for code, cls := range Codes() {
		if cls != ClassMalformed && cls != ClassPermanent && cls != ClassTransient {
			t.Errorf("%s has unknown class %q", code, cls)
		}
		if strings.ToLower(code) != code {
			t.Errorf("%s must be lowercase", code)
		}
	}
}

func TestJobStatusAndRetryDelay(t *testing.T) {
	cases := []struct {
		total, started, ok, fail int
		want                     string
	}{
		{3, 0, 0, 0, JobQueued}, {3, 1, 0, 0, JobRunning}, {3, 1, 1, 0, JobRunning},
		{3, 3, 3, 0, JobSucceeded}, {3, 3, 0, 3, JobFailed}, {3, 3, 2, 1, JobPartiallySucceeded},
	}
	for _, c := range cases {
		if got := JobStatusFor(c.total, c.started, c.ok, c.fail); got != c.want {
			t.Errorf("%+v: %s want %s", c, got, c.want)
		}
	}
	base, max := 30*time.Second, 600*time.Second
	if RetryDelay(1, base, max) != 30*time.Second || RetryDelay(2, base, max) != 120*time.Second ||
		RetryDelay(3, base, max) != 480*time.Second || RetryDelay(4, base, max) != max {
		t.Fatal("retry delay schedule wrong")
	}
}

func TestResultSchemaAcceptsMinimalResult(t *testing.T) {
	doc := `{
	  "schema_version": "extraction-result/1", "job_id": "` + jobID + `", "source_id": "` + sourceID + `",
	  "attempt": 1, "source_url": "https://example.com/", "final_url": "https://example.com/",
	  "redirect_chain": [], "source_type": "html", "content_type": "text/html",
	  "declared_content_type": "text/html; charset=utf-8", "status": "succeeded", "profile": "generic",
	  "title": "Example", "extracted_text": "Hello", "text_length": 5, "text_truncated": false,
	  "structured_data": null, "metadata": {"http_status": 200, "headers": {"content-type": "text/html"}},
	  "discovered_links": [{"url": "https://example.com/b", "text": "b", "rel": null, "kind": "anchor"}],
	  "content_hash": "sha256:` + strings.Repeat("a", 64) + `", "bytes_fetched": 10,
	  "extraction_timestamp": "2026-11-22T12:00:00Z", "connector_name": "html", "connector_version": "1.0.0",
	  "warnings": [], "error": null, "timings": {"fetch_ms": 1, "extract_ms": 2}
	}`
	if err := Validate(SchemaResult, []byte(doc)); err != nil {
		t.Fatal(err)
	}
	bad := strings.Replace(doc, `"content-type": "text/html"}`, `"content-type": "text/html", "set-cookie": "a=b"}`, 1)
	if err := Validate(SchemaResult, []byte(bad)); err == nil {
		t.Fatal("set-cookie header must be rejected by the result schema")
	}
}

// The Python worker computes the same ID (extraction-worker tests assert the
// same constant), so Go- and Python-produced duplicates share message_id.
func TestMessageIDCrossLanguageParity(t *testing.T) {
	if got := MessageID(sourceID, 1, TypeJob); got != "703a36c7-dfa2-515f-8a8e-da89eb21f9f7" {
		t.Fatalf("MessageID drifted: %s", got)
	}
}
