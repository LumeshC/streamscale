package retention

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/pkg/obs"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

type fake struct {
	events, statuses int64
	before           []time.Time
	begun, closed    int
	locked           bool
	err              error
	onDelete         func()
}

func (f *fake) begin(context.Context) (Session, bool, error) {
	f.begun++
	return f, !f.locked, nil
}
func (f *fake) Close() { f.closed++ }
func (f *fake) take(from *int64, before time.Time, limit int) (int64, error) {
	if f.err != nil {
		return 0, f.err
	}
	if f.onDelete != nil {
		f.onDelete()
	}
	f.before = append(f.before, before)
	n := min(*from, int64(limit))
	*from -= n
	return n, nil
}
func (f *fake) DeleteEvents(_ context.Context, b time.Time, l int) (int64, error) {
	return f.take(&f.events, b, l)
}
func (f *fake) DeleteStatuses(_ context.Context, b time.Time, l int) (int64, error) {
	return f.take(&f.statuses, b, l)
}

func newCleaner(f *fake, days int) (*Cleaner, *prometheus.Registry, *bytes.Buffer) {
	reg, logs := prometheus.NewRegistry(), &bytes.Buffer{}
	c := New(Config{Days: days, BatchSize: 10}, f.begin, reg, slog.New(slog.NewJSONHandler(logs, nil)))
	c.now = func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) }
	return c, reg, logs
}

func TestRunOnceDrainsInBatches(t *testing.T) {
	f := &fake{events: 25, statuses: 12}
	c, reg, logs := newCleaner(f, 2)
	if err := c.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.events != 0 || f.statuses != 0 || f.closed != 1 {
		t.Fatalf("%+v", f)
	}
	for _, b := range f.before {
		if want := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC); !b.Equal(want) {
			t.Fatalf("cutoff %v, want %v for the whole run", b, want)
		}
	}
	if testutil.ToFloat64(c.deleted.WithLabelValues("event")) != 25 ||
		testutil.ToFloat64(c.deleted.WithLabelValues("processing_status")) != 12 ||
		testutil.ToFloat64(c.runs.WithLabelValues("ok")) != 1 {
		t.Fatal("metrics")
	}
	if v := obs.LabelViolations(reg, 10); len(v) != 0 {
		t.Fatalf("label violations: %v", v)
	}
	if !strings.Contains(logs.String(), "event retention finished") {
		t.Fatalf("no summary: %s", logs)
	}
}

func TestOffByDefaultDeletesNothing(t *testing.T) {
	f := &fake{events: 5}
	c, _, _ := newCleaner(f, 0)
	c.Run(context.Background()) // returns at once
	if err := c.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.begun != 0 || f.events != 5 {
		t.Fatalf("%+v", f)
	}
}

func TestSkipsWhenAnotherProcessorHoldsTheLock(t *testing.T) {
	f := &fake{events: 5, locked: true}
	c, _, _ := newCleaner(f, 2)
	if err := c.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.events != 5 || testutil.ToFloat64(c.runs.WithLabelValues("skipped")) != 1 ||
		testutil.ToFloat64(c.runs.WithLabelValues("ok")) != 0 {
		t.Fatalf("%+v", f)
	}
}

func TestFailureIsReportedAndReleasesTheLock(t *testing.T) {
	f := &fake{events: 5, err: errors.New("boom")}
	c, _, logs := newCleaner(f, 2)
	if err := c.RunOnce(context.Background()); err == nil {
		t.Fatal("want error")
	}
	if f.closed != 1 || testutil.ToFloat64(c.runs.WithLabelValues("error")) != 1 || !strings.Contains(logs.String(), "boom") {
		t.Fatalf("%+v %s", f, logs)
	}
}

func TestShutdownStopsBetweenBatchesWithoutError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := &fake{events: 100, onDelete: cancel}
	c, _, _ := newCleaner(f, 2)
	if err := c.RunOnce(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if f.events != 90 || f.closed != 1 || testutil.ToFloat64(c.runs.WithLabelValues("error")) != 0 {
		t.Fatalf("%+v", f)
	}
}
