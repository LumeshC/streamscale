package classify

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestFromStoreTransientNetwork(t *testing.T) {
	err := FromStore(&net.OpError{Op: "dial", Err: errors.New("connection refused")})
	if err.Class != ClassTransient {
		t.Fatalf("got %s", err.Class)
	}
}

func TestFromStorePermanentCheck(t *testing.T) {
	err := FromStore(&pgconn.PgError{Code: "23514", Message: "check"})
	if err.Class != ClassPermanent {
		t.Fatalf("got %s", err.Class)
	}
}

func TestFromStoreUnique(t *testing.T) {
	err := FromStore(&pgconn.PgError{Code: "23505", Message: "unique"})
	if err.Class != ClassPermanent || err.Reason != "unique_violation" {
		t.Fatalf("%+v", err)
	}
}

func TestFromStoreContext(t *testing.T) {
	err := FromStore(context.DeadlineExceeded)
	if err.Class != ClassTransient {
		t.Fatalf("got %s", err.Class)
	}
}

func TestOf(t *testing.T) {
	err := Malformed("bad_json", errors.New("x"))
	got := Of(err)
	if got.Class != ClassMalformed {
		t.Fatalf("%+v", got)
	}
	if Of(errors.New("connection refused")).Class != ClassTransient {
		t.Fatal("unclassified connectivity should be transient")
	}
}

func TestServerSideFailuresAreOutages(t *testing.T) {
	for code, down := range map[string]bool{
		"28P01": true, "28000": true, "3D000": true, "42501": true, "42P01": true, // login, database, permission, table
		"57P01": true, "53100": true, "08006": true,
		"22P02": false, "23514": false, "22001": false, // the event's own data
	} {
		// The pool wraps a refused login in a ConnectError, the store in its own message.
		err := fmt.Errorf("begin tx: %w", FromStore(&pgconn.PgError{Code: code}))
		if StoreDown(err) != down {
			t.Errorf("%s: StoreDown = %v, want %v", code, !down, down)
		}
		if want := map[bool]Class{true: ClassTransient, false: ClassPermanent}[down]; Of(err).Class != want {
			t.Errorf("%s: class %s, want %s", code, Of(err).Class, want)
		}
	}
}
