package consume

import (
	"context"
	"testing"

	"github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestProcessorContinuesProducerTrace(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	defer otel.SetTracerProvider(prev)

	p := testProc(newMemStore(), &memDLQ{})
	msg := kafka.Message{Topic: "events", Partition: 2, Value: validPayload("33333333-3333-4333-8333-333333333333"),
		Headers: []kafka.Header{{Key: "traceparent", Value: []byte("00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")}}}
	if err := p.HandleMessage(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	spans := exp.GetSpans()
	if len(spans) != 1 || spans[0].Name != "events process" ||
		spans[0].SpanContext.TraceID().String() != "4bf92f3577b34da6a3ce929d0e0e4736" ||
		spans[0].Parent.SpanID().String() != "00f067aa0ba902b7" {
		t.Fatalf("spans %+v", spans)
	}
	// Untraced messages (the generator samples ~1 %) are still processed; with a ratio
	// sampler they start a new root or none at all.
	if err := p.HandleMessage(context.Background(), kafka.Message{Topic: "events",
		Value: validPayload("44444444-4444-4444-8444-444444444444")}); err != nil {
		t.Fatal(err)
	}
}
