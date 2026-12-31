package collect

import (
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestSpikes(t *testing.T) {
	now := time.Now()
	fresh := func(min, max int) *spikes {
		s := newSpikes(min, max)
		s.now = func() time.Time { return now }
		return s
	}
	// send reports how many of n visits were part of a spike; %d in the address is the number of the visit.
	send := func(s *spikes, site string, n int, address string) (flagged int) {
		for i := range n {
			a := address
			if strings.Contains(a, "%d") {
				a = fmt.Sprintf(a, i%250)
			}
			if s.seen(site, netip.MustParseAddr(a)) {
				flagged++
			}
		}
		return flagged
	}

	s := fresh(10, 1000)
	if n := send(s, "a", 9, "192.0.2.1"); n != 0 {
		t.Errorf("few visits: %d flagged", n)
	}
	if n := send(s, "a", 5, "192.0.2.%d"); n != 5 {
		t.Errorf("neighbouring addresses are one network: %d flagged", n)
	}
	if n := send(s, "b", 9, "192.0.2.1"); n != 0 {
		t.Errorf("another website counts for itself: %d flagged", n)
	}
	if n := send(fresh(10, 1000), "a", 15, "2001:db8:1:%d::1"); n != 6 {
		t.Errorf("IPv6 /48: %d flagged", n)
	}

	// Many visits from one network are normal if there are more from others.
	s = fresh(10, 1000)
	send(s, "a", 100, "10.0.%d.1")
	if n := send(s, "a", 50, "192.0.2.1"); n != 0 {
		t.Errorf("a busy website: %d flagged", n)
	}

	// An hour later the count starts again.
	s = fresh(10, 1000)
	send(s, "a", 9, "192.0.2.1")
	now = now.Add(spikeWindow)
	if n := send(s, "a", 9, "192.0.2.1"); n != 0 {
		t.Errorf("the next hour: %d flagged", n)
	}

	// Memory: neither networks nor websites grow without limit.
	s = fresh(10, 100)
	for i := range 10_000 {
		s.seen(fmt.Sprint(i), netip.AddrFrom4([4]byte{10, byte(i >> 8), byte(i), 1}))
	}
	if len(s.sites) > 100 || s.remembered > 100 {
		t.Errorf("%d websites, %d networks remembered", len(s.sites), s.remembered)
	}

	if n := send(fresh(0, 1000), "a", 1000, "192.0.2.1"); n != 0 {
		t.Errorf("switched off: %d flagged", n)
	}
}

func TestSpikeIsMarked(t *testing.T) {
	f := setup(func(o *Options) { o.SpikeVisits = 3 })
	f.post(t, `{}`, "192.0.2.1:1") // refused messages do not count
	for i, want := range []bool{false, false, true, true} {
		if got := f.post(t, msg(nil), "192.0.2.1:1"); got != accepted {
			t.Fatalf("visit %d: %s, although it is only marked", i, got)
		}
		if e := f.events[len(f.events)-1]; e.Spike != want {
			t.Errorf("visit %d: spike %v", i, e.Spike)
		}
	}
	if n := testutil.ToFloat64(f.m.spikes); n != 2 {
		t.Errorf("metric: %v", n)
	}
}
