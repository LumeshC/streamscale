package extraction

// Phase 11: extraction metrics of the analytics API (submissions, dispatch, sweeper,
// cleanup, dead letters). All methods are nil-safe so tests and fakes need no registry.

import (
	"context"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"time"

	"github.com/LumeshC/streamscale/pkg/obs"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
)

// Metrics groups the API's extraction metrics.
type Metrics struct {
	jobsSubmitted    *prometheus.CounterVec
	sourcesSubmitted *prometheus.CounterVec
	retries          prometheus.Counter
	produced         *prometheus.CounterVec
	produceErrors    *prometheus.CounterVec
	produceSeconds   prometheus.Histogram
	sweeper          *prometheus.CounterVec
	sweepSeconds     *prometheus.HistogramVec
	cleanupRuns      *prometheus.CounterVec
	cleanupObjects   prometheus.Counter
	cleanupBytes     prometheus.Counter
	dlqRecorded      *prometheus.CounterVec
	dlqReplays       *prometheus.CounterVec
}

// NewMetrics registers the extraction metrics.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	ns := obs.Namespace
	m := &Metrics{
		jobsSubmitted: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "extraction_jobs_submitted_total",
			Help: "Extraction submissions by outcome (accepted, replayed, conflict, rejected, refresh)."}, []string{"outcome"}),
		sourcesSubmitted: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "extraction_sources_submitted_total",
			Help: "URLs submitted, by what happened (fetch, reused, joined)."}, []string{"change_kind"}),
		retries: prometheus.NewCounter(prometheus.CounterOpts{Namespace: ns, Name: "extraction_manual_retries_total",
			Help: "Failed URLs re-queued by POST …/retry or a dead-letter replay."}),
		produced: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "kafka_produced_total",
			Help: "Kafka messages produced, by topic."}, []string{"topic"}),
		produceErrors: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "kafka_produce_errors_total",
			Help: "Failed Kafka produce calls, by topic."}, []string{"topic"}),
		produceSeconds: prometheus.NewHistogram(prometheus.HistogramOpts{Namespace: ns, Name: "kafka_produce_seconds",
			Help: "Kafka produce call duration.", Buckets: obs.FastBuckets}),
		sweeper: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "extraction_sweeper_actions_total",
			Help: "Sweeper recoveries by action (dispatched, lease_expired, stale_recovered, stale_jobs, followers_completed, followers_released, purged)."},
			[]string{"action"}),
		sweepSeconds: prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: ns, Name: "extraction_sweep_seconds",
			Help: "Sweep duration by outcome.", Buckets: obs.FastBuckets}, []string{"outcome"}),
		cleanupRuns: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "cleanup_runs_total",
			Help: "Cleanup job runs by outcome."}, []string{"outcome"}),
		cleanupObjects: prometheus.NewCounter(prometheus.CounterOpts{Namespace: ns, Name: "cleanup_objects_deleted_total",
			Help: "Stored files deleted by the cleanup (unreferenced objects and expired raw files)."}),
		cleanupBytes: prometheus.NewCounter(prometheus.CounterOpts{Namespace: ns, Name: "cleanup_bytes_freed_total",
			Help: "Bytes freed by the cleanup."}),
		dlqRecorded: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "dead_letters_recorded_total",
			Help: "DLQ messages recorded in dead_letters, by topic and reason."}, []string{"topic", "reason"}),
		dlqReplays: prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: "dead_letters_resolved_total",
			Help: "Dead letters resolved by admins, by action (replayed, discarded)."}, []string{"action"}),
	}
	reg.MustRegister(m.jobsSubmitted, m.sourcesSubmitted, m.retries, m.produced, m.produceErrors, m.produceSeconds,
		m.sweeper, m.sweepSeconds, m.cleanupRuns, m.cleanupObjects, m.cleanupBytes, m.dlqRecorded, m.dlqReplays)
	// Start the known series at 0: a counter that first appears at 3 shows no increase.
	for _, o := range []string{"accepted", "replayed", "conflict", "rejected", "refresh"} {
		m.jobsSubmitted.WithLabelValues(o)
	}
	for _, k := range []string{"fetch", "reused", "joined"} {
		m.sourcesSubmitted.WithLabelValues(k)
	}
	for _, a := range []string{"dispatched", "lease_expired", "stale_recovered", "stale_jobs", "followers_completed",
		"followers_released", "purged"} {
		m.sweeper.WithLabelValues(a)
	}
	for _, o := range []string{"ok", "error"} {
		m.cleanupRuns.WithLabelValues(o)
	}
	for _, t := range []string{"extraction.dlq", "intelligence.dlq"} {
		for r := range dlqReasons {
			m.dlqRecorded.WithLabelValues(t, r)
		}
	}
	for _, a := range []string{"replayed", "discarded"} {
		m.dlqReplays.WithLabelValues(a)
	}
	return m
}

func (m *Metrics) submitted(outcome string, sources []Source) {
	if m == nil {
		return
	}
	m.jobsSubmitted.WithLabelValues(outcome).Inc()
	for _, s := range sources {
		kind := "fetch"
		switch {
		case s.ReusedFrom != nil:
			kind = "reused"
		case s.JoinedSource != nil:
			kind = "joined"
		}
		m.sourcesSubmitted.WithLabelValues(kind).Inc()
	}
}

func (m *Metrics) rejected(outcome string) {
	if m != nil {
		m.jobsSubmitted.WithLabelValues(outcome).Inc()
	}
}

