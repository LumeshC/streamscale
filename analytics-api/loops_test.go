package main

import (
	"log/slog"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestLoopsOnlyInTheirRole(t *testing.T) {
	serve := newLoops(prometheus.NewRegistry(), false, slog.Default())
	ran := make(chan struct{}, 1)
	serve.start("site-checks", func() { ran <- struct{}{} })
	select {
	case <-ran:
		t.Fatal("a serving process started a loop")
	case <-time.After(50 * time.Millisecond):
	}
	if got := testutil.ToFloat64(serve.gauge); got != 0 || len(serve.names) != 0 {
		t.Fatalf("serving process: gauge %v, loops %v", got, serve.names)
	}

	bg := newLoops(prometheus.NewRegistry(), true, slog.Default())
	stop := make(chan struct{})
	for _, n := range []string{"site-reports", "site-checks"} {
		bg.start(n, func() { <-stop })
	}
	if got := testutil.ToFloat64(bg.gauge); got != 2 || len(bg.names) != 2 {
		t.Fatalf("background process: gauge %v, loops %v", got, bg.names)
	}
	close(stop)
	deadline := time.Now().Add(2 * time.Second)
	for testutil.ToFloat64(bg.gauge) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("gauge %v after the loops returned", testutil.ToFloat64(bg.gauge))
		}
		time.Sleep(5 * time.Millisecond)
	}
}
