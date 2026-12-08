package conformance

// OwnNativeNames checks that a native and a program's own function keep
// apart: List.sum and List.product over Decimal read natives that take a
// `number` dictionary (ADR 0045), and the program next to them defines its
// own `listSumWith` and `listProductWith`. Each name keeps its meaning:
// the builtins answer for the Decimal lists, and the program's two functions
// are ordinary functions of an Int.
//
// NumDictSources asks the same of its top-level `results`, which the Go
// loader evaluates before the web or the phone see the program. Here the
// entry is a Task, so each runtime runs it and gives its own answer.
var OwnNativeNames = TaskProgram{
	Name:  "nativeNames",
	Entry: "Main.results",
	Sources: map[string]string{
		"Main.mar": `module Main exposing (..)


listSumWith : Int -> Int
listSumWith n =
    n * 100


listProductWith : Int -> Int
listProductWith n =
    n * 1000


noDecimals : List Decimal
noDecimals =
    []


cases : () -> String
cases _ =
    String.join ";"
        [ "builtin.sum=" ++ Decimal.toString (List.sum [ 1.5, 2.25 ])
        , "builtin.sum.empty=" ++ Decimal.toString (List.sum noDecimals)
        , "builtin.product=" ++ Decimal.toString (List.product [ 1.5, 2.0 ])
        , "own.sum=" ++ String.fromInt (listSumWith 2)
        , "own.product=" ++ String.fromInt (listProductWith 3)
        ]


results : Task String
results =
    Task.succeed () |> Task.map cases
`,
	},
	// Worked out by hand: 1.5 + 2.25, the Decimal 0 of an empty sum,
	// 1.5 * 2.0 at two places, 2 * 100 and 3 * 1000.
	Expected: map[string]string{
		"builtin.sum":       "3.75",
		"builtin.sum.empty": "0",
		"builtin.product":   "3.00",
		"own.sum":           "200",
		"own.product":       "3000",
	},
}
