package runtime

import (
	"testing"

	"mar/internal/parser"
	"mar/internal/typecheck"
)

// A tight arithmetic loop: 20,000 calls of a two-argument function through
// List.foldl. foldl hands the step the element first and the accumulator
// second, as Elm's does, so the sum is of 2x - 1 for x in 1..20000, which is
// 20000 squared. The benchmark checks that value, so a program that computes
// something else fails instead of timing it.
const benchSrc = `module B exposing (work)


step : Int -> Int -> Int
step x acc =
    acc + x * 2 - 1


work : Int
work =
    List.foldl step 0 (List.range 1 20000)
`

const benchHotLoopWant = 20000 * 20000

func BenchmarkEvalHotLoop(b *testing.B) {
	mod, err := parser.Parse(benchSrc)
	if err != nil {
		b.Fatal(err)
	}
	if _, err := typecheck.CheckModule(mod); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		loaded, err := LoadModule(mod)
		if err != nil {
			b.Fatal(err)
		}
		v, err := loaded.Get("work")
		if err != nil {
			b.Fatal(err)
		}
		if n, ok := v.(VInt); !ok || n.V != benchHotLoopWant {
			b.Fatalf("work = %s, want %d", v.Display(), benchHotLoopWant)
		}
	}
}

// A draw-list shaped workload: build records in a list, the way a canvas frame
// does. Less native-call-dense than pure arithmetic, so closer to a real frame.
const benchDrawSrc = `module B exposing (frame)


type alias Shape =
    { x : Int, y : Int, w : Int, h : Int, color : String }


mk : Int -> Shape
mk i =
    { x = i * 3, y = i * 7, w = 16, h = 16, color = "#ff0000" }


frame : Int
frame =
    List.length (List.map mk (List.range 1 20000))
`

func BenchmarkEvalDrawList(b *testing.B) {
	mod, err := parser.Parse(benchDrawSrc)
	if err != nil {
		b.Fatal(err)
	}
	if _, err := typecheck.CheckModule(mod); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		loaded, err := LoadModule(mod)
		if err != nil {
			b.Fatal(err)
		}
		v, err := loaded.Get("frame")
		if err != nil {
			b.Fatal(err)
		}
		if n, ok := v.(VInt); !ok || n.V != 20000 {
			b.Fatalf("frame = %s, want 20000", v.Display())
		}
	}
}
