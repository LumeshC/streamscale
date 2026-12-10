package extraction

import (
	"context"
	"errors"
	"testing"

	"github.com/LumeshC/streamscale/pkg/obs"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestSubmissionMetrics(t *testing.T) {
	e := newTenv(t, keySpec("k1", testKey))
	reg := prometheus.NewRegistry()
	m := NewMetrics(reg)
	e.hd.Service.Metrics = m
	idem := map[string]string{"Idempotency-Key": "job-1"}
	for i := 0; i < 2; i++ { // second one is an idempotent replay
		if rec := e.do("POST", "/v1/extractions", `{"urls":["https://example.org/a","https://example.org/b"]}`, idem); rec.Code/100 != 2 {
			t.Fatalf("submit %d %s", rec.Code, rec.Body)
		}
	}
	if rec := e.do("POST", "/v1/extractions", `{"urls":[]}`, nil); rec.Code != 400 {
		t.Fatalf("invalid submit %d", rec.Code)
	}
	if testutil.ToFloat64(m.jobsSubmitted.WithLabelValues("accepted")) != 1 ||
		testutil.ToFloat64(m.jobsSubmitted.WithLabelValues("replayed")) != 1 ||
		testutil.ToFloat64(m.jobsSubmitted.WithLabelValues("rejected")) != 1 {
		t.Fatal("submission outcomes")
	}
	if got := testutil.ToFloat64(m.sourcesSubmitted.WithLabelValues("fetch")); got != 2 {
		t.Fatalf("sources %v", got)
	}
	if v := obs.LabelViolations(reg, 100); len(v) != 0 {
		t.Fatal(v)
	}
}

type failingPub struct{ err error }

func (f failingPub) Publish(context.Context, []Outgoing) error { return f.err }
func (failingPub) Close() error                                { return nil }

func TestInstrumentedPublisherAndSweeperMetrics(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := NewMetrics(reg)
	ok := InstrumentedPublisher{Publisher: failingPub{}, M: m}
	bad := InstrumentedPublisher{Publisher: failingPub{errors.New("down")}, M: m}
	msgs := []Outgoing{{Topic: "extraction.jobs"}, {Topic: "some.unknown.topic"}}
	_ = ok.Publish(context.Background(), msgs)
	_ = bad.Publish(context.Background(), msgs[:1])
	if testutil.ToFloat64(m.produced.WithLabelValues("extraction.jobs")) != 1 ||
		testutil.ToFloat64(m.produced.WithLabelValues("other")) != 1 ||
		testutil.ToFloat64(m.produceErrors.WithLabelValues("extraction.jobs")) != 1 {
		t.Fatal("produce metrics")
	}
	m.swept("stale_recovered", 3)
	m.swept("purged", 0) // zero creates no series
	m.cleaned(CleanupReport{ObjectsDeleted: 2, LegacyDeleted: 1, BytesFreed: 300})
	m.cleaned(CleanupReport{Error: "x"})
	m.recorded(DeadLetter{Topic: "extraction.dlq", Reason: "retries_exhausted"})
	m.recorded(DeadLetter{Topic: "extraction.dlq", Reason: "made up reason"})
	if testutil.ToFloat64(m.sweeper.WithLabelValues("stale_recovered")) != 3 ||
		testutil.ToFloat64(m.sweeper.WithLabelValues("purged")) != 0 ||
		testutil.ToFloat64(m.cleanupObjects) != 3 || testutil.ToFloat64(m.cleanupBytes) != 300 ||
		testutil.ToFloat64(m.cleanupRuns.WithLabelValues("error")) != 1 ||
		testutil.ToFloat64(m.dlqRecorded.WithLabelValues("extraction.dlq", "other")) != 1 {
		t.Fatal("sweeper/cleanup/dlq metrics")
	}
	var nilM *Metrics // nil-safe
	nilM.swept("x", 1)
	nilM.submitted("accepted", nil)
	if v := obs.LabelViolations(reg, 100); len(v) != 0 {
		t.Fatal(v)
	}
}

type capturePub struct{ got []Outgoing }

func (c *capturePub) Publish(_ context.Context, m []Outgoing) error {
	c.got = append(c.got, m...)
	return nil
}
func (*capturePub) Close() error { return nil }

func TestPublisherCarriesTraceContext(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	defer otel.SetTracerProvider(prev)

	ctx, req := otel.Tracer("t").Start(context.Background(), "POST /v1/extractions")
	cp := &capturePub{}
	_ = InstrumentedPublisher{Publisher: cp, M: nil}.Publish(ctx, []Outgoing{{Topic: "extraction.jobs"},
		{Topic: "extraction.jobs", Headers: map[string]string{"request_id": "r1"}}})
	req.End()
	for _, m := range cp.got {
		tp := m.Headers["traceparent"]
		if len(tp) != 55 || tp[3:35] != req.SpanContext().TraceID().String() {
			t.Fatalf("traceparent %q", tp)
		}
	}
	if cp.got[1].Headers["request_id"] != "r1" {
		t.Fatal("existing headers lost")
	}
	if spans := exp.GetSpans(); len(spans) != 2 || spans[0].Name != "kafka publish" {
		t.Fatalf("spans %v", spans)
	}
}
