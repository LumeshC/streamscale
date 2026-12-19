package main

import (
	"log/slog"

	"github.com/LumeshC/streamscale/pkg/obs"
	"github.com/prometheus/client_golang/prometheus"
)

// loops starts the API's background loops (reports, website checks, the extraction sweeper, clean-ups, the
// dead-letter recorder) only in a role that runs them (P1-1, API_ROLE). streamscale_api_background_loops
// counts the loops this process runs, so a serving pod shows 0 and request latency never shares a process
// with probing or report work.
type loops struct {
	run   bool
	log   *slog.Logger
	gauge prometheus.Gauge
	names []string
}

func newLoops(reg prometheus.Registerer, run bool, log *slog.Logger) *loops {
	g := prometheus.NewGauge(prometheus.GaugeOpts{Namespace: obs.Namespace, Name: "api_background_loops",
		Help: "Background loops this analytics-api process runs (API_ROLE): 0 in role serve."})
	reg.MustRegister(g)
	return &loops{run: run, log: log, gauge: g}
}

// start runs f in its own goroutine if this process runs loops; f returns when its context ends.
func (l *loops) start(name string, f func()) {
	if !l.run {
		return
	}
	l.names = append(l.names, name)
	l.gauge.Inc()
	go func() {
		defer l.gauge.Dec()
		f()
	}()
}
