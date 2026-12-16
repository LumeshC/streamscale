package visits

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/LumeshC/streamscale/pkg/conn"
	"github.com/LumeshC/streamscale/pkg/visit"
	"github.com/LumeshC/streamscale/stream-processor/internal/classify"
	"github.com/LumeshC/streamscale/stream-processor/internal/dlq"
	"github.com/google/uuid"
	"github.com/segmentio/kafka-go"
)

const (
	maxBatch   = 500
	batchWait  = 200 * time.Millisecond
	addTimeout = 15 * time.Second
	maxWait    = 10 * time.Second // between attempts while the database or Kafka is unavailable
)

type adder interface {
	Add(ctx context.Context, batch []visit.Event) (map[string]int, error)
	Ping(ctx context.Context) error
}

type reader interface {
	FetchMessage(ctx context.Context) (kafka.Message, error)
	CommitMessages(ctx context.Context, msgs ...kafka.Message) error
}

// Consumer stores the visits of the topic. It commits only what is stored or in the dead-letter topic, and
// waits as long as the database is unavailable: the visits stay in Kafka.
type Consumer struct {
	r     reader
	store adder
	dlq   dlq.Publisher
	m     *Metrics
	log   *slog.Logger
	delay time.Duration // first wait after a failure
}

// NewReader returns the reader of the topic.
func NewReader(brokers []string, topic, group string) *kafka.Reader {
	return kafka.NewReader(kafka.ReaderConfig{Brokers: brokers, Dialer: conn.KafkaDialer(), GroupID: group, Topic: topic,
		MinBytes: 1, MaxBytes: 10e6, MaxWait: 500 * time.Millisecond, StartOffset: kafka.FirstOffset})
}

func NewConsumer(r reader, s adder, d dlq.Publisher, m *Metrics, log *slog.Logger) *Consumer {
	return &Consumer{r: r, store: s, dlq: d, m: m, log: log, delay: 500 * time.Millisecond}
}

// Run works until ctx ends.
func (c *Consumer) Run(ctx context.Context) {
	wait := c.delay
	for ctx.Err() == nil {
		msgs, err := c.fetch(ctx)
		if len(msgs) > 0 {
			if !c.handle(ctx, msgs) {
				return // ctx ended; nothing of this batch was committed
			}
			wait = c.delay
		}
		if err != nil && ctx.Err() == nil {
			c.log.Error("reading visits failed; retrying", "err", err)
			wait = pause(ctx, wait)
		}
	}
}

// pause waits and returns the next, longer wait.
func pause(ctx context.Context, d time.Duration) time.Duration {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
	return min(2*d, maxWait)
}

// fetch returns at least one message, and more if they arrive at once.
func (c *Consumer) fetch(ctx context.Context) ([]kafka.Message, error) {
	m, err := c.r.FetchMessage(ctx)
	if err != nil {
		return nil, err
	}
	msgs := []kafka.Message{m}
	more, cancel := context.WithTimeout(ctx, batchWait)
	defer cancel()
	for len(msgs) < maxBatch {
		m, err := c.r.FetchMessage(more)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				err = nil
			}
			return msgs, err
		}
		msgs = append(msgs, m)
	}
	return msgs, nil
}

// handle stores a batch and commits it. It returns false only if ctx ended before that.
func (c *Consumer) handle(ctx context.Context, msgs []kafka.Message) bool {
	good := make([]kafka.Message, 0, len(msgs))
	events := make([]visit.Event, 0, len(msgs))
	for _, m := range msgs {
		e, err := decode(m.Value, time.Now())
		if err != nil {
			if !c.reject(ctx, m, "", malformed, classify.Malformed("invalid_visit", err)) {
				return false
			}
			continue
		}
		good, events = append(good, m), append(events, e)
	}
	if !c.add(ctx, good, events) {
		return false
	}
	for wait := c.delay; ; {
		err := c.r.CommitMessages(ctx, msgs...)
		if err == nil {
			return true
		}
		if ctx.Err() != nil {
			return false // they come again; their IDs make that harmless
		}
		c.log.Warn("committing visits failed; retrying", "err", err)
		wait = pause(ctx, wait)
	}
}

