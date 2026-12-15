package lookup

import (
	"sync"
	"time"
)

// breaker is a small per-provider circuit breaker. After threshold
// consecutive failures (errors other than a clean ErrNotFound) the provider
// is skipped for cooldown; then a single probe request is let through. A
// probe that succeeds or cleanly misses closes the breaker again, a failing
// probe reopens it for another cooldown. This keeps a provider that is down
// from costing its full HTTP timeout on every lookup.
type breaker struct {
	threshold int
	cooldown  time.Duration
	now       func() time.Time

	mu        sync.Mutex
	failures  int
	openUntil time.Time
	probing   bool
}

func newBreaker(threshold int, cooldown time.Duration) *breaker {
	return &breaker{threshold: threshold, cooldown: cooldown, now: time.Now}
}

// outcome classifies a provider call for the breaker.
type outcome int

const (
	outcomeOK      outcome = iota // hit or clean miss
	outcomeFailure                // provider error or its own timeout
	outcomeIgnored                // we cancelled the call ourselves; says nothing about the provider
)

// allow reports whether a call may be made now. When it returns true for a
// half-open breaker, the caller holds the single probe slot and must report
// back through record.
func (b *breaker) allow() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failures < b.threshold {
		return true
	}
	if b.now().Before(b.openUntil) || b.probing {
		return false
	}
	b.probing = true
	return true
}

// record reports how an allowed call went. It returns true when this call
// opened (or reopened) the breaker, so the caller can log it once.
func (b *breaker) record(o outcome) (opened bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.probing = false
	switch o {
	case outcomeOK:
		b.failures = 0
	case outcomeFailure:
		b.failures++
		if b.failures >= b.threshold {
			b.openUntil = b.now().Add(b.cooldown)
			return true
		}
	}
	return false
}
