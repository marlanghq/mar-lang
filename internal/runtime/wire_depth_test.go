package runtime

import (
	goruntime "runtime"
	"testing"
)

// `type Comment = Comment String (List Comment)`: a request type that nests
// itself, the shape of a comment thread or a menu.
func commentShape() WireShape {
	ref := WireShape{Kind: WireRef, Name: "Comment"}
	return WireShape{
		Kind: WireCtor,
		Name: "Comment",
		Tags: []string{"Comment"},
		Args: [][]WireShape{{{Kind: WireString}, {Kind: WireList, Elem: &ref}}},
	}
}

// commentThread nests depth comments, each the only reply of the one above,
// with body as the innermost comment's text.
func commentThread(depth int, body Value) Value {
	v := VCtor{Tag: "Comment", Args: []Value{body, VList{}}}
	for i := 1; i < depth; i++ {
		v = VCtor{Tag: "Comment", Args: []Value{VString{V: "re"}, VList{Elements: []Value{v}}}}
	}
	return v
}

// The error names the position the way the sender writes it, however deep.
func TestWireNamesADeepPosition(t *testing.T) {
	err := CheckWire(commentThread(3, VInt{V: 7}), commentShape())
	want := "`.Comment[1][0].Comment[1][0].Comment[0]` should be a string, got a whole number"
	if err == nil || err.Error() != want {
		t.Fatalf("CheckWire = %v\nwant %s", err, want)
	}
}

// Checking a request that fits allocates a bounded amount per level. A
// position rendered at every level, fits or not, keeps a string as long as
// the depth so far alive in each level down the recursion: a 139 KB thread
// takes a server from 25 MB to 332 MB. Rendered only for an error, a level
// costs a few small nodes.
func TestWireCheckingADeepRequestIsLinearInItsDepth(t *testing.T) {
	const depth = 4000
	v := commentThread(depth, VString{V: "hi"})
	s := commentShape()
	var before, after goruntime.MemStats
	goruntime.GC()
	goruntime.ReadMemStats(&before)
	if err := CheckWire(v, s); err != nil {
		t.Fatalf("a well-formed thread was refused: %v", err)
	}
	goruntime.ReadMemStats(&after)
	perLevel := (after.TotalAlloc - before.TotalAlloc) / depth
	if perLevel > 2048 {
		t.Errorf("checking allocated %d bytes per level of nesting; a level should cost a few small nodes", perLevel)
	}
}
