package sites

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// P1-2: what counts against the report and check objectives.
func TestSLOCounters(t *testing.T) {
	m := NewMetrics(prometheus.NewRegistry())
	m.reportEnded(endAllRead, 100, 29*time.Minute)   // met
	m.reportEnded(endPageLimit, 100, 31*time.Minute) // missed: too slow
	m.reportEnded(endTimeLimit, 25, 10*time.Minute)  // missed: stopped at its limit, however short
	m.reportEnded(endStartPage, 500, time.Minute)    // met, counted as a large report
	m.reportEnded(endCancelled, 100, 2*time.Hour)    // not counted
	for labels, want := range map[[2]string]float64{
		{"up_to_100", "met"}: 1, {"up_to_100", "missed"}: 2, {"over_100", "met"}: 1, {"over_100", "missed"}: 0,
	} {
		if got := testutil.ToFloat64(m.reportSLO.WithLabelValues(labels[0], labels[1])); got != want {
			t.Errorf("reports %v = %v, want %v", labels, got, want)
		}
	}

	every := 5 * time.Minute
	m.checkEnded(10*time.Second, every)    // met
	m.checkEnded(every-time.Second, every) // met: the newest result is still younger than two intervals
	m.checkEnded(every, every)             // missed
	m.checkEnded(3*time.Hour, every)       // missed: the checks had stopped
	if met, missed := testutil.ToFloat64(m.checkSLO.WithLabelValues("met")), testutil.ToFloat64(m.checkSLO.WithLabelValues("missed")); met != 2 || missed != 2 {
		t.Errorf("checks met %v, missed %v; want 2 and 2", met, missed)
	}

	var none *Metrics // the runner and monitor work without metrics
	none.reportEnded(endAllRead, 1, time.Second)
	none.checkEnded(time.Second, every)
}
