package consume

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/pkg/obs"
	"github.com/LumeshC/streamscale/stream-processor/internal/retry"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/segmentio/kafka-go"
)

func TestEventMetrics(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := NewMetrics(reg)
	logs := &bytes.Buffer{}
	st, d := newMemStore(), &memDLQ{}
	p := New(Options{Brokers: []string{"127.0.0.1:1"}, Topic: "events", GroupID: "t", Store: st, DLQ: d, Metrics: m,
		Log:   slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo})),
		Retry: retry.Config{MaxAttempts: 2, BaseDelay: time.Millisecond, MaxDelay: time.Millisecond}})
	ctx := context.Background()
	id := "11111111-1111-4111-8111-111111111111"
	for i, v := range [][]byte{validPayload(id), validPayload(id), []byte(`{bad`)} {
		msg := kafka.Message{Topic: "events", Partition: 1, Offset: int64(10 + i), HighWaterMark: 20, Value: v}
		if err := p.HandleMessage(ctx, msg); err != nil {
			t.Fatal(err)
		}
	}
	if got := testutil.ToFloat64(m.received.WithLabelValues("events", "1")); got != 3 {
		t.Fatalf("received %v", got)
	}
	if testutil.ToFloat64(m.processed.WithLabelValues("LOGIN", "inserted")) != 1 ||
		testutil.ToFloat64(m.processed.WithLabelValues("LOGIN", "duplicate")) != 1 {
		t.Fatal("processed outcomes")
	}
	if testutil.ToFloat64(m.failed.WithLabelValues("malformed")) != 1 ||
		testutil.ToFloat64(m.dlq.WithLabelValues("invalid_json")) != 1 {
		t.Fatal("dlq metrics")
	}
	if got := testutil.ToFloat64(m.lag.WithLabelValues("events", "1")); got != 7 { // 20 - 12 - 1
		t.Fatalf("lag %v", got)
	}
	if testutil.CollectAndCount(m.duration) != 3 || testutil.CollectAndCount(m.endToEnd) != 1 {
		t.Fatal("histograms not observed")
	}
	if v := obs.LabelViolations(reg, 100); len(v) != 0 {
		t.Fatalf("label violations: %v", v)
	}
	// Per-event lines are DEBUG: none at INFO; no user IDs anywhere.
	if strings.Contains(logs.String(), `"msg":"event processed"`) || strings.Contains(logs.String(), "user_id") {
		t.Fatalf("per-event INFO logs: %s", logs)
	}
	ins, dup, dl, lag := m.summary()
	if ins != 1 || dup != 1 || dl != 1 || lag["1"] != 7 {
		t.Fatalf("summary %d %d %d %v", ins, dup, dl, lag)
	}
	if ins, _, _, _ := m.summary(); ins != 0 {
		t.Fatal("summary must reset")
	}
}

func TestSummaryLogLine(t *testing.T) {
	logs := &syncBuffer{}
	m := NewMetrics(prometheus.NewRegistry())
	p := New(Options{Brokers: []string{"127.0.0.1:1"}, Topic: "events", GroupID: "t", Store: newMemStore(),
		DLQ: &memDLQ{}, Metrics: m, SummaryEvery: 20 * time.Millisecond,
		Log: slog.New(slog.NewJSONHandler(logs, nil)).With("service", "stream-processor")})
	if err := p.HandleMessage(context.Background(), kafka.Message{Topic: "events", Partition: 0, HighWaterMark: 5,
		Value: validPayload("22222222-2222-4222-8222-222222222222")}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go p.summarize(ctx)
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(logs.String(), "events summary") {
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("no summary line")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	line := strings.SplitN(logs.String(), "\n", 2)[0]
	var rec map[string]any
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"time", "level", "msg", "service", "inserted", "lag"} {
		if _, ok := rec[k]; !ok {
			t.Errorf("summary misses %q: %s", k, line)
		}
	}
	if rec["level"] != "INFO" || rec["inserted"] != float64(1) || rec["lag"] != float64(4) {
		t.Fatalf("summary %v", rec)
	}
}

func TestDLQErrorFieldsInLogs(t *testing.T) {
	logs := &bytes.Buffer{}
	p := New(Options{Brokers: []string{"127.0.0.1:1"}, Topic: "events", GroupID: "t", Store: newMemStore(),
		DLQ: &memDLQ{err: errors.New("down")}, Log: slog.New(slog.NewJSONHandler(logs, nil))})
	_ = p.HandleMessage(context.Background(), kafka.Message{Value: []byte(`{bad`)})
	if !strings.Contains(logs.String(), `"error_class":"malformed"`) || !strings.Contains(logs.String(), `"error_code":"invalid_json"`) {
		t.Fatalf("dlq log lacks error fields: %s", logs)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }
