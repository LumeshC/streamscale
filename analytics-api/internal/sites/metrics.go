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
	reportSLO    *prometheus.CounterVec // P1-2
	checkSLO     *prometheus.CounterVec // P1-2
}

// P1-2 service level objectives (docs/guides/operations.md#service-level-objectives): a report of up to
// ReportSLOPages pages is on time if it ends within ReportSLOTarget; a check is on time if it ends less than one
// interval after it was due, so the newest result of a website is never older than two intervals.
const (
	ReportSLOTarget = 30 * time.Minute
	ReportSLOPages  = 100
)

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
	m.reportSLO = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "site_report_slo_total",
		Help: "Ended reports by size (pages: up_to_100, over_100) and whether they ended within 30 minutes (result: met, " +
			"missed). Reports stopped at their time limit are missed; cancelled reports are not counted."}, []string{"pages", "result"})
	m.checkSLO = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "site_check_slo_total",
		Help: "Checks by whether they ended less than one interval after they were due (result: met, missed)."}, []string{"result"})
	reg.MustRegister(m.startedTotal, m.endedTotal, m.steps, m.seconds, m.checks, m.checkErrors, m.late, m.verifies,
		m.reportSLO, m.checkSLO)
	for _, size := range []string{"up_to_100", "over_100"} {
		for _, r := range []string{"met", "missed"} {
			m.reportSLO.WithLabelValues(size, r)
		}
	}
	for _, r := range []string{"met", "missed"} {
		m.checkSLO.WithLabelValues(r)
	}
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

// reportEnded counts an ended report against its objective (P1-2).
func (m *Metrics) reportEnded(reason string, pages int, d time.Duration) {
	if m == nil || reason == endCancelled {
		return
	}
	size, result := "up_to_100", "met"
	if pages > ReportSLOPages {
		size = "over_100"
	}
	if reason == endTimeLimit || d > ReportSLOTarget {
		result = "missed"
	}
	m.reportSLO.WithLabelValues(size, result).Inc()
}

// checkEnded counts a check against its objective (P1-2): late is how long after it was due it ended.
func (m *Metrics) checkEnded(late, every time.Duration) {
	if m == nil {
		return
	}
	result := "met"
	if late >= every {
		result = "missed"
	}
	m.checkSLO.WithLabelValues(result).Inc()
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
