// Package obs is StreamScale's Prometheus instrumentation (Phase 11): a registry per
// service with the Go and process collectors, the /metrics handler, HTTP server metrics,
// pgx pool and query metrics, and the label allow-list every metric must follow.
package obs

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// Namespace prefixes every StreamScale metric.
const Namespace = "streamscale"

// NewRegistry returns a registry with the Go runtime and process collectors (CPU, memory,
// file descriptors, start time) and streamscale_build_info{service}.
func NewRegistry(service string) *prometheus.Registry {
	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Namespace: Namespace, Name: "build_info", Help: "Always 1; labelled with the service name.",
			ConstLabels: prometheus.Labels{"service": service},
		}, func() float64 { return 1 }),
	)
	return reg
}

// Handler serves the registry in the Prometheus text format.
func Handler(reg *prometheus.Registry) http.Handler {
	return promhttp.HandlerFor(reg, promhttp.HandlerOpts{Registry: reg, EnableOpenMetrics: false})
}

// Route registers GET /metrics on a mux (for health.WithRoutes).
func Route(reg *prometheus.Registry) func(*http.ServeMux) {
	return func(mux *http.ServeMux) { mux.Handle("GET /metrics", Handler(reg)) }
}

// Buckets for latencies from 1 ms to 2 min, and for long work up to 10 min.
var (
	FastBuckets = []float64{.001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60, 120}
	// HTTPBuckets: FastBuckets with 0.3 s, the latency objective of the API (P1-2).
	HTTPBuckets = []float64{.001, .0025, .005, .01, .025, .05, .1, .25, .3, .5, 1, 2.5, 5, 10, 30, 60, 120}
	SlowBuckets = []float64{.05, .1, .25, .5, 1, 2.5, 5, 10, 20, 30, 60, 120, 300, 600}
	// LagBuckets covers event age from 10 ms to one day (backlogs show up here).
	LagBuckets = []float64{.01, .05, .1, .5, 1, 5, 10, 30, 60, 300, 900, 3600, 21600, 86400}
)

// ---- HTTP server ----

// HTTPMetrics counts requests by route template, method and status code.
type HTTPMetrics struct {
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
	inflight prometheus.Gauge
}

// NewHTTPMetrics registers streamscale_http_requests_total, _request_seconds and _inflight.
func NewHTTPMetrics(reg prometheus.Registerer) *HTTPMetrics {
	m := &HTTPMetrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: Namespace, Name: "http_requests_total",
			Help: "HTTP requests by route template, method and status code."}, []string{"route", "method", "code"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: Namespace, Name: "http_request_seconds",
			Help: "HTTP request duration by route template and method.", Buckets: HTTPBuckets}, []string{"route", "method"}),
		inflight: prometheus.NewGauge(prometheus.GaugeOpts{Namespace: Namespace, Name: "http_inflight_requests",
			Help: "HTTP requests being served."}),
	}
	reg.MustRegister(m.requests, m.duration, m.inflight)
	return m
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.code == 0 {
		w.code = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Wrap instruments a handler. The route label is r.Pattern (the mux pattern that matched,
// e.g. "GET /v1/extractions/{job_id}") with the method removed, or "unmatched": never the
// raw path, which may contain IDs.
func (m *HTTPMetrics) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		m.inflight.Inc()
		sw := &statusWriter{ResponseWriter: w}
		defer func() {
			m.inflight.Dec()
			code := sw.code
			if code == 0 {
				code = http.StatusOK
			}
			route := RouteLabel(r.Pattern)
			method := MethodLabel(r.Method)
			nameSpan(r, route)
			m.requests.WithLabelValues(route, method, strconv.Itoa(code)).Inc()
			m.duration.WithLabelValues(route, method).Observe(time.Since(start).Seconds())
		}()
		next.ServeHTTP(sw, r)
	})
}

