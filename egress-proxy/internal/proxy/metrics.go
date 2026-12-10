package proxy

// Phase 11: egress metrics. Hosts are never labels (unbounded); decisions are a closed set.

import (
	"strings"
	"time"

	"github.com/LumeshC/streamscale/pkg/obs"
	"github.com/prometheus/client_golang/prometheus"
)

// Metrics are the egress proxy's Prometheus metrics.
type Metrics struct {
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
	bytes    *prometheus.CounterVec
	inflight prometheus.GaugeFunc
}

var decisions = map[string]bool{
	"allowed": true, "tunnel": true, "bad_request": true, "blocked_host": true, "blocked_ip": true,
	"blocked_port": true, "concurrency_limited": true, "rate_limited": true, "too_large": true,
	"truncated_too_large": true, "tunnel_too_large": true, "upstream_body_error": true, "no_hijack": true,
	"hijack_failed": true, CodeConnectFailed: true, CodeUpstreamTimeout: true, CodeDNSNotFound: true,
	CodeBlocked: true, CodeOverloaded: true,
}

// NewMetrics registers the egress metrics; inflight reports the proxy's open requests.
func NewMetrics(reg prometheus.Registerer, inflight func() float64) *Metrics {
	ns := obs.Namespace
	m := &Metrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "egress_requests_total",
			Help: "Egress requests and tunnels by decision and method kind (forward, connect)."}, []string{"decision", "kind"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: ns, Name: "egress_request_seconds",
			Help: "Egress request or tunnel duration by decision.", Buckets: obs.SlowBuckets}, []string{"decision"}),
		bytes: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "egress_bytes_total",
			Help: "Response bytes relayed, by method kind."}, []string{"kind"}),
	}
	m.inflight = prometheus.NewGaugeFunc(prometheus.GaugeOpts{Namespace: ns, Name: "egress_inflight",
		Help: "Requests and tunnels currently open."}, inflight)
	reg.MustRegister(m.requests, m.duration, m.bytes, m.inflight)
	return m
}

// DecisionLabel folds "blocked_host:<reason>" and unknown values into the closed set.
func DecisionLabel(d string) string {
	if i := strings.IndexByte(d, ':'); i > 0 {
		d = d[:i]
	}
	return obs.Bounded(d, decisions)
}

func (m *Metrics) observe(e *logEntry) {
	if m == nil {
		return
	}
	kind := "forward"
	if e.method == "CONNECT" {
		kind = "connect"
	}
	d := DecisionLabel(e.decision)
	m.requests.WithLabelValues(d, kind).Inc()
	m.duration.WithLabelValues(d).Observe(time.Since(e.start).Seconds())
	if e.bytes > 0 {
		m.bytes.WithLabelValues(kind).Add(float64(e.bytes))
	}
}
