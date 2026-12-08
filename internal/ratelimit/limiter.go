// Package ratelimit implements the in-memory rate limiters the server puts in
// front of its endpoints. A limiter counts under an arbitrary string key: a
// client's network (see Network) or an email address.
//
// Two shapes:
//
//   - Limiter, a token bucket, for the gateway every request passes. It
//     allows a burst (a person refreshing hard is normal use) and refills at
//     a steady rate.
//   - Window, a sliding window, for sign-in: exactly N events per window, with
//     no burst on top, which is what the sign-in limits promise.
//
// Both keep their keys in a bounded table (table.go). Memory has a ceiling
// whatever the number of distinct keys, and no call does more than a constant
// amount of work under the lock: there is no background sweep, a limiter
// drops a few stale keys on each call instead.
//
// Limits are per process: an app running on several machines allows each
// limit once per machine.
package ratelimit

import (
	"sync"
	"time"
)

// DefaultMaxKeys is how many keys a Limiter remembers when its Policy does
// not say. About 130 to 160 bytes each, key included (a key is stored in at
// most 64 bytes, see storedKey), so a full table takes 6 to 8 MB.
//
// A key is only kept while its bucket is refilling (Burst/Rate, six seconds
// with the default gateway policy), so ordinary traffic stays far below the
// cap; it is reached by a flood of distinct keys, and then the least
// recently used key is forgotten (see table).
const DefaultMaxKeys = 50_000

// Policy describes a rate-limit shape.
type Policy struct {
	// Rate is tokens added per second. e.g. 10 means 10 req/s
	// sustained. Must be > 0.
	Rate float64

	// Burst is the bucket capacity: the max tokens at any moment
	// and the initial state for first-seen keys. Must be >= 1.
	Burst int

	// MaxKeys caps how many keys the limiter remembers at once. Zero
	// means DefaultMaxKeys.
	MaxKeys int
}

// Limiter is a per-key token-bucket rate limiter. Safe for concurrent use.
//
// Token-bucket semantics:
//   - The bucket has a capacity ("burst") and refills at "rate" tokens per
//     second.
//   - Each Allow(key) call deducts 1 token from the matching bucket;
//     first-time keys start at full burst.
//   - Empty bucket: Allow returns (false, retryAfter) where retryAfter is how
//     long until 1 token has refilled.
type Limiter struct {
	policy Policy
	// refill is how long an untouched bucket takes to fill from empty. A key
	// untouched for that long has a full bucket, exactly like a key never
	// seen, so dropping it changes no answer.
	refill time.Duration
	now    func() time.Time

	mu   sync.Mutex
	keys *table[bucket]
}

type bucket struct {
	tokens float64
	last   time.Time
}

// New returns a Limiter that enforces policy.
func New(policy Policy) *Limiter {
	return newLimiter(policy, time.Now)
}

func newLimiter(policy Policy, now func() time.Time) *Limiter {
	max := policy.MaxKeys
	if max <= 0 {
		max = DefaultMaxKeys
	}
	return &Limiter{
		policy: policy,
		refill: time.Duration(float64(policy.Burst) / policy.Rate * float64(time.Second)),
		now:    now,
		keys:   newTable[bucket](max),
	}
}

// Allow consumes 1 token for `key`. Returns:
//   - (true, 0) when the request fits in the bucket
//   - (false, retryAfter) when the bucket is empty; retryAfter is
//     the duration until 1 token has refilled
func (l *Limiter) Allow(key string) (bool, time.Duration) {
	now := l.now()

	l.mu.Lock()
	defer l.mu.Unlock()

	l.prune(now)
	e := l.keys.get(key)
	if e == nil {
		// First seen: bucket starts at full burst, deduct 1.
		l.keys.add(key, bucket{tokens: float64(l.policy.Burst) - 1, last: now})
		return true, 0
	}
	b := &e.val

	// Refill since last access, capped at burst.
	elapsed := now.Sub(b.last).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * l.policy.Rate
	}
	if b.tokens > float64(l.policy.Burst) {
		b.tokens = float64(l.policy.Burst)
	}
	b.last = now

	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}

	// Empty bucket: compute how long until 1 token refills.
	needed := 1 - b.tokens
	wait := time.Duration(needed / l.policy.Rate * float64(time.Second))
	return false, wait
}

// prune drops up to pruneStep keys whose bucket has refilled completely. The
// table is in order of last use, so those keys are at its tail, and the first
// key that is still refilling ends the search.
func (l *Limiter) prune(now time.Time) {
	for range pruneStep {
		e := l.keys.oldest()
		if e == nil || now.Sub(e.val.last) < l.refill {
			return
		}
		l.keys.remove(e)
	}
}

// numKeys returns the current key count. Test helper; not part
// of the public API.
func (l *Limiter) numKeys() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.keys.len()
}
