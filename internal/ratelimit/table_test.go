package ratelimit

import (
	"crypto/sha256"
	"runtime"
	"strings"
	"testing"
	"time"
)

// A full table's memory has a ceiling whatever the keys look like: their
// number is capped, and a long key is kept as a digest. Keys come from
// requests, and a sign-in form takes an address as long as the request body
// allows; 10,000 keys of 4 KB held as they are would be 40 MB.
func TestLongKeysDoNotGrowAFullTable(t *testing.T) {
	const keys, keyBytes = 10_000, 4 << 10
	limiters := map[string]func() func(string){
		"Window": func() func(string) {
			w := NewWindow(3, time.Hour, keys)
			return func(k string) { w.Allow(k) }
		},
		"Limiter": func() func(string) {
			l := New(Policy{Rate: 1, Burst: 10, MaxKeys: keys})
			return func(k string) { l.Allow(k) }
		},
	}
	for name, build := range limiters {
		t.Run(name, func(t *testing.T) {
			buf := []byte(strings.Repeat("a", keyBytes))
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			allow := build()
			for i := range keys {
				// A fresh key each time, as a request would bring.
				copy(buf, []byte{byte(i), byte(i >> 8), byte(i >> 16)})
				allow(string(buf))
			}
			runtime.GC()
			runtime.ReadMemStats(&after)
			runtime.KeepAlive(allow)
			grown := int64(after.HeapAlloc) - int64(before.HeapAlloc)
			if grown > 8<<20 {
				t.Errorf("%d keys of %d bytes hold %.1f MB, want at most 8 MB", keys, keyBytes, float64(grown)/(1<<20))
			}
		})
	}
}

// A long key is counted as itself: kept as a digest, it is still told apart
// from every other key, and a reservation on it is given back.
func TestALongKeyIsCountedAsItself(t *testing.T) {
	w := NewWindow(1, time.Hour, 100)
	long := strings.Repeat("x", 300) + "@example.test"
	other := strings.Repeat("x", 300) + "@example.tesu"
	if ok, _ := w.Allow(long); !ok {
		t.Fatal("first event for a long key refused")
	}
	if ok, _ := w.Allow(long); ok {
		t.Fatal("a long key over its limit was allowed: it was not found again")
	}
	if ok, _ := w.Allow(other); !ok {
		t.Fatal("a long key that differs in its last byte shares a budget")
	}
	third := strings.Repeat("y", 300)
	r, ok, _ := w.Reserve(third)
	if !ok {
		t.Fatal("reserve refused")
	}
	r.Cancel()
	if ok, _ := w.Allow(third); !ok {
		t.Fatal("a cancelled event on a long key was not given back")
	}
}

// A short key never shares a budget with a long one. A long key is kept as
// its SHA-256, which is 32 bytes, short enough to be kept as itself: so the
// digest is stored behind a NUL byte, which no key a limiter counts under
// starts with. Without it, a key spelled as another key's digest would be
// the same entry.
func TestADigestNeverMeetsAShortKey(t *testing.T) {
	long := strings.Repeat("x", 300) + "@example.test"
	sum := sha256.Sum256([]byte(long))
	short := string(sum[:])
	if len(short) > maxKeyBytes {
		t.Fatalf("a digest of %d bytes would be digested again", len(short))
	}
	w := NewWindow(1, time.Hour, 100)
	if ok, _ := w.Allow(long); !ok {
		t.Fatal("first event for the long key refused")
	}
	if ok, _ := w.Allow(short); !ok {
		t.Fatal("the key spelled as the long key's digest shares its budget")
	}
	l := New(Policy{Rate: 1, Burst: 1, MaxKeys: 100})
	if ok, _ := l.Allow(long); !ok {
		t.Fatal("first request for the long key refused")
	}
	if ok, _ := l.Allow(short); !ok {
		t.Fatal("the key spelled as the long key's digest shares its bucket")
	}
}
