package conformance

// A TaskProgram is a program of several modules whose entry is a
// `Task String`. Every runtime loads it, runs the entry, and the String it
// produces lists the cases as `name=value;...`, which are compared with
// Expected.
type TaskProgram struct {
	// Name tells the programs apart in test names.
	Name string
	// Sources are the program's modules, by file name. Main.mar is the entry
	// module.
	Sources map[string]string
	// Entry is the Task the runtimes run.
	Entry string
	// Expected is each case's answer.
	Expected map[string]string
}

// Check compares what one runtime's run of the entry produced with Expected
// and returns a line per difference, empty when it is right.
func (p TaskProgram) Check(who, out string) []string {
	return checkCases(who, out, p.Expected)
}

// TaskPrograms are run by every runtime from their Task entry. Each is about
// what the checker writes onto the tree for the runtimes to evaluate: `<-` as
// Task.andThen (Sugar), a record alias's name used as a constructor as the
// lambda that builds the record (RecordCtors), and the natives List.sum and
// List.product read with a dictionary (OwnNativeNames). A Task runs only
// when the test runs it, after the program has loaded, so a runtime that
// answers wrong shows its own answer.
var TaskPrograms = []TaskProgram{Sugar, RecordCtors, OwnNativeNames}

// Sugar checks that `pattern <- task` in a `let` is Task.andThen. The bindings after it
// and the body are the function the produced value is handed to. The cases
// bind a name, a tuple, `_` and a record, keep a binding before the first
// `<-` and a number-polymorphic one after it, nest a `<-` inside the right
// side of another, and reach a `<-` Task from another module.
var Sugar = TaskProgram{
	Name:  "bind",
	Entry: "Main.results",
	Sources: map[string]string{
		"Jobs.mar": `module Jobs exposing (..)


double : Int -> Task Int
double n =
    Task.succeed (n * 2)


doubledTwice : Int -> Task Int
doubledTwice n =
    let
        once <- double n
    in
    double once
`,
		"Main.mar": `module Main exposing (..)

import Jobs exposing (double)


pairUp : Task ( Int, String )
pairUp =
    Task.succeed ( 3, "three" )


chain : Int -> Task String
chain start =
    let
        before =
            start + 1

        a <- double before

        ( n, word ) <- pairUp

        _ <- Task.succeed ()

        { x, y } <- Task.succeed { x = 5, y = 6 }

        inc =
            \v -> v + 1

        b <- double (inc a)
    in
    Task.succeed
        (String.join ","
            [ String.fromInt a
            , String.fromInt n
            , word
            , String.fromInt (x + y)
            , String.fromInt b
            , Decimal.toString (inc 0.5)
            ]
        )


nested : Task Int
nested =
    let
        c <-
            let
                d <- double 1
            in
            Task.succeed (d + 1)
    in
    Task.succeed (c * 10)


results : Task String
results =
    let
        chained <- chain 10

        inner <- nested

        twice <- Jobs.doubledTwice 3
    in
    Task.succeed
        ("bind.chain="
            ++ chained
            ++ ";bind.nested="
            ++ String.fromInt inner
            ++ ";bind.imported="
            ++ String.fromInt twice
        )
`,
	},
	// Worked out by hand. chain 10: a is (10 + 1) * 2, the tuple gives 3 and
	// "three", the record 5 + 6, b is (22 + 1) * 2, and `inc` at Decimal
	// 0.5 + 1. nested: (1 * 2 + 1) * 10. doubledTwice 3: 3 * 2 * 2.
	Expected: map[string]string{
		"bind.chain":    "22,3,three,11,46,1.5",
		"bind.nested":   "30",
		"bind.imported": "12",
	},
}
