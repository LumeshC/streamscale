package consume

import (
	"context"
	"errors"
	"github.com/LumeshC/streamscale/pkg/conn"
	"github.com/LumeshC/streamscale/pkg/obs"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"log/slog"
	"time"

	"github.com/LumeshC/streamscale/pkg/analytics"
	"github.com/LumeshC/streamscale/pkg/event"
	"github.com/LumeshC/streamscale/stream-processor/internal/classify"
	"github.com/LumeshC/streamscale/stream-processor/internal/dlq"
	"github.com/LumeshC/streamscale/stream-processor/internal/retry"
	"github.com/LumeshC/streamscale/stream-processor/internal/store"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/segmentio/kafka-go"
)

// EventStore is the durable write path used by the processor.
type EventStore interface {
	Process(ctx context.Context, e event.Event) (store.ProcessOutcome, error)
	RecordStatus(ctx context.Context, rec store.StatusRecord) error
}

// RealtimeSink receives newly inserted events for best-effort real-time state
// (Phase 4, Redis). Implementations must not block beyond their own timeout
// and must not fail the event: the durable write has already succeeded.
type RealtimeSink interface {
	Observe(ctx context.Context, e event.Event)
}

type Options struct {
	Brokers      []string
	Topic        string
	GroupID      string
	Retry        retry.Config
	Store        EventStore
	DLQ          dlq.Publisher
	Analytics    analytics.Engine // optional; Phase 3 windowed analytics
	Realtime     RealtimeSink     // optional; Phase 4 Redis real-time state
	Log          *slog.Logger
	WriteTimeout time.Duration
	Metrics      *Metrics      // Phase 11; nil = a private registry (tests)
	SummaryEvery time.Duration // INFO summary interval (default 30 s); per-event lines are DEBUG
}

type Processor struct {
	reader       *kafka.Reader
	store        EventStore
	dlq          dlq.Publisher
	analytics    analytics.Engine
	realtime     RealtimeSink
	log          *slog.Logger
	retry        retry.Config
	topic        string
	writeTimeout time.Duration
	metrics      *Metrics
	summaryEvery time.Duration
	now          func() time.Time
	outageDelay  time.Duration // first wait while the database is unavailable (doubles up to 10 s)
}

func New(opts Options) *Processor {
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.Retry.MaxAttempts == 0 {
		opts.Retry = retry.DefaultConfig()
	}
	if opts.WriteTimeout <= 0 {
		opts.WriteTimeout = 5 * time.Second
	}
	if opts.Metrics == nil {
		opts.Metrics = NewMetrics(prometheus.NewRegistry())
	}
	if opts.SummaryEvery <= 0 {
		opts.SummaryEvery = 30 * time.Second
	}
	return &Processor{
		store:        opts.Store,
		dlq:          opts.DLQ,
		analytics:    opts.Analytics,
		realtime:     opts.Realtime,
		log:          opts.Log,
		retry:        opts.Retry,
		topic:        opts.Topic,
		writeTimeout: opts.WriteTimeout,
		metrics:      opts.Metrics,
		summaryEvery: opts.SummaryEvery,
		now:          time.Now,
		outageDelay:  500 * time.Millisecond,
		reader: kafka.NewReader(kafka.ReaderConfig{
			Brokers:        opts.Brokers,
			Dialer:         conn.KafkaDialer(),
			GroupID:        opts.GroupID,
			Topic:          opts.Topic,
			MinBytes:       1,
			MaxBytes:       10e6,
			MaxWait:        500 * time.Millisecond,
			CommitInterval: 0,
			StartOffset:    kafka.FirstOffset,
		}),
	}
}

func (p *Processor) Close() error {
	var err error
	if p.reader != nil {
		err = p.reader.Close()
	}
	if p.dlq != nil {
		if cerr := p.dlq.Close(); cerr != nil && err == nil {
			err = cerr
		}
	}
	return err
}

func (p *Processor) Run(ctx context.Context) error {
	p.log.Info("consumer started", "topic", p.topic, "group", p.reader.Config().GroupID)
	sumCtx, stopSummary := context.WithCancel(ctx)
	defer stopSummary()
	go p.summarize(sumCtx)
	for {
		msg, err := p.reader.FetchMessage(ctx)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil
			}
			return err
		}
		if err := p.HandleMessage(ctx, msg); err != nil {
			p.log.Error("message handling failed; not committing",
				"partition", msg.Partition,
				"offset", msg.Offset,
				"err", err,
			)
			return err
		}
		if err := p.reader.CommitMessages(ctx, msg); err != nil {
			return err
		}
	}
}

