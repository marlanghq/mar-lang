package ratelimit

import (
	"fmt"
	"testing"
	"time"
)

func TestWindowAllowsUpToMax(t *testing.T) {
	w := NewWindow(3, time.Hour, 100)
	for i := 1; i <= 3; i++ {
		if ok, _ := w.Allow("alice"); !ok {
			t.Fatalf("attempt %d: expected allow, got block", i)
		}
	}
	if ok, _ := w.Allow("alice"); ok {
		t.Fatalf("4th attempt: expected block, got allow")
	}
}

func TestWindowIsKeyIsolated(t *testing.T) {
	w := NewWindow(2, time.Hour, 100)
	for range 2 {
		_, _ = w.Allow("alice")
	}
	if ok, _ := w.Allow("alice"); ok {
		t.Fatalf("alice exhausted; should block")
	}
	// Different key has its own budget.
	if ok, _ := w.Allow("bob"); !ok {
		t.Fatalf("bob is fresh; should allow")
	}
}

func TestWindowRetryAfterIsPositive(t *testing.T) {
	w := NewWindow(1, time.Hour, 100)
	_, _ = w.Allow("alice")
	ok, retry := w.Allow("alice")
	if ok {
		t.Fatalf("expected block on second hit")
	}
	if retry <= 0 {
		t.Fatalf("expected positive retryAfter, got %v", retry)
	}
	if retry > time.Hour {
		t.Fatalf("retryAfter %v exceeds window", retry)
	}
}

func TestWindowSlides(t *testing.T) {
	// 2 hits per window. The first hit leaves the window once it has passed,
	// freeing budget for a third attempt; the second has not left yet.
	clock := newFakeClock()
	w := newWindow(2, time.Minute, 100, clock.now)
	w.Allow("alice")
	clock.advance(30 * time.Second)
	w.Allow("alice")
	if ok, retry := w.Allow("alice"); ok || retry != 30*time.Second {
		t.Fatalf("hit 3 inside the window: got (%v, %v), want (false, 30s)", ok, retry)
	}
	clock.advance(30 * time.Second)
	if ok, _ := w.Allow("alice"); !ok {
		t.Fatalf("hit 4 should pass once the first hit has left the window")
	}
	if ok, _ := w.Allow("alice"); ok {
		t.Fatalf("hit 5: the second and fourth hits are both inside the window")
	}
}

// A cancelled reservation gives its event back: sign-in charges an address
// for a code only once the code is on its way.
func TestACancelledReservationIsNotCounted(t *testing.T) {
	w := NewWindow(3, time.Hour, 100)
	for range 10 {
		r, ok, _ := w.Reserve("victim@x.test")
		if !ok {
			t.Fatal("a budget whose every event was given back should never run out")
		}
		r.Cancel()
	}
	for i := range 3 {
		if ok, _ := w.Allow("victim@x.test"); !ok {
			t.Fatalf("event %d of 3 refused", i+1)
		}
	}
	if ok, _ := w.Allow("victim@x.test"); ok {
		t.Fatal("a fourth event passed")
	}
}

// Cancel is safe to call twice, and on the refused call's nil Reservation.
func TestCancelGivesBackOneEventOnce(t *testing.T) {
	w := NewWindow(2, time.Hour, 100)
	w.Allow("k")
	r, _, _ := w.Reserve("k")
	r.Cancel()
	r.Cancel()
	if _, ok, _ := w.Reserve("k"); !ok {
		t.Fatal("the cancelled event should have freed a slot")
	}
	refused, ok, _ := w.Reserve("k")
	if ok {
		t.Fatal("the second Cancel gave back an event that was not its own")
	}
	refused.Cancel() // nil: no-op
}

// Cancel gives back the event its own call recorded, and no other: not one
// recorded after it, and nothing once its event has left the window.
func TestCancelGivesBackItsOwnEvent(t *testing.T) {
	t.Run("an event recorded after it stays", func(t *testing.T) {
		clock := newFakeClock()
		w := newWindow(2, time.Hour, 100, clock.now)
		first, _, _ := w.Reserve("k") // at 0
		clock.advance(30 * time.Minute)
		w.Allow("k") // at 30m
		first.Cancel()
		w.Allow("k") // at 30m: the window holds 30m and 30m
		// The oldest event left is the one at 30m, so the key is refused
		// for a full hour. Had Cancel taken the 30m event, the one at 0
		// would be left, and the key would be free again in 30 minutes.
		if ok, retry := w.Allow("k"); ok || retry != time.Hour {
			t.Fatalf("got (%v, %v), want (false, 1h): Cancel gave back an event that was not its own", ok, retry)
		}
	})
	t.Run("nothing once its event has left the window", func(t *testing.T) {
		clock := newFakeClock()
		w := newWindow(1, time.Hour, 100, clock.now)
		old, _, _ := w.Reserve("k")
		clock.advance(time.Hour)
		if ok, _ := w.Allow("k"); !ok {
			t.Fatal("the event from an hour ago should have left the window")
		}
		old.Cancel()
		if ok, _ := w.Allow("k"); ok {
			t.Fatal("cancelling an event that left the window gave back the current one")
		}
	})
}

// A key whose last call left the window is dropped on a later call, and
// however many distinct keys arrive the table holds at most maxKeys.
func TestTheWindowStaysBounded(t *testing.T) {
	clock := newFakeClock()
	w := newWindow(3, time.Hour, 1000, clock.now)
	for i := range 100_000 {
		w.Allow(fmt.Sprintf("user%d@x.test", i))
	}
	if n := w.numKeys(); n != 1000 {
		t.Fatalf("%d keys held, want the cap, 1000", n)
	}
	clock.advance(time.Hour)
	for i := range 600 {
		w.Allow(fmt.Sprintf("later%d@x.test", i))
	}
	// Each of the 600 calls added one key and dropped two stale ones.
	if n := w.numKeys(); n != 600 {
		t.Errorf("%d keys held after an hour, want only the 600 recent ones", n)
	}
}

// A key being refused right now is the most recently used: a flood of other
// keys forgets the quiet ones first.
func TestAFullWindowForgetsTheQuietKey(t *testing.T) {
	w := NewWindow(1, time.Hour, 2)
	w.Allow("limited")
	w.Allow("quiet")
	w.Allow("limited") // refused, and now the most recent
	w.Allow("new")     // full: "quiet" goes
	if ok, _ := w.Allow("limited"); ok {
		t.Error("the limited key was forgotten instead of the quiet one")
	}
}
