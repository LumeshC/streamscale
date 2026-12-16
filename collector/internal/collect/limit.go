package collect

import (
	"sync"
	"time"
)

// limiter allows each key a number of requests per second. It remembers a limited number of keys:
// if there are more, the rest share one allowance, so a flood cannot use up the memory.
type limiter[K comparable] struct {
	rps, burst float64
	max        int
	now        func() time.Time

	mu    sync.Mutex
	m     map[K]*bucket
	rest  bucket
	swept time.Time
}

type bucket struct {
	tokens float64
	at     time.Time
}

func newLimiter[K comparable](rps, burst, max int) *limiter[K] {
	return &limiter[K]{rps: float64(rps), burst: float64(burst), max: max, now: time.Now, m: map[K]*bucket{}}
}

func (l *limiter[K]) allow(k K) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	// A bucket that is full again is the same as no bucket.
	if now.Sub(l.swept) >= 10*time.Second || len(l.m) >= l.max && now.Sub(l.swept) >= time.Second {
		l.swept = now
		for key, b := range l.m {
			if now.Sub(b.at).Seconds()*l.rps+b.tokens >= l.burst {
				delete(l.m, key)
			}
		}
	}
	b := l.m[k]
	if b == nil {
		b = &l.rest
		if len(l.m) < l.max {
			b = &bucket{}
			l.m[k] = b
		}
	}
	if b.at.IsZero() {
		b.tokens = l.burst
	} else {
		b.tokens = min(l.burst, b.tokens+now.Sub(b.at).Seconds()*l.rps)
	}
	b.at = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
