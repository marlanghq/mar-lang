package ratelimit

import "crypto/sha256"

// table is the store under every limiter in this package: a map from key to
// entry, with a hard cap on how many keys it holds and on the size of each
// (see storedKey), so the memory a limiter uses has a ceiling however many
// distinct keys arrive and however long they are.
//
// Entries also sit on a list in the order they were last used. When the table
// is full, adding a key drops the least recently used one, the entry at the
// tail, in constant time whatever the size. The same order lets a limiter
// drop stale entries by looking at the tail only (see pruneStep), so no call
// ever walks the whole map.
//
// Forgetting a key gives it a fresh budget on its next request: that is the
// price of a bounded table, and least-recently-used puts it on the keys that
// have been quiet the longest. A client being refused right now sits at the
// head. For a key to be forgotten while it still has events that count,
// someone has to send requests under as many other keys as the table holds,
// and each of those pays its own way through the limits; docs/auth.md 8.4
// says what that buys against a sign-in address.
//
// Not safe for concurrent use: each limiter holds its own mutex around it.
type table[V any] struct {
	max        int
	items      map[string]*entry[V]
	head, tail *entry[V] // head is the most recently used
}

type entry[V any] struct {
	key        string
	prev, next *entry[V]
	val        V
}

// pruneStep is how many stale entries a limiter drops, at most, on each call.
// Every call adds at most one key, so dropping up to two keeps stale entries
// from piling up under steady traffic, while the work done under the lock
// stays constant.
const pruneStep = 2

func newTable[V any](max int) *table[V] {
	if max < 1 {
		max = 1
	}
	return &table[V]{max: max, items: make(map[string]*entry[V])}
}

// maxKeyBytes is the longest key a table stores as it is. A key is a client
// network, at most "ffff:ffff:ffff:ffff::/64", or an email address, which is
// usually shorter than this too.
const maxKeyBytes = 64

// storedKey is what the table keeps for key: the key itself, or, for a key
// longer than maxKeyBytes, a NUL byte and the key's SHA-256. Keys come from
// requests (an address typed into a sign-in form, a forwarded client
// address), and a cap on their number alone would leave a full table's
// memory to whoever sends the longest ones: 10,000 keys of 16 KB are 160 MB.
// Stored this way, a key takes at most 64 bytes. No key a limiter counts
// under starts with a NUL byte, so a digest never meets a short key.
func storedKey(key string) string {
	if len(key) <= maxKeyBytes {
		return key
	}
	sum := sha256.Sum256([]byte(key))
	return "\x00" + string(sum[:])
}

// get returns key's entry, or nil, and marks it the most recently used.
func (t *table[V]) get(key string) *entry[V] {
	e := t.items[storedKey(key)]
	if e != nil && e != t.head {
		t.unlink(e)
		t.pushFront(e)
	}
	return e
}

// add stores a key the table does not hold as the most recently used,
// dropping the least recently used key first when the table is full.
func (t *table[V]) add(key string, v V) *entry[V] {
	if len(t.items) >= t.max {
		t.remove(t.tail)
	}
	e := &entry[V]{key: storedKey(key), val: v}
	t.items[e.key] = e
	t.pushFront(e)
	return e
}

// peek returns key's entry, or nil, without changing the order.
func (t *table[V]) peek(key string) *entry[V] { return t.items[storedKey(key)] }

// remove drops e from the table.
func (t *table[V]) remove(e *entry[V]) {
	t.unlink(e)
	delete(t.items, e.key)
}

// oldest returns the least recently used entry, or nil when the table is
// empty.
func (t *table[V]) oldest() *entry[V] { return t.tail }

func (t *table[V]) len() int { return len(t.items) }

func (t *table[V]) pushFront(e *entry[V]) {
	e.prev = nil
	e.next = t.head
	if t.head != nil {
		t.head.prev = e
	}
	t.head = e
	if t.tail == nil {
		t.tail = e
	}
}

func (t *table[V]) unlink(e *entry[V]) {
	if e.prev != nil {
		e.prev.next = e.next
	} else {
		t.head = e.next
	}
	if e.next != nil {
		e.next.prev = e.prev
	} else {
		t.tail = e.prev
	}
	e.prev, e.next = nil, nil
}
