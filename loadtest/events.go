package main

import (
	"context"
	"flag"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LumeshC/streamscale/pkg/conn"
	"github.com/LumeshC/streamscale/pkg/event"
	"github.com/google/uuid"
	"github.com/segmentio/kafka-go"
)

// runUsers returns the user IDs of a run. Every event of a run belongs to one of them, so the
// stored events of a run are found through the (user_id, ts) index.
func runUsers(run string, n int) []string {
	ns := uuid.NewSHA1(uuid.NameSpaceOID, []byte("streamscale-loadtest"))
	out := make([]string, n)
	for i := range out {
		out[i] = uuid.NewSHA1(ns, []byte(fmt.Sprintf("%s/%d", run, i))).String()
	}
	return out
}

var (
	types   = []event.Type{event.TypePageView, event.TypePageView, event.TypePageView, event.TypeSearch, event.TypeLogin, event.TypeLogout, event.TypePurchase, event.TypePaymentSuccess, event.TypePaymentFailure}
	regions = []string{"us-east", "us-west", "eu-west", "ap-south"}
)

type eventsResult struct {
	Test        string  `json:"test"`
	Run         string  `json:"run"`
	Started     string  `json:"started"`
	Finished    string  `json:"finished"`
	Unique      int     `json:"unique_events"`
	Duplicates  int     `json:"duplicates_sent"`
	Late        int     `json:"late_events"`
	LateSec     int     `json:"late_by_s"`
	Accepted    int64   `json:"messages_accepted"`
	NotAccepted int64   `json:"messages_not_accepted"`
	Retries     int64   `json:"batch_retries"`
	Seconds     float64 `json:"seconds"`
	Rate        float64 `json:"accepted_per_s"`
	TargetRate  int     `json:"target_rate"`
	Batch       Dist    `json:"batch_ack_latency"`
	BatchSize   int     `json:"batch_size"`
	Writers     int     `json:"writers"`
}

func runEvents(args []string) (any, error) {
	fs := flag.NewFlagSet("events", flag.ExitOnError)
	brokers := fs.String("brokers", env("KAFKA_BROKERS", "localhost:9092"), "Kafka brokers")
	topic := fs.String("topic", env("KAFKA_TOPIC", "events"), "topic")
	run := fs.String("run", "", "run ID (required)")
	count := fs.Int("count", 10000, "unique events")
	rate := fs.Int("rate", 0, "messages per second (0 = as fast as accepted)")
	users := fs.Int("users", 200, "users in the run")
	dup := fs.Float64("dup", 0, "fraction of events sent a second time")
	late := fs.Float64("late", 0, "fraction of events with a timestamp in the past")
	lateSec := fs.Int("late-sec", 20, "how late the late events are")
	batch := fs.Int("batch", 200, "messages per produce request")
	writers := fs.Int("writers", 4, "concurrent producers")
	giveUp := fs.Duration("give-up", 10*time.Minute, "keep retrying a batch this long")
	_ = fs.Parse(args)
	if *run == "" {
		return nil, fmt.Errorf("-run is required")
	}
	if err := conn.Init(); err != nil {
		return nil, err
	}

	// Build the send order: unique events, some sent twice, shuffled. Timestamps are set when the
	// batch is sent, so latency figures start at the moment of sending.
	type item struct {
		e    event.Event
		late bool
	}
	ids := runUsers(*run, *users)
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 1))
	items := make([]item, 0, *count)
	nLate := 0
	for i := 0; i < *count; i++ {
		t := types[r.IntN(len(types))]
		e := event.Event{
			EventID:   uuid.NewString(),
			EventType: t,
			UserID:    ids[r.IntN(len(ids))],
			Region:    regions[r.IntN(len(regions))],
			Metadata:  map[string]string{"loadtest_run": *run},
		}
		if t.RequiresCommerce() {
			e.ProductID = fmt.Sprintf("p-%d", r.IntN(500))
			e.Amount = fmt.Sprintf("%d.%02d", 1+r.IntN(200), r.IntN(100))
			e.Currency = "USD"
		}
		isLate := r.Float64() < *late
		if isLate {
			nLate++
			e.Metadata["loadtest_late"] = "1"
		}
		items = append(items, item{e, isLate})
	}
	nDup := int(float64(*count) * *dup)
	for i := 0; i < nDup; i++ {
		items = append(items, items[r.IntN(*count)])
	}
	r.Shuffle(len(items), func(i, j int) { items[i], items[j] = items[j], items[i] })

	batches := make(chan []item)
	go func() {
		defer close(batches)
		for i := 0; i < len(items); i += *batch {
			batches <- items[i:min(i+*batch, len(items))]
		}
	}()

	var accepted, failed, retries atomic.Int64
	var mu sync.Mutex
	var lat []time.Duration
	var sent atomic.Int64
	start := time.Now()
	var wg sync.WaitGroup
	for w := 0; w < *writers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			kw := &kafka.Writer{
				Addr:         kafka.TCP(strings.Split(*brokers, ",")...),
				Transport:    conn.KafkaTransport(),
				Topic:        *topic,
				Balancer:     &kafka.Hash{},
				RequiredAcks: kafka.RequireAll,
				BatchSize:    *batch,
				BatchTimeout: time.Millisecond,
				MaxAttempts:  1,
			}
			defer kw.Close()
			for b := range batches {
				if *rate > 0 { // pace by messages sent so far
					due := start.Add(time.Duration(float64(sent.Add(int64(len(b)))-int64(len(b))) / float64(*rate) * float64(time.Second)))
					time.Sleep(time.Until(due))
				}
				now := time.Now().UTC()
				msgs := make([]kafka.Message, len(b))
				for i, it := range b {
					e := it.e
					e.Timestamp = now
					if it.late {
						e.Timestamp = now.Add(-time.Duration(*lateSec) * time.Second)
					}
					payload, err := event.Marshal(e)
					if err != nil {
						panic(err) // generated events are valid by construction
					}
					msgs[i] = kafka.Message{Key: []byte(e.UserID), Value: payload, Time: e.Timestamp,
						Headers: []kafka.Header{{Key: "event_type", Value: []byte(e.EventType)}}}
				}
				// An unaccepted batch is retried until accepted or give-up: during an outage the
				// producer waits, as a real client would; only accepted messages count as sent.
				deadline := time.Now().Add(*giveUp)
				for {
					t0 := time.Now()
					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					err := kw.WriteMessages(ctx, msgs...)
					cancel()
					if err == nil {
						mu.Lock()
						lat = append(lat, time.Since(t0))
						mu.Unlock()
						accepted.Add(int64(len(msgs)))
						break
					}
					if time.Now().After(deadline) {
						failed.Add(int64(len(msgs)))
						break
					}
					retries.Add(1)
					time.Sleep(500 * time.Millisecond)
				}
			}
		}()
	}
	wg.Wait()
	secs := time.Since(start).Seconds()
	res := eventsResult{
		Test: "events", Run: *run, Started: start.UTC().Format(time.RFC3339Nano), Finished: time.Now().UTC().Format(time.RFC3339Nano),
		Unique: *count, Duplicates: nDup, Late: nLate, LateSec: *lateSec,
		Accepted: accepted.Load(), NotAccepted: failed.Load(), Retries: retries.Load(),
		Seconds: round(secs), Rate: round(float64(accepted.Load()) / secs), TargetRate: *rate,
		Batch: dist(lat), BatchSize: *batch, Writers: *writers,
	}
	if failed.Load() > 0 {
		return res, fmt.Errorf("%d messages were never accepted", failed.Load())
	}
	return res, nil
}
