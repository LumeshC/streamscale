package collect

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/LumeshC/streamscale/pkg/conn"
	"github.com/LumeshC/streamscale/pkg/visit"
	"github.com/segmentio/kafka-go"
)

const maxBatch = 500

type writer interface {
	WriteMessages(ctx context.Context, msgs ...kafka.Message) error
}

// NewWriter returns the Kafka writer of the topic. A website's visits share a partition.
func NewWriter(brokers []string, topic string) *kafka.Writer {
	return &kafka.Writer{
		Addr: kafka.TCP(brokers...), Transport: conn.KafkaTransport(), Topic: topic, Balancer: &kafka.Hash{},
		RequiredAcks: kafka.RequireAll, BatchSize: maxBatch, BatchTimeout: 5 * time.Millisecond,
		WriteTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second, MaxAttempts: 1,
	}
}

// Queue holds visits between the answer to the browser and Kafka. It is limited in number and
// time: what does not fit, or waits longer than maxWait, is lost and counted.
type Queue struct {
	ch      chan visit.Event
	w       writer
	maxWait time.Duration
	m       *Metrics
	log     *slog.Logger
}

func NewQueue(w writer, size int, maxWait time.Duration, m *Metrics, log *slog.Logger) *Queue {
	return &Queue{ch: make(chan visit.Event, size), w: w, maxWait: maxWait, m: m, log: log}
}

// Add takes a visit unless the queue is full.
func (q *Queue) Add(e visit.Event) bool {
	select {
	case q.ch <- e:
		return true
	default:
		return false
	}
}

// Len is the number of waiting visits.
func (q *Queue) Len() int { return len(q.ch) }

// Run sends visits until ctx ends, then what is left for at most grace.
func (q *Queue) Run(ctx context.Context, grace time.Duration) {
	sendCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(grace, cancel) })
	defer stop()
	for {
		select {
		case e := <-q.ch:
			q.send(sendCtx, q.batch(e))
		case <-ctx.Done():
			for {
				select {
				case e := <-q.ch:
					q.send(sendCtx, q.batch(e))
				default:
					return
				}
			}
		}
	}
}

// batch takes what is already waiting; it does not wait for more.
func (q *Queue) batch(first visit.Event) []visit.Event {
	out := []visit.Event{first}
	for len(out) < maxBatch {
		select {
		case e := <-q.ch:
			out = append(out, e)
		default:
			return out
		}
	}
	return out
}

// send repeats until Kafka has the batch or its first visit is too old. A repetition may deliver
// a visit twice; its ID makes that harmless.
func (q *Queue) send(ctx context.Context, batch []visit.Event) {
	msgs := make([]kafka.Message, 0, len(batch))
	for _, e := range batch {
		b, err := json.Marshal(e)
		if err != nil { // only strings and a time: cannot happen
			q.m.lost.Inc()
			continue
		}
		msgs = append(msgs, kafka.Message{Key: []byte(e.Key), Value: b})
	}
	for wait, warned := 100*time.Millisecond, false; ; wait = min(2*wait, 5*time.Second) {
		err := q.w.WriteMessages(ctx, msgs...)
		if err == nil {
			q.m.sent.Add(float64(len(msgs)))
			if warned {
				q.log.Info("kafka accepts visits again", "waiting", q.Len())
			}
			return
		}
		if ctx.Err() != nil || time.Since(batch[0].Time) > q.maxWait {
			q.m.lost.Add(float64(len(msgs)))
			q.log.Error("visits lost: kafka did not accept them in time", "visits", len(msgs), "err", err)
			return
		}
		if !warned {
			warned = true
			q.log.Warn("kafka does not accept visits; they wait in memory", "visits", len(msgs), "err", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}
