package core

import (
	"sync"
	"time"
)

// Limiter is a token bucket for each key: n tokens a period, at most n at
// once. The gateway limits the changes that one organization makes with
// it, and the calls that all requests together make to the directory
// (SPEC-0002 §10). It is safe for concurrent use.
type Limiter struct {
	clock Clock
	n     float64
	every time.Duration // the time one token takes to come back

	mu      sync.Mutex
	buckets map[string]*bucket
}

type bucket struct {
	tokens float64
	at     time.Time
}

// maxBuckets bounds the keys a Limiter remembers. A full bucket is the
// same as no bucket, so the full ones are forgotten first.
const maxBuckets = 10_000

// NewLimiter builds a Limiter of n tokens a period (n > 0, per > 0).
func NewLimiter(n int, per time.Duration, clock Clock) *Limiter {
	return &Limiter{clock: clock, n: float64(n), every: per / time.Duration(n), buckets: map[string]*bucket{}}
}

// Allow takes a token from key's bucket. It answers true when there was
// one; otherwise false and how long until there is.
func (l *Limiter) Allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock.Now()
	b, ok := l.buckets[key]
	if !ok {
		l.forgetFull(now)
		b = &bucket{tokens: l.n, at: now}
		l.buckets[key] = b
	}
	b.tokens = min(l.n, b.tokens+float64(now.Sub(b.at))/float64(l.every))
	b.at = now
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	return false, time.Duration((1 - b.tokens) * float64(l.every))
}

// forgetFull drops the buckets that are full again, when there are too
// many; and every bucket, when none is full. Forgetting a bucket that is
// not full only gives its key a fresh one.
func (l *Limiter) forgetFull(now time.Time) {
	if len(l.buckets) < maxBuckets {
		return
	}
	for k, b := range l.buckets {
		if b.tokens+float64(now.Sub(b.at))/float64(l.every) >= l.n {
			delete(l.buckets, k)
		}
	}
	if len(l.buckets) >= maxBuckets {
		clear(l.buckets)
	}
}
