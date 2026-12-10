package extraction

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/analytics-api/internal/auth"
	"github.com/segmentio/kafka-go"
)

func TestDeadLetterFromMessage(t *testing.T) {
	src := "22222222-2222-4222-8222-222222222222"
	m := kafka.Message{Topic: "extraction.dlq", Partition: 2, Offset: 41, Key: []byte(src),
		Value: []byte(`{"x":1}`), Time: time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC),
		Headers: []kafka.Header{
			{Key: "dlq.reason", Value: []byte("retries_exhausted")},
			{Key: "dlq.failure_class", Value: []byte("transient")},
			{Key: "dlq.error", Value: []byte("http_503")},
			{Key: "dlq.attempts", Value: []byte("3")},
			{Key: "dlq.job_id", Value: []byte("not-a-uuid")},
			{Key: "dlq.source_id", Value: []byte(src)},
			{Key: "dlq.original_topic", Value: []byte("extraction.retry")},
		}}
	d := DeadLetterFromMessage(m)
	if d.Reason != "retries_exhausted" || *d.FailureClass != "transient" || *d.Error != "http_503" ||
		*d.Attempts != 3 || d.JobID != nil || *d.SourceID != src || *d.OriginalTopic != "extraction.retry" ||
		d.Partition != 2 || d.Offset != 41 || *d.MessageKey != src || d.PayloadTruncated {
		t.Fatalf("%+v", d)
	}

	// Older messages (intelligence worker) say dlq.kind; no reason → unknown; big payloads are cut.
	d = DeadLetterFromMessage(kafka.Message{Topic: "intelligence.dlq", Value: make([]byte, MaxDeadLetterPayload+10),
		Headers: []kafka.Header{{Key: "dlq.kind", Value: []byte("malformed")}}})
	if d.Reason != "unknown" || *d.FailureClass != "malformed" || !d.PayloadTruncated ||
		len(d.Payload) != MaxDeadLetterPayload || d.MessageKey != nil || d.MessageTime != nil {
		t.Fatalf("%+v", d)
	}
}

func TestPayloadView(t *testing.T) {
	if v, ok := PayloadView([]byte(`{"a":1}`)).(interface{ MarshalJSON() ([]byte, error) }); !ok || v == nil {
		t.Fatal("JSON payload not passed through as JSON")
	}
	if PayloadView([]byte("plain")) != "plain" || PayloadView([]byte{0xff, 0xfe}) != nil {
		t.Fatal("payload views")
	}
}

func TestReliabilityRoutesAreAdminOnly(t *testing.T) {
	e := newTenv(t, keySpec("k1", testKey))
	for _, rt := range []struct{ method, path string }{
		{"GET", "/v1/admin/dead-letters"}, {"GET", "/v1/admin/dead-letters/1"},
		{"POST", "/v1/admin/dead-letters/1/replay"}, {"POST", "/v1/admin/dead-letters/1/discard"},
		{"GET", "/v1/admin/stale"},
	} {
		if rec := e.do(rt.method, rt.path, "", nil); rec.Code != 403 {
			t.Errorf("%s %s as a service key: %d", rt.method, rt.path, rec.Code)
		}
	}
	// An admin on a store without the feature gets 503, not a crash.
	req := httptest.NewRequest("GET", "/v1/admin/dead-letters", nil)
	req = req.WithContext(auth.WithPrincipal(req.Context(), &auth.Principal{ID: "user:a", UserID: "a", Role: "admin"}))
	rec := httptest.NewRecorder()
	e.hd.listDeadLetters(rec, req)
	if rec.Code != 503 {
		t.Fatalf("admin without store support: %d", rec.Code)
	}
}

func TestRefreshUnknownJob(t *testing.T) {
	e := newTenv(t, keySpec("k1", testKey))
	if rec := e.do("POST", "/v1/extractions/not-a-uuid/refresh", "", nil); rec.Code != 404 {
		t.Fatalf("invalid id: %d", rec.Code)
	}
	rec := e.do("POST", "/v1/extractions/11111111-1111-4111-8111-111111111111/refresh", "", nil)
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), "refresh is unavailable") {
		t.Fatalf("store without refresh: %d %s", rec.Code, rec.Body)
	}
}