// summarize logs what was processed every SummaryEvery at INFO (per-event lines are DEBUG).
func (p *Processor) summarize(ctx context.Context) {
	t := time.NewTicker(p.summaryEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			ins, dup, dlqd, lag := p.metrics.summary()
			if ins+dup+dlqd == 0 && len(lag) == 0 {
				continue
			}
			var total int64
			for _, l := range lag {
				total += l
			}
			p.log.Info("events summary", "interval_s", int(p.summaryEvery.Seconds()), "inserted", ins,
				"duplicates", dup, "dlq", dlqd, "lag", total, "lag_by_partition", lag)
		}
	}
}

// HandleMessage processes a single Kafka message. Exported for unit tests.
func (p *Processor) HandleMessage(ctx context.Context, msg kafka.Message) (err error) {
	// Phase 11.3: continue the producer's trace (the generator samples about 1 % of events).
	ctx, span := obs.Tracer().Start(obs.ExtractKafka(ctx, &msg), "events process",
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(attribute.String("messaging.system", "kafka"),
			attribute.String("messaging.destination.name", p.topic),
			attribute.Int("messaging.kafka.partition", msg.Partition)))
	defer func() {
		if err != nil {
			obs.SpanError(span, "not_committed")
		}
		span.End()
	}()
	start := p.now()
	p.metrics.read(p.topic, msg.Partition, msg.Offset, msg.HighWaterMark)
	e, parseErr := decodeAndValidate(msg.Value)
	if parseErr != nil {
		return p.toDLQ(ctx, msg, "", 0, parseErr, start)
	}

	outcome, attempts, err := p.process(ctx, e)
	if err != nil {
		c := classify.Of(err)
		if errors.Is(err, context.Canceled) ||
			(c != nil && (c.Reason == "context_done" || c.Reason == "context_deadline")) {
			return err
		}
		return p.toDLQ(ctx, msg, e.EventID, attempts, err, start)
	}

	status := store.StatusProcessed
	if outcome == store.OutcomeDuplicate {
		status = store.StatusDuplicate
	}
	if err := p.recordStatus(ctx, msg, e.EventID, status, "", "", attempts); err != nil {
		p.log.Error("failed to record processing status",
			"event_id", e.EventID,
			"status", status,
			"err", err,
		)
	}

	// Real-time state only for newly inserted events: PostgreSQL's idempotency
	// gates Redis, so Kafka redeliveries never double-count. Best-effort.
	if outcome == store.OutcomeInserted && p.realtime != nil {
		p.realtime.Observe(ctx, e)
	}

	// Analytics only for newly inserted events so duplicates never double-count.
	if outcome == store.OutcomeInserted && p.analytics != nil {
		closed, aerr := p.analytics.OnEvent(ctx, e)
		if aerr != nil {
			p.log.Error("analytics engine failed", "event_id", e.EventID, "err", aerr)
			return classify.Of(aerr)
		}
		if len(closed) > 0 {
			p.log.Info("windows closed",
				"count", len(closed),
				"event_id", e.EventID,
			)
		}
	}

	now := p.now()
	p.metrics.stored(e, string(outcome), now.Sub(start), now)
	// One line per event only at DEBUG (Phase 11): at INFO this was ~1 GB of logs a week.
	span.SetAttributes(attribute.String("event.type", string(e.EventType)), attribute.String("event.outcome", string(outcome)))
	p.log.DebugContext(ctx, "event processed",
		"event_id", e.EventID,
		"event_type", e.EventType,
		"outcome", outcome,
		"attempts", attempts,
		"partition", msg.Partition,
		"offset", msg.Offset,
	)
	return nil
}

