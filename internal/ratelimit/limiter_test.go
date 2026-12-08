package ratelimit

import (
	"fmt"
	"testing"
	"time"
)

// TestAllow_FirstHitGetsThrough: first Allow() on a fresh key
// always succeeds (bucket starts at full burst).
func TestAllow_FirstHitGetsThrough(t *testing.T) {
	l := New(Policy{Rate: 10, Burst: 5})

	ok, retry := l.Allow("ip-1")
	if !ok {
		t.Errorf("first hit should pass; got reject (retry=%v)", retry)
	}
}

// TestAllow_BurstThenReject: Burst hits in a row all pass, the
// (Burst+1)th rejects with a positive retry duration.
func TestAllow_BurstThenReject(t *testing.T) {
	l := New(Policy{Rate: 1, Burst: 3}) // 1 token/sec, 3 burst

	for i := 0; i < 3; i++ {
		if ok, _ := l.Allow("ip"); !ok {
			t.Fatalf("hit %d should pass within burst; got reject", i+1)
		}
	}
	ok, retry := l.Allow("ip")
	if ok {
		t.Errorf("hit 4 should reject (over burst)")
	}
	if retry <= 0 || retry > time.Second*2 {
		t.Errorf("retryAfter should be ~1s; got %v", retry)
	}
}

// TestAllow_KeysAreIsolated: one IP exhausting its bucket
// doesn't affect another IP's bucket.
func TestAllow_KeysAreIsolated(t *testing.T) {
	l := New(Policy{Rate: 1, Burst: 2})

	l.Allow("ip-A")
	l.Allow("ip-A")
	if ok, _ := l.Allow("ip-A"); ok {
		t.Fatal("ip-A should be exhausted")
	}
	if ok, _ := l.Allow("ip-B"); !ok {
		t.Errorf("ip-B should be fresh (separate bucket)")
	}
}

// TestAllow_RefillsOverTime: after the bucket is empty, waiting
// long enough should let new requests through. Uses a fast rate
// (1000/s) so the test runs in millis, not seconds.
func TestAllow_RefillsOverTime(t *testing.T) {
	l := New(Policy{Rate: 1000, Burst: 2})

	// Drain the bucket.
	l.Allow("ip")
	l.Allow("ip")
	if ok, _ := l.Allow("ip"); ok {
		t.Fatal("should reject immediately after drain")
	}
	// Wait for ~2 tokens to refill (2ms at 1000/s).
	time.Sleep(5 * time.Millisecond)
	if ok, _ := l.Allow("ip"); !ok {
		t.Errorf("should pass after refill window")
	}
}

// TestAllow_RetryAfterIsAccurate: the duration returned when
// rejecting matches roughly the time until 1 token refills.
func TestAllow_RetryAfterIsAccurate(t *testing.T) {
	l := New(Policy{Rate: 2, Burst: 1}) // 2/s, burst 1

	l.Allow("ip") // consume the only token
	ok, retry := l.Allow("ip")
	if ok {
		t.Fatal("second hit should reject")
	}
	// 1 token at 2/s refills in 0.5s. Allow some slack for time
	// elapsed during the call.
	want := 500 * time.Millisecond
	if retry < want-100*time.Millisecond || retry > want+100*time.Millisecond {
		t.Errorf("retryAfter: got %v, want ~%v", retry, want)
	}
}

// A key whose bucket has refilled completely is dropped on a later call:
// it is indistinguishable from a key never seen, so keeping it is memory spent
// on nothing.
func TestARefilledKeyIsForgotten(t *testing.T) {
	clock := newFakeClock()
	l := newLimiter(Policy{Rate: 1, Burst: 5}, clock.now) // refills in 5 s
	l.Allow("idle-1")
	l.Allow("idle-2")
	if n := l.numKeys(); n != 2 {
		t.Fatalf("expected 2 keys after Allow; got %d", n)
	}
	clock.advance(5 * time.Second)
	l.Allow("fresh")
	if n := l.numKeys(); n != 1 {
		t.Errorf("the two refilled keys should be gone; %d keys left", n)
	}
}

// A key still refilling stays, whatever else happens: dropping it would hand
// it a full bucket early.
func TestARefillingKeyIsKept(t *testing.T) {
	clock := newFakeClock()
	l := newLimiter(Policy{Rate: 1, Burst: 5}, clock.now)
	for range 5 {
		l.Allow("busy")
	}
	clock.advance(4 * time.Second)
	for i := range 10 {
		l.Allow(fmt.Sprintf("other-%d", i))
	}
	// 4 tokens refilled: four more pass, the fifth does not.
	for i := range 4 {
		if ok, _ := l.Allow("busy"); !ok {
			t.Fatalf("hit %d after 4 s should pass", i+1)
		}
	}
	if ok, _ := l.Allow("busy"); ok {
		t.Error("the bucket was forgotten and handed out a full burst")
	}
}

// However many distinct keys arrive, the limiter holds at most MaxKeys of
// them. Without a cap, a client that holds a large IPv6 block and sends each
// request from another /64 of it (a /32 holds 2^32 of them) grows the map by
// one key per request until the machine runs out of memory.
func TestTheLimiterHoldsAtMostMaxKeys(t *testing.T) {
	l := New(Policy{Rate: 1, Burst: 60, MaxKeys: 1000})
	for i := range 100_000 {
		l.Allow(fmt.Sprintf("2001:db8:%x::/64", i))
	}
	if n := l.numKeys(); n != 1000 {
		t.Errorf("%d keys held, want the cap, 1000", n)
	}
}

// With the default policy the cap is DefaultMaxKeys.
func TestTheDefaultCap(t *testing.T) {
	l := New(Policy{Rate: 10, Burst: 60})
	for i := range DefaultMaxKeys + 5000 {
		l.Allow(fmt.Sprintf("k%d", i))
	}
	if n := l.numKeys(); n != DefaultMaxKeys {
		t.Errorf("%d keys held, want %d", n, DefaultMaxKeys)
	}
}

// A full table forgets the key used least recently, never the one being
// limited right now.
func TestAFullTableForgetsTheLeastRecentlyUsedKey(t *testing.T) {
	l := New(Policy{Rate: 0.001, Burst: 1, MaxKeys: 3})
	l.Allow("a")
	l.Allow("b")
	l.Allow("c")
	if ok, _ := l.Allow("a"); ok { // a is now the most recently used
		t.Fatal("a should be limited")
	}
	l.Allow("d") // the table is full: b goes
	if ok, _ := l.Allow("a"); ok {
		t.Error("a was forgotten, though it was used after b")
	}
	if ok, _ := l.Allow("b"); !ok {
		t.Error("b should have been forgotten and start over")
	}
}

type fakeClock struct{ t time.Time }

func newFakeClock() *fakeClock { return &fakeClock{t: time.Unix(1_700_000_000, 0)} }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }
