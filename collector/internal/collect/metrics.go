package collect

import (
	"github.com/LumeshC/streamscale/pkg/obs"
	"github.com/prometheus/client_golang/prometheus"
)

// What became of a request.
const (
	accepted       = "accepted"
	invalid        = "invalid"
	bot            = "bot"
	optedOut       = "opted_out"
	addressLimited = "address_limited"
	siteLimited    = "site_limited"
	queueFull      = "queue_full"
)

// Metrics of the collector. No label names a website or a visitor.
type Metrics struct {
	requests           *prometheus.CounterVec
	sent, lost, spikes prometheus.Counter
}

func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: obs.Namespace, Name: "collector_requests_total",
			Help: "Visits reported by websites, by what became of them."}, []string{"outcome"}),
		sent: prometheus.NewCounter(prometheus.CounterOpts{Namespace: obs.Namespace, Name: "collector_visits_sent_total",
			Help: "Visits that Kafka accepted."}),
		lost: prometheus.NewCounter(prometheus.CounterOpts{Namespace: obs.Namespace, Name: "collector_visits_lost_total",
			Help: "Accepted visits that Kafka did not accept in time."}),
		spikes: prometheus.NewCounter(prometheus.CounterOpts{Namespace: obs.Namespace, Name: "collector_visits_spike_total",
			Help: "Visits from a network that sent a website most of its visits."}),
	}
	for _, o := range []string{accepted, invalid, bot, optedOut, addressLimited, siteLimited, queueFull} {
		m.requests.WithLabelValues(o)
	}
	reg.MustRegister(m.requests, m.sent, m.lost, m.spikes)
	return m
}

// Watch adds gauges for the queue and the age of the country database.
func Watch(reg prometheus.Registerer, queue func() int, countryBuilt func() float64) {
	reg.MustRegister(
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{Namespace: obs.Namespace, Name: "collector_queue_visits",
			Help: "Visits waiting for Kafka."}, func() float64 { return float64(queue()) }),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{Namespace: obs.Namespace, Name: "collector_country_db_built_seconds",
			Help: "When the country database in use was made, Unix time; 0: none."}, countryBuilt),
	)
}
