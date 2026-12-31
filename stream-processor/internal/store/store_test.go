package store

import (
	"testing"
	"time"

	"github.com/LumeshC/streamscale/pkg/event"
)

func TestInsertSQLShape(t *testing.T) {
	e := event.Event{
		EventID:   "11111111-1111-4111-8111-111111111111",
		EventType: event.TypeLogin,
		UserID:    "22222222-2222-4222-8222-222222222222",
		Timestamp: time.Now().UTC(),
		Region:    "us-east-1",
		Metadata:  map[string]string{"k": "v"},
	}
	if err := e.Validate(); err != nil {
		t.Fatal(err)
	}
}