// RouteLabel turns a mux pattern into a route label ("GET /a/{id}" → "/a/{id}").
func RouteLabel(pattern string) string {
	if pattern == "" {
		return "unmatched"
	}
	if i := strings.IndexByte(pattern, ' '); i >= 0 {
		pattern = pattern[i+1:]
	}
	return pattern
}

// MethodLabel keeps standard methods and folds anything else into "other".
func MethodLabel(m string) string {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodOptions, http.MethodConnect:
		return m
	}
	return "other"
}

// ---- PostgreSQL (pgx) ----

// PoolCollector exposes pgxpool statistics:
// streamscale_db_pool_connections{pool,state}, _acquires_total, _acquire_wait_seconds_total,
// _empty_acquires_total (acquires that had to wait for a connection).
type PoolCollector struct {
	pool                         *pgxpool.Pool
	name                         string
	conns, acquires, wait, empty *prometheus.Desc
}

// NewPoolCollector describes pool (named e.g. "main") for Prometheus.
func NewPoolCollector(pool *pgxpool.Pool, name string) *PoolCollector {
	l := prometheus.Labels{"pool": name}
	return &PoolCollector{pool: pool, name: name,
		conns: prometheus.NewDesc(Namespace+"_db_pool_connections", "Pool connections by state (acquired, idle, max).",
			[]string{"state"}, l),
		acquires: prometheus.NewDesc(Namespace+"_db_pool_acquires_total", "Connections acquired from the pool.", nil, l),
		wait: prometheus.NewDesc(Namespace+"_db_pool_acquire_wait_seconds_total",
			"Time spent acquiring connections from the pool.", nil, l),
		empty: prometheus.NewDesc(Namespace+"_db_pool_empty_acquires_total",
			"Acquires that waited because no idle connection was available.", nil, l),
	}
}

func (c *PoolCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.conns
	ch <- c.acquires
	ch <- c.wait
	ch <- c.empty
}

func (c *PoolCollector) Collect(ch chan<- prometheus.Metric) {
	s := c.pool.Stat()
	ch <- prometheus.MustNewConstMetric(c.conns, prometheus.GaugeValue, float64(s.AcquiredConns()), "acquired")
	ch <- prometheus.MustNewConstMetric(c.conns, prometheus.GaugeValue, float64(s.IdleConns()), "idle")
	ch <- prometheus.MustNewConstMetric(c.conns, prometheus.GaugeValue, float64(s.MaxConns()), "max")
	ch <- prometheus.MustNewConstMetric(c.acquires, prometheus.CounterValue, float64(s.AcquireCount()))
	ch <- prometheus.MustNewConstMetric(c.wait, prometheus.CounterValue, s.AcquireDuration().Seconds())
	ch <- prometheus.MustNewConstMetric(c.empty, prometheus.CounterValue, float64(s.EmptyAcquireCount()))
}

// QueryTracer is a pgx tracer observing streamscale_db_query_seconds{operation,outcome}. The
// operation is the statement's first keyword (select, insert, update, delete, with, call,
// other): bounded, never the SQL text.
type QueryTracer struct{ hist *prometheus.HistogramVec }

// NewQueryTracer registers the query histogram.
func NewQueryTracer(reg prometheus.Registerer) *QueryTracer {
	h := prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: Namespace, Name: "db_query_seconds",
		Help: "PostgreSQL statement duration by statement kind and outcome.", Buckets: FastBuckets},
		[]string{"operation", "outcome"})
	reg.MustRegister(h)
	return &QueryTracer{hist: h}
}

type queryKey struct{}

type queryStart struct {
	op   string
	at   time.Time
	span trace.Span
}

func (t *QueryTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	op := Operation(d.SQL)
	qs := queryStart{op: op, at: time.Now()}
	// A child span only inside a sampled trace (statement kind only, never SQL text).
	if trace.SpanFromContext(ctx).IsRecording() {
		ctx, qs.span = Tracer().Start(ctx, "db "+op, trace.WithSpanKind(trace.SpanKindClient),
			trace.WithAttributes(attribute.String("db.system", "postgresql"), attribute.String("db.operation.name", op)))
	}
	return context.WithValue(ctx, queryKey{}, qs)
}

