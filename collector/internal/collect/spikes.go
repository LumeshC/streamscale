package collect

import (
	"net/netip"
	"sync"
	"time"
)

const spikeWindow = time.Hour

// spikes recognises websites that get most of their visits from one network: a test, an office, or somebody who
// sends made-up visits (P2-6). It counts in memory, forgets everything after an hour, and tells nobody the network.
type spikes struct {
	min, max int // visits of one network that are many; networks remembered
	now      func() time.Time

	mu         sync.Mutex
	start      time.Time
	sites      map[string]*siteVisits
	remembered int
}

type siteVisits struct {
	total    int
	networks map[netip.Prefix]int
}

func newSpikes(min, max int) *spikes { return &spikes{min: min, max: max, now: time.Now} }

// seen counts a visit and reports whether its network has sent the website many visits within the hour, and at least
// half of all. With too many networks the hour starts early, so a flood cannot use up the memory.
func (s *spikes) seen(site string, a netip.Addr) bool {
	if s.min <= 0 {
		return false
	}
	n := provider(a)
	s.mu.Lock()
	defer s.mu.Unlock()
	if now := s.now(); s.sites == nil || now.Sub(s.start) >= spikeWindow || s.remembered >= s.max {
		s.start, s.sites, s.remembered = now, map[string]*siteVisits{}, 0
	}
	v := s.sites[site]
	if v == nil {
		v = &siteVisits{networks: map[netip.Prefix]int{}}
		s.sites[site] = v
	}
	if v.networks[n] == 0 {
		s.remembered++
	}
	v.total++
	v.networks[n]++
	return v.networks[n] >= s.min && 2*v.networks[n] >= v.total
}

// provider is the network a spike comes from, wider than what the limits apply to: somebody who rents servers
// usually has several addresses side by side.
func provider(a netip.Addr) netip.Prefix {
	bits := 24
	if a.Is6() {
		bits = 48
	}
	p, _ := a.Prefix(bits)
	return p
}
