package visits

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/pkg/visit"
	"github.com/LumeshC/streamscale/stream-processor/internal/dlq"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/segmentio/kafka-go"
)

func good(path string) visit.Event {
	return visit.Event{Version: 1, ID: uuid.NewString(), Key: strings.Repeat("ab", 16), Time: time.Now(), Type: visit.PageView,
		Host: "shop.example", Path: path, Device: "desktop", Browser: "Firefox"}
}

func encode(e visit.Event) []byte { b, _ := json.Marshal(e); return b }

func TestDecode(t *testing.T) {
	now := time.Now()
	if _, err := decode(encode(good("/")), now); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*visit.Event){
		"version":     func(e *visit.Event) { e.Version = 2 },
		"ID":          func(e *visit.Event) { e.ID = "1" },
		"key":         func(e *visit.Event) { e.Key = "x" },
		"type":        func(e *visit.Event) { e.Type = "other" },
		"action":      func(e *visit.Event) { e.Action = "buy" },
		"no action":   func(e *visit.Event) { e.Type = visit.Action },
		"visitor":     func(e *visit.Event) { e.Visitor = "abcd" },
		"visitor hex": func(e *visit.Event) { e.Visitor = strings.Repeat("z", 32) },
		"future":      func(e *visit.Event) { e.Time = now.Add(time.Hour) },
		"past":        func(e *visit.Event) { e.Time = time.Time{} },
		"path":        func(e *visit.Event) { e.Path = "" },
		"NUL":         func(e *visit.Event) { e.Path = "/a\x00" },
		"long":        func(e *visit.Event) { e.Referrer = strings.Repeat("a", 5000) },
	} {
		e := good("/")
		change(&e)
		if _, err := decode(encode(e), now); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := decode([]byte(`{"secret`), now); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("%v", err)
	}
}

type fake struct {
	queue     []kafka.Message
	committed int
	commitErr int // commits that fail
	down      int // calls of Add that find no database
	added     []visit.Event
	calls     int
	dead      []string
	deadErr   int
	idle      func()
}

func (f *fake) FetchMessage(ctx context.Context) (kafka.Message, error) {
	if len(f.queue) == 0 {
		if f.committed > 0 && f.idle != nil {
			f.idle()
		}
		<-ctx.Done()
		return kafka.Message{}, ctx.Err()
	}
	m := f.queue[0]
	f.queue = f.queue[1:]
	return m, nil
}

func (f *fake) CommitMessages(_ context.Context, m ...kafka.Message) error {
	if f.commitErr > 0 {
		f.commitErr--
		return errors.New("rebalance")
	}
	f.committed += len(m)
	return nil
}

func (f *fake) Ping(context.Context) error { return nil }
func (f *fake) Close() error               { return nil }

func (f *fake) Add(_ context.Context, batch []visit.Event) (map[string]int, error) {
	f.calls++
	if f.down > 0 {
		f.down--
		return nil, &pgconn.PgError{Code: "57P03"}
	}
	for _, e := range batch {
		if e.Path == "/bad" {
			return nil, &pgconn.PgError{Code: "22021"}
		}
	}
	f.added = append(f.added, batch...)
	return map[string]int{stored: len(batch)}, nil
}

func (f *fake) Publish(_ context.Context, b []byte, m dlq.Meta) error {
	if f.deadErr > 0 {
		f.deadErr--
		return errors.New("no broker")
	}
	f.dead = append(f.dead, m.Reason)
	return nil
}

func run(t *testing.T, f *fake) *Metrics {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	f.idle = cancel
	m := NewMetrics(prometheus.NewRegistry())
	c := NewConsumer(f, f, f, m, slog.New(slog.NewTextHandler(io.Discard, nil)))
	c.delay = time.Millisecond
	c.Run(ctx)
	if testutil.ToFloat64(m.waiting) != 0 {
		t.Error("still waiting")
	}
	return m
}

func TestOneBadVisitDoesNotTakeOthersWithIt(t *testing.T) {
	f := &fake{queue: []kafka.Message{{Value: []byte("junk")}}, deadErr: 2, commitErr: 2}
	for _, p := range []string{"/1", "/2", "/bad", "/3", "/4"} {
		f.queue = append(f.queue, kafka.Message{Value: encode(good(p))})
	}
	m := run(t, f)
	if len(f.added) != 4 || f.committed != 6 || len(f.dead) != 2 || f.dead[0] != "invalid_visit" ||
		testutil.ToFloat64(m.visits.WithLabelValues(malformed)) != 1 || testutil.ToFloat64(m.visits.WithLabelValues(failed)) != 1 ||
		testutil.ToFloat64(m.visits.WithLabelValues(stored)) != 4 {
		t.Errorf("stored %d, committed %d, dead %v", len(f.added), f.committed, f.dead)
	}
}

func TestVisitsWaitForTheDatabase(t *testing.T) {
	f := &fake{queue: []kafka.Message{{Value: encode(good("/1"))}, {Value: encode(good("/2"))}}, down: 8}
	run(t, f)
	if len(f.added) != 2 || f.calls != 9 || f.committed != 2 || len(f.dead) != 0 {
		t.Errorf("%+v", f)
	}
}

func TestNothingIsCommittedIfStoppedWhileWaiting(t *testing.T) {
	f := &fake{queue: []kafka.Message{{Value: encode(good("/1"))}}, down: 1 << 30}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	c := NewConsumer(f, f, f, NewMetrics(prometheus.NewRegistry()), slog.New(slog.NewTextHandler(io.Discard, nil)))
	c.delay = time.Millisecond
	c.Run(ctx)
	if f.committed != 0 || len(f.dead) != 0 {
		t.Errorf("committed %d, dead %v", f.committed, f.dead)
	}
}