// add stores visits. If a working database refuses a batch, the halves are tried, so that one bad visit
// does not take the others with it.
func (c *Consumer) add(ctx context.Context, msgs []kafka.Message, events []visit.Event) bool {
	if len(events) == 0 {
		return true
	}
	waiting := false
	defer func() {
		if waiting {
			c.m.waiting.Set(0)
		}
	}()
	for wait := c.delay; ; wait = pause(ctx, wait) {
		actx, cancel := context.WithTimeout(ctx, addTimeout)
		n, err := c.store.Add(actx, events)
		cancel()
		if err == nil {
			for outcome, k := range n {
				c.m.visits.WithLabelValues(outcome).Add(float64(k))
			}
			if waiting {
				c.log.Info("visits are stored again")
			}
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		if classify.Of(err).Class == classify.ClassPermanent {
			if len(events) == 1 {
				return c.reject(ctx, msgs[0], events[0].ID, failed, err)
			}
			h := len(events) / 2
			return c.add(ctx, msgs[:h], events[:h]) && c.add(ctx, msgs[h:], events[h:])
		}
		if !waiting {
			waiting = true
			c.m.waiting.Set(1)
			c.log.Warn("visits cannot be stored; waiting (they stay in Kafka)", "err", err)
		}
	}
}

// reject moves a visit to the dead-letter topic. It returns false only if ctx ended before that.
func (c *Consumer) reject(ctx context.Context, m kafka.Message, id, outcome string, cause error) bool {
	e := classify.Of(cause)
	meta := dlq.Meta{OriginalTopic: m.Topic, Partition: m.Partition, Offset: m.Offset, EventID: id,
		FailureClass: e.Class, Reason: e.Reason, Error: e.Error(), Attempts: 1}
	for wait := c.delay; ; wait = pause(ctx, wait) {
		err := c.dlq.Publish(ctx, m.Value, meta)
		if err == nil {
			c.m.visits.WithLabelValues(outcome).Inc()
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		c.log.Error("dead-letter topic not available; waiting", "err", err)
	}
}

// decode checks a message. The collector sends only valid ones, so anything else is a fault.
func decode(b []byte, now time.Time) (visit.Event, error) {
	var e visit.Event
	if err := json.Unmarshal(b, &e); err != nil {
		return e, errors.New("not a visit") // without the decoder's text, which quotes the message
	}
	_, idErr := uuid.Parse(e.ID)
	v, hexErr := hex.DecodeString(e.Visitor)
	switch {
	case e.Version != visit.SchemaVersion:
		return e, errors.New("unknown version")
	case idErr != nil || !visit.ValidKey(e.Key):
		return e, errors.New("invalid ID or key")
	case e.Type != visit.PageView && e.Type != visit.Action && e.Type != visit.Consent:
		return e, errors.New("unknown type")
	case (e.Type == visit.Action) != (e.Action != ""):
		return e, errors.New("action and type do not fit")
	case hexErr != nil || len(v) != 0 && len(v) != 16:
		return e, errors.New("invalid visitor")
	case e.Time.Year() < 2020 || e.Time.After(now.Add(10*time.Minute)):
		return e, errors.New("invalid time")
	case e.Path == "" || e.Device == "" || e.Browser == "":
		return e, errors.New("incomplete")
	}
	for _, s := range []string{e.Host, e.Path, e.Referrer, e.Source, e.Medium, e.Campaign, e.Device, e.Browser, e.Country, e.Action} {
		if len(s) > 4096 || !utf8.ValidString(s) || strings.IndexByte(s, 0) >= 0 {
			return e, errors.New("invalid text")
		}
	}
	return e, nil
}