func (m *Metrics) retried(n int) {
	if m != nil {
		m.retries.Add(float64(n))
	}
}

func (m *Metrics) swept(action string, n int) {
	if m != nil && n > 0 {
		m.sweeper.WithLabelValues(action).Add(float64(n))
	}
}

func (m *Metrics) sweepDone(took time.Duration, err error) {
	if m == nil {
		return
	}
	outcome := "ok"
	if err != nil {
		outcome = "error"
	}
	m.sweepSeconds.WithLabelValues(outcome).Observe(took.Seconds())
}

func (m *Metrics) cleaned(rep CleanupReport) {
	if m == nil {
		return
	}
	outcome := "ok"
	if rep.Error != "" {
		outcome = "error"
	}
	m.cleanupRuns.WithLabelValues(outcome).Inc()
	m.cleanupObjects.Add(float64(rep.ObjectsDeleted + rep.LegacyDeleted))
	m.cleanupBytes.Add(float64(rep.BytesFreed))
}

func (m *Metrics) recorded(dl DeadLetter) {
	if m != nil {
		m.dlqRecorded.WithLabelValues(dlqTopic(dl.Topic), obs.Bounded(dl.Reason, dlqReasons)).Inc()
	}
}

func (m *Metrics) resolved(action string) {
	if m != nil {
		m.dlqReplays.WithLabelValues(action).Inc()
	}
}

var dlqReasons = map[string]bool{"retries_exhausted": true, "malformed_message": true, "unsupported_schema_version": true,
	"worker_lost": true, "unknown": true}

func dlqTopic(t string) string {
	return obs.Bounded(t, map[string]bool{"extraction.dlq": true, "intelligence.dlq": true})
}

// InstrumentedPublisher counts produced messages and errors per topic.
type InstrumentedPublisher struct {
	Publisher
	M *Metrics
}

// Publish forwards to the publisher and records the outcome per topic.
func (p InstrumentedPublisher) Publish(ctx context.Context, msgs []Outgoing) error {
	// Phase 11.3: one producer span per batch; each message carries its trace context, so
	// the worker's attempt continues the request's trace.
	ctx, span := obs.Tracer().Start(ctx, "kafka publish", trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(attribute.String("messaging.system", "kafka"), attribute.Int("messaging.batch.message_count", len(msgs))))
	defer span.End()
	for i := range msgs {
		if msgs[i].Headers == nil {
			msgs[i].Headers = map[string]string{}
		}
		obs.InjectMap(ctx, msgs[i].Headers)
	}
	start := time.Now()
	err := p.Publisher.Publish(ctx, msgs)
	if err != nil {
		obs.SpanError(span, "kafka_produce_failed")
	}
	if p.M == nil {
		return err
	}
	p.M.produceSeconds.Observe(time.Since(start).Seconds())
	for _, msg := range msgs {
		topic := obs.Bounded(msg.Topic, knownTopics)
		if err != nil {
			p.M.produceErrors.WithLabelValues(topic).Inc()
		} else {
			p.M.produced.WithLabelValues(topic).Inc()
		}
	}
	return err
}

var knownTopics = map[string]bool{"extraction.jobs": true, "extraction.retry": true,
	"extraction.documents": true, "extraction.documents.retry": true, "extraction.completed": true,
	"extraction.failed": true, "extraction.processed": true, "extraction.dlq": true, "intelligence.requests": true,
	"intelligence.events": true, "intelligence.dlq": true}

// DeadLetterCollector reports streamscale_dead_letters{topic,status} from the database at
// scrape time (2 s timeout; on failure the series are omitted and the error counted).
type DeadLetterCollector struct {
	pool   *pgxpool.Pool
	desc   *prometheus.Desc
	errors prometheus.Counter
}

// NewDeadLetterCollector builds the collector.
func NewDeadLetterCollector(pool *pgxpool.Pool) *DeadLetterCollector {
	return &DeadLetterCollector{pool: pool,
		desc: prometheus.NewDesc(obs.Namespace+"_dead_letters", "Dead letters by topic and status.",
			[]string{"topic", "status"}, nil),
		errors: prometheus.NewCounter(prometheus.CounterOpts{Namespace: obs.Namespace,
			Name: "dead_letters_scrape_errors_total", Help: "Failed dead-letter count queries."}),
	}
}

func (c *DeadLetterCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.desc
	c.errors.Describe(ch)
}

func (c *DeadLetterCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	counts := map[[2]string]float64{}
	for _, t := range []string{"extraction.dlq", "intelligence.dlq"} {
		for _, st := range []string{DLOpen, DLReplayed, DLDiscarded} {
			counts[[2]string{t, st}] = 0
		}
	}
	rows, err := c.pool.Query(ctx, `SELECT topic, status, count(*) FROM dead_letters GROUP BY 1, 2`)
	if err == nil {
		for rows.Next() {
			var t, st string
			var n int64
			if err = rows.Scan(&t, &st, &n); err != nil {
				break
			}
			counts[[2]string{dlqTopic(t), st}] += float64(n)
		}
		rows.Close()
		if err == nil {
			err = rows.Err()
		}
	}
	if err != nil {
		c.errors.Inc()
	} else {
		for k, v := range counts {
			ch <- prometheus.MustNewConstMetric(c.desc, prometheus.GaugeValue, v, k[0], k[1])
		}
	}
	c.errors.Collect(ch)
}
