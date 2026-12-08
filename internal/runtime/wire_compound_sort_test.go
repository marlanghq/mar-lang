package runtime

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// A Set or a Dict on the wire is sorted once, whatever its items are. Built an
// item at a time, every item sent in descending order shifts all the ones
// before it, so a request is quadratic in its own size: a public request of
// 880 KB held a CPU for 1.8 s, before any route or role was checked.
//
// The time is measured against flat items of the same count, decoded the same
// way, so the load on the machine cancels out. Sorted once, a list key costs a
// few times an integer key; built an item at a time, it costs dozens of times.
func TestACompoundSetOrDictIsBuiltInOneSort(t *testing.T) {
	const n = 100_000
	docs := func(item func(i int) string, marker string) string {
		var b strings.Builder
		b.WriteString(`{"` + marker + `":[`)
		for i := n; i > 0; i-- {
			if i < n {
				b.WriteByte(',')
			}
			b.WriteString(item(i))
		}
		b.WriteString(`]}`)
		return b.String()
	}
	best := func(doc string) (time.Duration, Value) {
		var fastest time.Duration
		var last Value
		for range 3 {
			start := time.Now()
			v, err := decodeJSON(doc)
			took := time.Since(start)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if fastest == 0 || took < fastest {
				fastest = took
			}
			last = v
		}
		return fastest, last
	}
	for _, c := range []struct {
		name           string
		flat, compound string
	}{
		{"Set",
			docs(func(i int) string { return fmt.Sprint(i) }, "__set"),
			docs(func(i int) string { return fmt.Sprintf("[%d]", i) }, "__set")},
		{"Dict",
			docs(func(i int) string { return fmt.Sprintf("[%d,0]", i) }, "__dict"),
			docs(func(i int) string { return fmt.Sprintf("[[%d],0]", i) }, "__dict")},
	} {
		flat, _ := best(c.flat)
		compound, v := best(c.compound)
		if compound > 8*flat {
			t.Errorf("%s: %d list keys in descending order took %v, against %v for %d Int keys; they are not sorted once",
				c.name, n, compound, flat, n)
		}
		var first, last Value
		switch x := v.(type) {
		case VSet:
			if len(x.Items) != n {
				t.Fatalf("%s: %d items, want %d", c.name, len(x.Items), n)
			}
			first, last = x.Items[0], x.Items[n-1]
		case VDict:
			if len(x.Pairs) != n {
				t.Fatalf("%s: %d pairs, want %d", c.name, len(x.Pairs), n)
			}
			first, last = x.Pairs[0].Key, x.Pairs[n-1].Key
		}
		if !equalValues(first, VList{Elements: []Value{VInt{V: 1}}}) ||
			!equalValues(last, VList{Elements: []Value{VInt{V: n}}}) {
			t.Errorf("%s: not in ascending order: first %v, last %v", c.name, first, last)
		}
		t.Logf("%s: flat %v, compound %v", c.name, flat, compound)
	}
}
