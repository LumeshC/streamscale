package obs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func testTracing(t *testing.T) *tracetest.InMemoryExporter {
	t.Helper()
	exp := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTracerProvider(prev) })
	return exp
}

func TestKafkaAndMapPropagation(t *testing.T) {
	testTracing(t)
	ctx, span := Tracer().Start(context.Background(), "producer")
	defer span.End()
	m := kafka.Message{Headers: []kafka.Header{{Key: "message_type", Value: []byte("job")}}}
	InjectKafka(ctx, &m)
	if len(m.Headers) != 2 || !strings.HasPrefix(KafkaCarrier{&m.Headers}.Get("traceparent"), "00-") {
		t.Fatalf("headers %v", m.Headers)
	}
	got := trace.SpanContextFromContext(ExtractKafka(context.Background(), &m))
	if got.TraceID() != span.SpanContext().TraceID() || !got.IsRemote() {
		t.Fatal("trace not carried through Kafka headers")
	}
	h := map[string]string{"request_id": "r1"}
	InjectMap(ctx, h)
	if trace.SpanContextFromContext(ExtractMap(context.Background(), h)).TraceID() != span.SpanContext().TraceID() {
		t.Fatal("trace not carried through a header map")
	}
}

func TestHTTPServerSpanNamedByRoute(t *testing.T) {
	exp := testTracing(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/jobs/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) })
	h := TraceHTTP(NewHTTPMetrics(prometheus.NewRegistry()).Wrap(mux))
	req := httptest.NewRequest("GET", "/v1/jobs/2b1d0f3e-1111-4111-8111-111111111111?token=x", nil)
	parent := "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	req.Header.Set("traceparent", parent)
	h.ServeHTTP(httptest.NewRecorder(), req)
	spans := exp.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("spans %d", len(spans))
	}
	s := spans[0]
	if s.Name != "GET /v1/jobs/{id}" || s.SpanKind != trace.SpanKindServer ||
		s.SpanContext.TraceID().String() != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("span %q kind %v trace %s", s.Name, s.SpanKind, s.SpanContext.TraceID())
	}
	attrs := map[string]string{}
	for _, a := range s.Attributes {
		attrs[string(a.Key)] = a.Value.String()
	}
	if attrs["http.route"] != "/v1/jobs/{id}" || attrs["http.response.status_code"] != "503" {
		t.Fatalf("attributes %v", attrs)
	}
	for _, v := range attrs {
		if strings.Contains(v, "token") || strings.Contains(v, "2b1d0f3e") {
			t.Fatalf("raw path or query in span: %v", attrs)
		}
	}
}

func TestDBSpansOnlyInsideTraces(t *testing.T) {
	exp := testTracing(t)
	qt := NewQueryTracer(prometheus.NewRegistry())
	// Outside a trace: metrics only.
	c := qt.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{SQL: "SELECT secret FROM t"})
	qt.TraceQueryEnd(c, nil, pgx.TraceQueryEndData{})
	if len(exp.GetSpans()) != 0 {
		t.Fatal("span without a parent trace")
	}
	ctx, parent := Tracer().Start(context.Background(), "request")
	c = qt.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: "UPDATE t SET secret = 1"})
	qt.TraceQueryEnd(c, nil, pgx.TraceQueryEndData{})
	parent.End()
	spans := exp.GetSpans()
	if len(spans) != 2 || spans[0].Name != "db update" || spans[0].Parent.SpanID() != parent.SpanContext().SpanID() {
		t.Fatalf("db span %+v", spans)
	}
	for _, a := range spans[0].Attributes {
		if strings.Contains(a.Value.String(), "secret") {
			t.Fatal("SQL text in span")
		}
	}
}

func TestSetupTracingDisabledStillPropagates(t *testing.T) {
	shutdown, err := SetupTracing(context.Background(), "t", TraceConfig{Enabled: false})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = shutdown(context.Background()) }()
	m := kafka.Message{Headers: []kafka.Header{{Key: "traceparent", Value: []byte("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")}}}
	ctx := ExtractKafka(context.Background(), &m)
	var out kafka.Message
	InjectKafka(ctx, &out) // an untraced service passes the context on unchanged
	if (KafkaCarrier{&out.Headers}).Get("traceparent") != "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01" {
		t.Fatalf("got %v", out.Headers)
	}
	c := TraceConfigFromEnv()
	if c.Enabled || c.Ratio != 1 || c.Endpoint != "http://otel-collector:4318" {
		t.Fatalf("defaults %+v", c)
	}
}
