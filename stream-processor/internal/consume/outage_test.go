package consume

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/LumeshC/streamscale/pkg/event"
	"github.com/LumeshC/streamscale/stream-processor/internal/classify"
	"github.com/LumeshC/streamscale/stream-processor/internal/store"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/segmentio/kafka-go"
)

type pingStore struct {
	*memStore
	pingErr error
}

func (p *pingStore) Ping(context.Context) error { return p.pingErr }

func outageProc(st EventStore, d *memDLQ) *Processor {
	p := testProc(st, d)
	p.outageDelay = time.Millisecond
	return p
}

const testID = "11111111-1111-4111-8111-111111111111"

func TestDatabaseOutageWaitsInsteadOfDLQ(t *testing.T) {
	for name, fail := range map[string]error{
		"shutting down": &pgconn.PgError{Code: "57P01"},
		"disk full":     &pgconn.PgError{Code: "53100"},
		"timeout":       context.DeadlineExceeded,
		"read only":     &pgconn.PgError{Code: "25006"},
		"bad password":  &pgconn.PgError{Code: "28P01"},
		"no database":   &pgconn.PgError{Code: "3D000"},
		"no permission": &pgconn.PgError{Code: "42501"},
	} {
		st := &pingStore{memStore: newMemStore()}
		p := outageProc(st, &memDLQ{})
		st.processFn = func(e event.Event) (store.ProcessOutcome, error) {
			if st.calls < 25 { // far more than the 3 attempts that used to end in the DLQ
				if st.calls == 20 && testutil.ToFloat64(p.metrics.storeWaiting) != 1 {
					t.Errorf("%s: waiting gauge not set", name)
				}
				return "", classify.FromStore(fail)
			}
			st.events[e.EventID] = e
			return store.OutcomeInserted, nil
		}
		if err := p.HandleMessage(context.Background(), kafka.Message{Offset: 1, Value: validPayload(testID)}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if d := p.dlq.(*memDLQ); d.calls != 0 || st.count() != 1 || testutil.ToFloat64(p.metrics.storeWaiting) != 0 {
			t.Fatalf("%s: dlq=%d stored=%d", name, d.calls, st.count())
		}
	}
}

func TestUnknownFailureWithWorkingDatabaseStillEndsInDLQ(t *testing.T) {
	st := &pingStore{memStore: newMemStore()}
	st.processFn = func(event.Event) (store.ProcessOutcome, error) { return "", errors.New("odd failure") }
	d := &memDLQ{}
	if err := outageProc(st, d).HandleMessage(context.Background(), kafka.Message{Value: validPayload(testID)}); err != nil {
		t.Fatal(err)
	}
	if d.calls != 1 || d.msgs[0].Attempts != 9 {
		t.Fatalf("dlq %+v", d.msgs)
	}
}

func TestUnencodableEventIsPermanent(t *testing.T) {
	err := classify.FromStore(errors.New(`insert event: failed to encode args[0]: unable to encode "x" into binary format for uuid`))
	if err.Class != classify.ClassPermanent {
		t.Fatalf("%+v", err)
	}
}

func TestShutdownDuringOutageDoesNotCommitOrDLQ(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	st := &pingStore{memStore: newMemStore(), pingErr: errors.New("down")}
	st.processFn = func(event.Event) (store.ProcessOutcome, error) {
		if st.calls > 10 {
			cancel()
		}
		return "", classify.FromStore(&pgconn.PgError{Code: "57P03"})
	}
	d := &memDLQ{}
	if err := outageProc(st, d).HandleMessage(ctx, kafka.Message{Value: validPayload(testID)}); !errors.Is(err, context.Canceled) {
		t.Fatalf("want canceled, got %v", err)
	}
	if d.calls != 0 {
		t.Fatal("event went to the DLQ")
	}
}
