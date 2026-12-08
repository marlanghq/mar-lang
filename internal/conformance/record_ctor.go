package conformance

// RecordCtors checks that a record alias's name builds the record, and that
// a bare constructor name means what the module's scope binds it to. The module's
// own declaration comes first, as in Elm; between two imports that both
// expose the name, the later import's wins.
//
// Geo declares the record aliases Point and Size. Shapes declares a custom
// type with a Point constructor. Main imports Geo with `exposing (..)` and
// declares its own Point constructor and its own Size alias, with Geo's two
// fields in the other order. Plot imports Geo and then Shapes, so its bare
// Point is Shapes' constructor; Chart imports them the other way round, so
// its bare Point is Geo's alias, used applied and as a function. Qualified,
// Geo's names are Geo's everywhere.
//
// Every case gives an answer, right or wrong, rather than stopping: a
// constructor read as the wrong one shows up as a different value, in each
// runtime on its own.
var RecordCtors = TaskProgram{
	Name:  "recordCtor",
	Entry: "Main.results",
	Sources: map[string]string{
		"Geo.mar": `module Geo exposing (..)


type alias Point =
    { x : Int, y : Int }


type alias Size =
    { w : Int, h : Int }


origin : Point
origin =
    Point 0 0
`,
		"Shapes.mar": `module Shapes exposing (..)


type Shape
    = Point Int
    | Circle Int


describe : Shape -> String
describe s =
    case s of
        Point n ->
            "point " ++ String.fromInt n

        _ ->
            "not a point"
`,
		"Plot.mar": `module Plot exposing (..)

import Geo exposing (..)
import Shapes exposing (..)


plotted : Int -> String
plotted n =
    describe (Point n)
`,
		"Chart.mar": `module Chart exposing (..)

import Shapes exposing (..)
import Geo exposing (..)


charted : Int -> Int
charted n =
    (Point n (n + 1)).y


chartedAll : List Int -> List Int
chartedAll ys =
    List.indexedMap Point ys |> List.map .x
`,
		"Main.mar": `module Main exposing (..)

import Chart
import Geo exposing (..)
import Plot


type Shape
    = Point Int
    | Circle Int


type alias Size =
    { h : Int, w : Int }


describe : Shape -> String
describe s =
    case s of
        Point n ->
            "point " ++ String.fromInt n

        _ ->
            "not a point"


cases : () -> String
cases _ =
    String.join ";"
        [ "ctor.local=" ++ describe (Point 7)
        , "ctor.other=" ++ describe (Circle 2)
        , "ctor.imported=" ++ String.fromInt origin.y
        , "ctor.qualified=" ++ String.fromInt (Geo.Point 1 2).y
        , "alias.local=" ++ String.fromInt (Size 9 4).w
        , "alias.qualified=" ++ String.fromInt (Geo.Size 3 4).h
        , "import.laterCtor=" ++ Plot.plotted 4
        , "import.laterAlias=" ++ String.fromInt (Chart.charted 5)
        , "import.laterAliasAsFunction=" ++ String.join "," (List.map String.fromInt (Chart.chartedAll [ 3, 4 ]))
        ]


results : Task String
results =
    Task.succeed () |> Task.map cases
`,
	},
	// Worked out by hand. Main's Size is { h, w }, so `Size 9 4` has w = 4;
	// Geo's would give 9.
	Expected: map[string]string{
		"ctor.local":                  "point 7",
		"ctor.other":                  "not a point",
		"ctor.imported":               "0",
		"ctor.qualified":              "2",
		"alias.local":                 "4",
		"alias.qualified":             "4",
		"import.laterCtor":            "point 4",
		"import.laterAlias":           "6",
		"import.laterAliasAsFunction": "0,1",
	},
}
