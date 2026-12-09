package obs

// Phase 11.3: OpenTelemetry tracing. W3C trace context travels in HTTP headers and Kafka
// message headers (traceparent, tracestate); spans go to an OpenTelemetry Collector over
// OTLP/HTTP when OTEL_ENABLED=true. Span attributes follow the label rules except that job
// and source IDs are allowed; never URLs with query strings, owners, emails or content.

import (
	"context"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// TraceConfig is read from the environment.
type TraceConfig struct {
	Enabled  bool    // OTEL_ENABLED (default false)
	Endpoint string  // OTEL_EXPORTER_OTLP_ENDPOINT (default http://otel-collector:4318)
	Ratio    float64 // OTEL_SAMPLE_RATIO for traces started here (default 1); parents decide otherwise
}

// TraceConfigFromEnv reads OTEL_ENABLED, OTEL_EXPORTER_OTLP_ENDPOINT and OTEL_SAMPLE_RATIO.
func TraceConfigFromEnv() TraceConfig {
	c := TraceConfig{Endpoint: "http://otel-collector:4318", Ratio: 1}
	c.Enabled = strings.EqualFold(os.Getenv("OTEL_ENABLED"), "true")
	if v := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"); v != "" {
		c.Endpoint = v
	}
	if v, err := strconv.ParseFloat(os.Getenv("OTEL_SAMPLE_RATIO"), 64); err == nil && v >= 0 && v <= 1 {
		c.Ratio = v
	}
	return c
}

// SetupTracing installs the W3C propagator (always: context passes through untraced services)
// and, when enabled, a tracer provider exporting to the collector. The returned function
// flushes and stops it.
func SetupTracing(ctx context.Context, service string, c TraceConfig) (func(context.Context) error, error) {
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	if !c.Enabled {
		return func(context.Context) error { return nil }, nil
	}
	exp, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(strings.TrimRight(c.Endpoint, "/")+"/v1/traces"))
	if err != nil {
		return nil, err
	}
	res := resource.NewSchemaless(attribute.String("service.name", service))
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exp, sdktrace.WithBatchTimeout(2*time.Second)),
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(c.Ratio))),
	)
	otel.SetTracerProvider(tp)
	return tp.Shutdown, nil
}

// Tracer returns the StreamScale tracer.
func Tracer() trace.Tracer { return otel.Tracer("github.com/LumeshC/streamscale") }

// ---- propagation ----

// InjectMap writes the context's trace headers into a message header map.
func InjectMap(ctx context.Context, h map[string]string) {
	otel.GetTextMapPropagator().Inject(ctx, propagation.MapCarrier(h))
}

// ExtractMap returns ctx with the remote span context found in a header map.
func ExtractMap(ctx context.Context, h map[string]string) context.Context {
	return otel.GetTextMapPropagator().Extract(ctx, propagation.MapCarrier(h))
}

// KafkaCarrier adapts kafka-go message headers.
type KafkaCarrier struct{ Headers *[]kafka.Header }

func (c KafkaCarrier) Get(key string) string {
	for _, h := range *c.Headers {
		if strings.EqualFold(h.Key, key) {
			return string(h.Value)
		}
	}
	return ""
}

func (c KafkaCarrier) Set(key, value string) {
	for i, h := range *c.Headers {
		if strings.EqualFold(h.Key, key) {
			(*c.Headers)[i].Value = []byte(value)
			return
		}
	}
	*c.Headers = append(*c.Headers, kafka.Header{Key: key, Value: []byte(value)})
}

func (c KafkaCarrier) Keys() []string {
	out := make([]string, 0, len(*c.Headers))
	for _, h := range *c.Headers {
		out = append(out, h.Key)
	}
	return out
}

// InjectKafka writes the context's trace headers into a Kafka message.
func InjectKafka(ctx context.Context, m *kafka.Message) {
	otel.GetTextMapPropagator().Inject(ctx, KafkaCarrier{&m.Headers})
}

// ExtractKafka returns ctx with the remote span context of a Kafka message.
func ExtractKafka(ctx context.Context, m *kafka.Message) context.Context {
	return otel.GetTextMapPropagator().Extract(ctx, KafkaCarrier{&m.Headers})
}

// ---- HTTP server ----

// TraceHTTP starts a server span per request (continuing an incoming traceparent). The
// span is renamed to "METHOD /route/{template}" by HTTPMetrics.Wrap once the route matched,
// so it must wrap the whole middleware chain (the access log then sees the trace ID).
func TraceHTTP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))
		ctx, span := Tracer().Start(ctx, r.Method+" unmatched", trace.WithSpanKind(trace.SpanKindServer),
			trace.WithAttributes(attribute.String("http.request.method", MethodLabel(r.Method))))
		defer span.End()
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r.WithContext(ctx))
		code := sw.code
		if code == 0 {
			code = http.StatusOK
		}
		span.SetAttributes(attribute.Int("http.response.status_code", code))
		if code >= 500 {
			span.SetStatus(codes.Error, http.StatusText(code))
		}
	})
}

// nameSpan names the request's server span after its route template.
func nameSpan(r *http.Request, route string) {
	span := trace.SpanFromContext(r.Context())
	if span.IsRecording() {
		span.SetName(MethodLabel(r.Method) + " " + route)
		span.SetAttributes(attribute.String("http.route", route))
	}
}

// InjectHTTP writes trace headers into an outgoing request.
func InjectHTTP(ctx context.Context, req *http.Request) {
	otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(req.Header))
}

// SpanError marks a span failed with a short, bounded description (never raw messages that
// may carry URLs or content).
func SpanError(span trace.Span, code string) {
	span.SetStatus(codes.Error, code)
	span.SetAttributes(attribute.String("error.type", code))
}
