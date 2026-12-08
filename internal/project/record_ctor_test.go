package project

import (
	"os"
	"path/filepath"
	"testing"

	"mar/internal/runtime"
)

// A record type alias doubles as a positional constructor (Elm-style). The
// checker rewrites every such use into a record-building lambda before eval,
// so the constructor builds the fields in declaration order: including when
// partially applied or passed bare to a higher-order function (the
// `Random.map2 Shapes g g` shape). This drives the rewrite end to end:
// parse -> check -> eval, then reads back the resulting records.
func TestRecordAliasConstructorRuntime(t *testing.T) {
	src := `module Main exposing (main)

type alias Point = { x : Int, y : Int }
type alias Pair a = { first : a, second : a }

-- full application
p : Point
p = Point 3 4
full : Int
full = p.x * 100 + p.y

-- partial application: the curried desugared lambda
mk : Int -> Point
mk = Point 2
partial : Int
partial = (mk 6).x * 10 + (mk 6).y

-- generic record alias as a constructor
pr : Pair Int
pr = Pair 5 9
generic : Int
generic = pr.first * 10 + pr.second

-- the bare, unapplied constructor passed as a value (Random.map2 Shapes ...)
build2 : (Int -> Int -> Point) -> Point
build2 f = f 8 9
hof : Int
hof =
    let built = build2 Point
    in built.x * 100 + built.y

-- A real entry point: this loader is the production runtime's, and it now
-- holds main to Cmd () the way every other load path does.
main : Cmd ()
main = Cmd.none
`
	dir := t.TempDir()
	entry := filepath.Join(dir, "Main.mar")
	if err := os.WriteFile(entry, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	rEnv, _, err := LoadIntoEnvForRuntime(entry, nil)
	if err != nil {
		t.Fatalf("load+eval failed: %v", err)
	}

	cases := map[string]int64{
		"Main.full":    304, // {x=3,y=4} -> 3*100+4
		"Main.partial": 26,  // (Point 2) 6 = {x=2,y=6} -> 2*10+6
		"Main.generic": 59,  // {first=5,second=9} -> 5*10+9
		"Main.hof":     809, // build2 Point = Point 8 9 = {x=8,y=9} -> 8*100+9
	}
	for name, want := range cases {
		v, ok := rEnv.Lookup(name)
		if !ok {
			t.Fatalf("%s not found in env", name)
		}
		got, ok := v.(runtime.VInt)
		if !ok {
			t.Fatalf("%s: expected VInt, got %T (%v)", name, v, v)
		}
		if got.V != want {
			t.Errorf("%s = %d, want %d (record built with wrong field order?)", name, got.V, want)
		}
	}
}

// A constructor the module declares itself is what its bare name means there,
// as it is to the checker and in Elm, even when an import exposes a record
// alias of the same name: Main's `Point` builds a Shape and its `Size` has one
// field, while Geo's are reached qualified. The record-alias rewrite has to
// leave the module's own names alone.
func TestALocalConstructorHidesAnImportedRecordAlias(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"Geo.mar": `module Geo exposing (..)

type alias Point = { x : Int, y : Int }
type alias Size = { w : Int, h : Int }
`,
		"Main.mar": `module Main exposing (main)

import Geo exposing (..)

type Shape
    = Point Int
    | Circle Int

type alias Size = { width : Int }

describe : Shape -> Int
describe s =
    case s of
        Point n ->
            n

        Circle r ->
            0 - r

local : Int
local = describe (Point 7) * 100 + (Size 9).width

qualified : Int
qualified = (Geo.Point 1 2).y * 10 + (Geo.Size 3 4).h

main : Cmd ()
main = Cmd.none
`,
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rEnv, _, err := LoadIntoEnvForRuntime(filepath.Join(dir, "Main.mar"), nil)
	if err != nil {
		t.Fatalf("load+eval failed: %v", err)
	}
	for name, want := range map[string]int64{"Main.local": 709, "Main.qualified": 24} {
		v, ok := rEnv.Lookup(name)
		if !ok {
			t.Fatalf("%s not found in env", name)
		}
		if got, ok := v.(runtime.VInt); !ok || got.V != want {
			t.Errorf("%s = %v, want %d", name, v, want)
		}
	}
}

// Two imports that both expose a constructor named Point: Geo's record alias
// and Shapes' custom-type constructor. A bare `Point` means the later
// import's, to the checker and to the runtime alike. Elm refuses the bare
// name as ambiguous; Mar takes the later import, for every name an import
// exposes. Plot imports Geo and then Shapes, so its Point builds a Shape;
// Chart imports them the other way round, so its Point builds a record.
func TestTheLaterImportDecidesABareConstructor(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"Geo.mar": `module Geo exposing (..)

type alias Point = { x : Int, y : Int }
`,
		"Shapes.mar": `module Shapes exposing (..)

type Shape
    = Point Int
    | Circle Int

size : Shape -> Int
size s =
    case s of
        Point n ->
            n

        Circle r ->
            r * 10
`,
		"Plot.mar": `module Plot exposing (..)

import Geo exposing (..)
import Shapes exposing (..)

plotted : Int
plotted = size (Point 7)
`,
		"Chart.mar": `module Chart exposing (..)

import Shapes exposing (..)
import Geo exposing (..)

charted : Int
charted = (Point 1 2).y
`,
		"Main.mar": `module Main exposing (main)

import Chart
import Plot

both : Int
both = Plot.plotted * 100 + Chart.charted

main : Cmd ()
main = Cmd.none
`,
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rEnv, _, err := LoadIntoEnvForRuntime(filepath.Join(dir, "Main.mar"), nil)
	if err != nil {
		t.Fatalf("load+eval failed: %v", err)
	}
	v, ok := rEnv.Lookup("Main.both")
	if !ok {
		t.Fatal("Main.both not found in env")
	}
	if got, ok := v.(runtime.VInt); !ok || got.V != 702 {
		t.Errorf("Main.both = %v, want 702 (Plot's Point 7 is a Shape of size 7, Chart's Point 1 2 has y = 2)", v)
	}
	if _, err := Load(dir); err != nil {
		t.Errorf("mar check's load refuses the program: %v", err)
	}
}
