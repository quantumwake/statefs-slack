package core

import "time"

// Back-off bounds of SPEC §4.2 and §4.3: 1 second to 5 minutes.
const (
	BackoffMin = time.Second
	BackoffMax = 5 * time.Minute
)

// Backoff is a doubling wait between retries, from BackoffMin to
// BackoffMax. A loop calls Next after each failure and Reset after a
// success. The zero value is ready to use.
type Backoff struct{ cur time.Duration }

// Next answers how long to wait now, and doubles the next wait.
func (b *Backoff) Next() time.Duration {
	if b.cur < BackoffMin {
		b.cur = BackoffMin
	}
	d := b.cur
	b.cur *= 2
	if b.cur > BackoffMax {
		b.cur = BackoffMax
	}
	return d
}

// Reset starts again at BackoffMin.
func (b *Backoff) Reset() { b.cur = 0 }
