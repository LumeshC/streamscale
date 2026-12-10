package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"go.opentelemetry.io/otel/trace"
)

func TestTraceHandlerAddsIDs(t *testing.T) {
	buf := &bytes.Buffer{}
	log := slog.New(TraceHandler{slog.NewJSONHandler(buf, nil)}).With("service", "svc")
	tid, _ := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	sid, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
	ctx := trace.ContextWithSpanContext(context.Background(),
		trace.NewSpanContext(trace.SpanContextConfig{TraceID: tid, SpanID: sid, TraceFlags: trace.FlagsSampled}))
	log.InfoContext(ctx, "with trace", "job_id", "j1")
	log.Info("without trace")
	lines := bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n"))
	var a, b map[string]any
	_ = json.Unmarshal(lines[0], &a)
	_ = json.Unmarshal(lines[1], &b)
	if a["trace_id"] != tid.String() || a["span_id"] != sid.String() || a["service"] != "svc" || a["job_id"] != "j1" {
		t.Fatalf("%v", a)
	}
	if _, ok := b["trace_id"]; ok {
		t.Fatal("trace_id without a span")
	}
	for _, k := range []string{"time", "level", "msg", "service"} {
		if _, ok := b[k]; !ok {
			t.Fatalf("missing %s: %v", k, b)
		}
	}
}
