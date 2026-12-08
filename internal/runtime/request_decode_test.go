package runtime

import (
	goruntime "runtime"
	"strings"
	"testing"
)

// padBody is a request whose declared field is a short name and whose
// undeclared `pad` is about size bytes of small objects.
func padBody(size int) string {
	var b strings.Builder
	b.WriteString(`{"name":"x","pad":[`)
	for i := 0; b.Len() < size; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"a":1}`)
	}
	b.WriteString(`]}`)
	return b.String()
}

// A request carries whatever its sender chose. Built in full twice, as an
// encoding/json tree and as Mar values, and only then dropped by the check,
// what its type does not declare makes one anonymous 1 MiB request hold
// 100 MB, and twenty at once 1.18 GB. Read against the declared type, the
// undeclared part is read to check it is JSON and never built.
func TestARequestsUndeclaredMembersAreNotBuilt(t *testing.T) {
	name := WireShape{Kind: WireString}
	record := WireShape{Kind: WireRecord, Fields: []WireField{{Name: "name", Shape: name}}}
	for _, svc := range []VService{
		{Verb: "POST", Path: "/echo", InputShape: &record},
		{Verb: "POST", Path: "/ping", InputShape: &WireShape{Kind: WireUnit}},
	} {
		body := padBody(1 << 20)
		var before, after goruntime.MemStats
		goruntime.GC()
		goruntime.ReadMemStats(&before)
		input, err := assembleServiceInput(svc, svc.Path, "", body)
		goruntime.ReadMemStats(&after)
		if err != nil {
			t.Fatalf("%s: %v", svc.Path, err)
		}
		if err := CheckWire(EmptyBodyAsRecord(input, *svc.InputShape), *svc.InputShape); err != nil {
			t.Fatalf("%s: the request was refused: %v", svc.Path, err)
		}
		if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 4<<20 {
			t.Errorf("%s: decoding a 1 MiB request allocated %.1f MB; what the type does not declare should not be built",
				svc.Path, float64(alloc)/1e6)
		}
		goruntime.KeepAlive(input)
	}
}

// The `q` of a GET is read the same way.
func TestAGetQueryIsReadAgainstTheDeclaredType(t *testing.T) {
	svc := VService{Verb: "GET", Path: "/ping", InputShape: &WireShape{Kind: WireUnit}}
	q := "q=" + strings.ReplaceAll(padBody(32<<10), `"`, "%22")
	var before, after goruntime.MemStats
	goruntime.GC()
	goruntime.ReadMemStats(&before)
	if _, err := assembleServiceInput(svc, svc.Path, q, ""); err != nil {
		t.Fatal(err)
	}
	goruntime.ReadMemStats(&after)
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 1<<20 {
		t.Errorf("decoding a 32 KiB q allocated %.1f MB", float64(alloc)/1e6)
	}
}