// process stores the event. While PostgreSQL is unavailable it waits: the offset is not committed,
// so events stay in Kafka, and only events that fail with a working database go to the DLQ.
func (p *Processor) process(ctx context.Context, e event.Event) (outcome store.ProcessOutcome, attempts int, err error) {
	const healthyRounds = 3 // rounds of retries against a database that answers, before the DLQ
	var waitingSince time.Time
	delay := p.outageDelay
	defer func() {
		if !waitingSince.IsZero() {
			p.metrics.storeWaiting.Set(0)
			if err == nil {
				p.log.Info("database available again; resuming", "waited", p.now().Sub(waitingSince).Round(time.Millisecond).String())
			}
		}
	}()
	for healthy := 0; ; {
		n, perr := retry.Do(ctx, p.retry, func(int) error {
			writeCtx, cancel := context.WithTimeout(ctx, p.writeTimeout)
			defer cancel()
			var processErr error
			outcome, processErr = p.store.Process(writeCtx, e)
			return processErr
		})
		attempts += n
		if perr == nil {
			return outcome, attempts, nil
		}
		if ctx.Err() != nil {
			return "", attempts, classify.Transient("context_done", ctx.Err())
		}
		pinger, ok := p.store.(interface{ Ping(context.Context) error })
		if !ok || classify.Of(perr).Class != classify.ClassTransient {
			return "", attempts, perr
		}
		if !classify.StoreDown(perr) {
			pingCtx, cancel := context.WithTimeout(ctx, p.writeTimeout)
			pingErr := pinger.Ping(pingCtx)
			cancel()
			if pingErr == nil {
				if healthy++; healthy >= healthyRounds {
					return "", attempts, perr
				}
			}
		}
		if waitingSince.IsZero() {
			waitingSince = p.now()
			p.metrics.storeWaiting.Set(1)
			p.log.Warn("database unavailable; waiting (events stay in Kafka)", "err", perr)
		}
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return "", attempts, classify.Transient("context_done", ctx.Err())
		case <-t.C:
		}
		delay = min(delay*2, 10*time.Second)
	}
}

func decodeAndValidate(payload []byte) (event.Event, error) {
	e, err := event.Decode(payload)
	if err != nil {
		return event.Event{}, classify.Malformed("invalid_json", err)
	}
	if err := e.Validate(); err != nil {
		return event.Event{}, classify.Malformed("validation_failed", err)
	}
	return e, nil
}

func (p *Processor) toDLQ(ctx context.Context, msg kafka.Message, eventID string, attempts int, err error,
	start time.Time) error {
	c := classify.Of(err)
	trace.SpanFromContext(ctx).SetAttributes(attribute.String("event.outcome", "dlq"))
	p.log.ErrorContext(ctx, "sending event to dlq",
		"event_id", eventID,
		"error_class", c.Class,
		"error_code", c.Reason,
		"failure_class", c.Class,
		"failure_reason", c.Reason,
		"attempts", attempts,
		"partition", msg.Partition,
		"offset", msg.Offset,
		"err", c.Err,
	)

	if p.dlq == nil {
		return classify.Permanent("dlq_unavailable", errors.New("dlq publisher not configured"))
	}

	meta := dlq.Meta{
		OriginalTopic: p.topic,
		Partition:     msg.Partition,
		Offset:        msg.Offset,
		EventID:       eventID,
		FailureClass:  c.Class,
		Reason:        c.Reason,
		Attempts:      attempts,
	}
	if c.Err != nil {
		meta.Error = c.Err.Error()
	} else {
		meta.Error = c.Error()
	}

	publishErr := p.dlq.Publish(ctx, msg.Value, meta)
	if publishErr != nil {
		return classify.Transient("dlq_publish_failed", publishErr)
	}
	p.metrics.deadLettered(string(c.Class), c.Reason, p.now().Sub(start))

	if recErr := p.recordStatus(ctx, msg, eventID, store.StatusDLQ, string(c.Class), c.Reason, attempts); recErr != nil {
		p.log.Error("failed to record dlq status", "err", recErr, "event_id", eventID)
	}
	return nil
}

func (p *Processor) recordStatus(ctx context.Context, msg kafka.Message, eventID string, status store.Status, failureClass, failureReason string, attempts int) error {
	rec := store.StatusRecord{
		Topic:         p.topic,
		Partition:     msg.Partition,
		Offset:        msg.Offset,
		Status:        status,
		FailureClass:  failureClass,
		FailureReason: failureReason,
		Attempts:      attempts,
	}
	if eventID != "" {
		if id, err := uuid.Parse(eventID); err == nil {
			rec.EventID = &id
		}
	}
	writeCtx, cancel := context.WithTimeout(ctx, p.writeTimeout)
	defer cancel()
	return p.store.RecordStatus(writeCtx, rec)
}
