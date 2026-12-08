package ratelimit

import (
	"sync"
	"time"
)

// Window allows at most max events per key in any span of length window: a
// sliding window. Sign-in uses it, because its limits are promised as "N per
// hour" with no burst on top. Safe for concurrent use.
//
// A key keeps the times of its events inside the window, so a key costs at
// most max of them; and the table holds at most maxKeys keys (see table).
type Window struct {
	max    int
	window time.Duration
	// Event times are kept as offsets from epoch: eight bytes each, and
	// measured on the monotonic clock, so a wall-clock change neither
	// lengthens nor shortens a window.
	epoch time.Time
	now   func() time.Time

	mu   sync.Mutex
	keys *table[events]
}

type events struct {
	at   []time.Duration // the key's events inside the window, oldest first
	last time.Duration   // the key's last call, allowed or not
}

// NewWindow returns a Window that allows max events per key per window and
// remembers at most maxKeys keys.
func NewWindow(max int, window time.Duration, maxKeys int) *Window {
	return newWindow(max, window, maxKeys, time.Now)
}

func newWindow(max int, window time.Duration, maxKeys int, now func() time.Time) *Window {
	return &Window{
		max:    max,
		window: window,
		epoch:  now(),
		now:    now,
		keys:   newTable[events](maxKeys),
	}
}

// Allow records an event for key and returns (true, 0), or returns
// (false, retryAfter) without recording one when key already has max events
// in the window; retryAfter is how long until the oldest of them leaves it.
func (w *Window) Allow(key string) (bool, time.Duration) {
	_, ok, retry := w.Reserve(key)
	return ok, retry
}

// Reserve is Allow that hands back the event it recorded, so that a caller
// that ends up not doing what the event was for can give it back with
// Cancel. The Reservation is nil when the call was refused.
func (w *Window) Reserve(key string) (*Reservation, bool, time.Duration) {
	now := w.now().Sub(w.epoch)

	w.mu.Lock()
	defer w.mu.Unlock()

	w.prune(now)
	e := w.keys.get(key)
	if e == nil {
		e = w.keys.add(key, events{at: make([]time.Duration, 0, w.max)})
	}
	ev := &e.val
	ev.last = now
	cutoff := now - w.window
	kept := ev.at[:0]
	for _, t := range ev.at {
		if t > cutoff {
			kept = append(kept, t)
		}
	}
	ev.at = kept
	if len(kept) >= w.max {
		return nil, false, kept[0] + w.window - now
	}
	ev.at = append(ev.at, now)
	return &Reservation{w: w, key: key, at: now}, true, 0
}

// prune drops up to pruneStep keys whose last call is older than the window:
// all their events have left it, so they are exactly like keys never seen.
// The table is in order of last call, so those keys are at its tail, and the
// first recent key ends the search.
func (w *Window) prune(now time.Duration) {
	for range pruneStep {
		e := w.keys.oldest()
		if e == nil || now-e.val.last < w.window {
			return
		}
		w.keys.remove(e)
	}
}

// Reservation is one event a Window recorded.
type Reservation struct {
	w   *Window
	key string
	at  time.Duration
}

// Cancel gives the event back: the key's budget is what it would have been
// without the call. The key keeps the place in the table the call gave it, as
// the most recently used. Calling it again does nothing, and so does calling
// it after the key has been forgotten or the event has left the window. Safe
// on a nil Reservation.
func (r *Reservation) Cancel() {
	if r == nil || r.w == nil {
		return
	}
	w := r.w
	r.w = nil
	w.mu.Lock()
	defer w.mu.Unlock()
	// A plain lookup: giving an event back is not a use of the key, so it
	// does not move the key in the table's order.
	e := w.keys.peek(r.key)
	if e == nil {
		return
	}
	at := e.val.at
	for i := len(at) - 1; i >= 0; i-- {
		if at[i] == r.at {
			e.val.at = append(at[:i], at[i+1:]...)
			return
		}
	}
}

// numKeys returns the current key count. Test helper; not part of the
// public API.
func (w *Window) numKeys() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.keys.len()
}
