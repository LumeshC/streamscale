package consume

import (
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LumeshC/streamscale/pkg/event"
	"github.com/LumeshC/streamscale/pkg/obs"
	"github.com/prometheus/client_golang/prometheus"
)

// Metrics are the event-pipeline metrics of the stream processor (Phase 11).
type Metrics struct {
	received   *prometheus.CounterVec
	processed  *prometheus.CounterVec
	failed     *prometheus.CounterVec
	dlq        *prometheus.CounterVec
	duration   *prometheus.HistogramVec
	endToEnd   prometheus.Histogram
	lag        *prometheus.GaugeVec
	lastOffset *prometheus.GaugeVec
	// storeWaiting is 1 while an event waits for the database.
	storeWaiting prometheus.Gauge

	// For the periodic INFO summary (per-event lines are DEBUG).
	inserted, duplicates, dlqd atomic.Int64
	lagMu                      sync.Mutex
	lagByPartition             map[int]int64
}

// knownReasons bounds the DLQ reason label (classify reasons; anything else is "other").
var knownReasons = map[string]bool{
	"invalid_json": true, "validation_failed": true, "retries_exhausted": true, "metadata_json": true,
	"unique_violation": true, "check_violation": true, "not_null_violation": true, "invalid_input": true,
	"serialization": true, "store_error": true, "postgres_unavailable": true, "connectivity": true,
	"network": true, "dlq_unavailable": true, "dlq_publish_failed": true,
}

// NewMetrics registers the event-pipeline metrics.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	ns := obs.Namespace
	m := &Metrics{
		received: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "events_received_total",
			Help: "Kafka messages read from the events topic."}, []string{"topic", "partition"}),
		processed: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "events_processed_total",
			Help: "Events stored, by type and outcome (inserted, duplicate)."}, []string{"event_type", "outcome"}),
		failed: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "events_failed_total",
			Help: "Events that could not be stored and went to the DLQ, by failure class."}, []string{"error_class"}),
		dlq: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "events_dlq_total",
			Help: "Events published to the DLQ, by reason."}, []string{"reason"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: ns, Name: "event_processing_seconds",
			Help:    "Time to process one event (decode, store with retries, real-time and analytics updates).",
			Buckets: obs.FastBuckets}, []string{"outcome"}),
		endToEnd: prometheus.NewHistogram(prometheus.HistogramOpts{Namespace: ns, Name: "event_end_to_end_seconds",
			Help: "Event timestamp to stored (includes Kafka backlog).", Buckets: obs.LagBuckets}),
		lag: prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "kafka_consumer_lag",
			Help: "Messages behind the partition's high-water mark when the last message was read."},
			[]string{"topic", "partition"}),
		lastOffset: prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "kafka_consumer_offset",
			Help: "Offset of the last message read per partition."}, []string{"topic", "partition"}),
		storeWaiting: prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: "events_waiting_for_store",
			Help: "1 while processing is paused because PostgreSQL is unavailable."}),
		lagByPartition: map[int]int64{},
	}
	reg.MustRegister(m.received, m.processed, m.failed, m.dlq, m.duration, m.endToEnd, m.lag, m.lastOffset, m.storeWaiting)
	// Known series start at 0 (a counter first seen at N shows no increase).
	for _, t := range event.AllTypes {
		for _, o := range []string{"inserted", "duplicate"} {
			m.processed.WithLabelValues(string(t), o)
		}
	}
	for _, c := range []string{"malformed", "permanent", "transient"} {
		m.failed.WithLabelValues(c)
	}
	for _, r := range []string{"invalid_json", "validation_failed", "retries_exhausted"} {
		m.dlq.WithLabelValues(r)
	}
	return m
}

func (m *Metrics) read(topic string, partition int, offset, highWater int64) {
	p := strconv.Itoa(partition)
	m.received.WithLabelValues(topic, p).Inc()
	m.lastOffset.WithLabelValues(topic, p).Set(float64(offset))
	if highWater > 0 {
		lag := max(highWater-offset-1, 0)
		m.lag.WithLabelValues(topic, p).Set(float64(lag))
		m.lagMu.Lock()
		m.lagByPartition[partition] = lag
		m.lagMu.Unlock()
	}
}

func (m *Metrics) stored(e event.Event, outcome string, took time.Duration, now time.Time) {
	m.processed.WithLabelValues(eventTypeLabel(e.EventType), outcome).Inc()
	m.duration.WithLabelValues(outcome).Observe(took.Seconds())
	if !e.Timestamp.IsZero() {
		m.endToEnd.Observe(max(now.Sub(e.Timestamp).Seconds(), 0))
	}
	if outcome == "inserted" {
		m.inserted.Add(1)
	} else {
		m.duplicates.Add(1)
	}
}

func (m *Metrics) deadLettered(class, reason string, took time.Duration) {
	m.failed.WithLabelValues(obs.Bounded(class, map[string]bool{"malformed": true, "permanent": true,
		"transient": true})).Inc()
	m.dlq.WithLabelValues(obs.Bounded(reason, knownReasons)).Inc()
	m.duration.WithLabelValues("dlq").Observe(took.Seconds())
	m.dlqd.Add(1)
}

// summary returns and resets the counts since the last summary, and the latest lag.
func (m *Metrics) summary() (inserted, duplicates, dlq int64, lag map[string]int64) {
	lag = map[string]int64{}
	m.lagMu.Lock()
	for p, l := range m.lagByPartition {
		lag[strconv.Itoa(p)] = l
	}
	m.lagMu.Unlock()
	return m.inserted.Swap(0), m.duplicates.Swap(0), m.dlqd.Swap(0), lag
}

func eventTypeLabel(t event.Type) string {
	if _, err := event.ParseType(string(t)); err == nil {
		return string(t)
	}
	return "other"
}
