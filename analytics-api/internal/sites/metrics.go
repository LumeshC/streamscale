package sites

import (
	"time"

	"github.com/LumeshC/streamscale/pkg/obs"
	"github.com/prometheus/client_golang/prometheus"
)

// Metrics counts website reports. All methods are nil-safe, so tests need no registry.
type Metrics struct {
	startedTotal prometheus.Counter
	endedTotal   *prometheus.CounterVec
	steps        *prometheus.CounterVec
	seconds      prometheus.Histogram
	checks       *prometheus.CounterVec
	checkErrors  prometheus.Counter
	late         prometheus.Gauge
	verifies     *prometheus.CounterVec // P0-2
}

// NewMetrics registers the report metrics.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	ns := obs.Namespace
	m := &Metrics{
		startedTotal: prometheus.NewCounter(prometheus.CounterOpts{Namespace: ns, Name: "site_reports_started_total",
			Help: "Website reports started."}),
		endedTotal: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "site_reports_ended_total",
			Help: "Website reports ended, by reason."}, []string{"reason"}),
		steps: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "site_report_steps_total",
			Help: "Steps of running reports by outcome (ok, error). A failed step is repeated."}, []string{"outcome"}),
		seconds: prometheus.NewHistogram(prometheus.HistogramOpts{Namespace: ns, Name: "site_report_duration_seconds",
			Help:    "Time from the start of a report to its end (cancelled reports excluded).",
			Buckets: []float64{5, 15, 30, 60, 120, 300, 600, 1200, 1800, 3600, 5400}}),
	}
	m.checks = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "site_checks_total",
		Help: "Regular checks of websites by result (up, down, unknown)."}, []string{"result"})
	m.checkErrors = prometheus.NewCounter(prometheus.CounterOpts{Namespace: ns, Name: "site_check_errors_total",
		Help: "Failed steps of the checks themselves, for example without the database."})
	m.late = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: "site_checks_overdue",
		Help: "Watched websites whose check is more than three intervals late."})
	m.verifies = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "site_verifications_total",
		Help: "Checks whether a user controls a website, by result (verified, not_found)."}, []string{"result"})
	reg.MustRegister(m.startedTotal, m.endedTotal, m.steps, m.seconds, m.checks, m.checkErrors, m.late, m.verifies)
	m.verifies.WithLabelValues("verified")
	m.verifies.WithLabelValues("not_found")
	for _, r := range []string{checkUp, checkDown, checkUnknown} {
		m.checks.WithLabelValues(r)
	}
	// Start the known series at 0: a counter that first appears at 3 shows no increase.
	for _, r := range []string{endAllRead, endPageLimit, endTimeLimit, endCancelled, endStartPage} {
		m.endedTotal.WithLabelValues(r)
	}
	for _, o := range []string{"ok", "error"} {
		m.steps.WithLabelValues(o)
	}
	return m
}

func (m *Metrics) start() {
	if m != nil {
		m.startedTotal.Inc()
	}
}

func (m *Metrics) ended(reason string) {
	if m != nil {
		m.endedTotal.WithLabelValues(reason).Inc()
	}
}

func (m *Metrics) step(err error) {
	if m == nil {
		return
	}
	outcome := "ok"
	if err != nil {
		outcome = "error"
	}
	m.steps.WithLabelValues(outcome).Inc()
}

func (m *Metrics) took(d time.Duration) {
	if m != nil {
		m.seconds.Observe(d.Seconds())
	}
}

func (m *Metrics) checked(result string) {
	if m != nil {
		m.checks.WithLabelValues(result).Inc()
	}
}

func (m *Metrics) checkError() {
	if m != nil {
		m.checkErrors.Inc()
	}
}

func (m *Metrics) overdue(n int) {
	if m != nil {
		m.late.Set(float64(n))
	}
}

func (m *Metrics) verified(ok bool) {
	if m == nil {
		return
	}
	if ok {
		m.verifies.WithLabelValues("verified").Inc()
	} else {
		m.verifies.WithLabelValues("not_found").Inc()
	}
}