func (t *QueryTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryEndData) {
	s, ok := ctx.Value(queryKey{}).(queryStart)
	if !ok {
		return
	}
	outcome := "ok"
	if d.Err != nil {
		outcome = "error"
	}
	t.hist.WithLabelValues(s.op, outcome).Observe(time.Since(s.at).Seconds())
	if s.span != nil {
		if d.Err != nil {
			SpanError(s.span, "db_error")
		}
		s.span.End()
	}
}

var leadingComment = regexp.MustCompile(`^(\s|--[^\n]*\n|/\*.*?\*/)*`)

// Operation is the lower-cased first SQL keyword, limited to a fixed set.
func Operation(sql string) string {
	s := strings.TrimSpace(leadingComment.ReplaceAllString(sql, ""))
	end := strings.IndexFunc(s, func(r rune) bool { return r == ' ' || r == '\n' || r == '\t' || r == '(' })
	if end >= 0 {
		s = s[:end]
	}
	switch op := strings.ToLower(s); op {
	case "select", "insert", "update", "delete", "with", "call", "begin", "commit", "rollback":
		return op
	}
	return "other"
}

// InstrumentPool adds the query tracer to a pool configuration.
func InstrumentPool(cfg *pgxpool.Config, t *QueryTracer) {
	if t != nil {
		cfg.ConnConfig.Tracer = t
	}
}

// ---- label policy ----

// AllowedLabels are the only label names StreamScale metrics may use (spec §2): small closed
// sets. Labels of the Go and process collectors are exempt (they are not ours).
var AllowedLabels = map[string]bool{
	"service": true, "topic": true, "partition": true, "event_type": true, "outcome": true, "status": true,
	"error_code": true, "error_class": true, "connector": true, "source_type": true, "profile": true,
	"render": true, "feature": true, "provider": true, "model": true, "route": true, "method": true,
	"code": true, "decision": true, "stage": true, "reason": true, "state": true, "operation": true,
	"change_kind": true, "pool": true, "command": true, "kind": true, "dependency": true, "job": true,
	"event": true, "action": true,
}

var (
	uuidLike  = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	hexLong   = regexp.MustCompile(`[0-9a-fA-F]{24,}`)
	forbidden = []string{"://", "@", "?", " "}
)

// LabelViolations returns every StreamScale metric label that is not allowed or whose value
// looks like an identifier, URL, email or free text; and label sets per metric beyond
// maxSeries. Tests call it after exercising a service.
func LabelViolations(g prometheus.Gatherer, maxSeries int) []string {
	mfs, err := g.Gather()
	if err != nil {
		return []string{"gather: " + err.Error()}
	}
	var out []string
	for _, mf := range mfs {
		name := mf.GetName()
		if !strings.HasPrefix(name, Namespace+"_") {
			continue
		}
		if len(mf.GetMetric()) > maxSeries {
			out = append(out, fmt.Sprintf("%s: %d series (max %d)", name, len(mf.GetMetric()), maxSeries))
		}
		for _, m := range mf.GetMetric() {
			for _, lp := range m.GetLabel() {
				k, v := lp.GetName(), lp.GetValue()
				if !AllowedLabels[k] {
					out = append(out, fmt.Sprintf("%s: label %q is not allowed", name, k))
				}
				if uuidLike.MatchString(v) || hexLong.MatchString(v) {
					out = append(out, fmt.Sprintf("%s: %s=%q looks like an identifier", name, k, v))
				}
				for _, f := range forbidden {
					if strings.Contains(v, f) && k != "route" {
						out = append(out, fmt.Sprintf("%s: %s=%q looks like a URL, email or text", name, k, v))
					}
				}
				if len(v) > 64 {
					out = append(out, fmt.Sprintf("%s: %s value longer than 64 characters", name, k))
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// Bounded maps v into allowed, or "other".
func Bounded(v string, allowed map[string]bool) string {
	if allowed[v] {
		return v
	}
	return "other"
}
