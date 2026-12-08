package conformance

import (
	"fmt"
	"sort"
	"strings"
)

// The `number` dictionary program (ADR 0045): definitions that are
// polymorphic over `number` and hold an integer literal, used at Int and at
// Decimal, inside one module and from another. Every runtime evaluates it and
// is checked against the answers below.
//
// Each case is a shape that goes wrong when the literal is left an Int:
// `double 1.5` stops in `*`, `pos` in a comparison, `isZero 0.0` answers False
// with no error at all, and a helper exported from another module stops
// `mar check` itself. The List.sum and List.product cases are the same
// question for an empty list, whose answer is the member's 0 or 1; and the
// program's own `listSum` has to stay its own. So do its own `listSumWith` and
// `listProductWith`: ordinary names a program may define, which must not stand
// in for the natives List.sum and List.product read with a dictionary.

// NumDictEntry is the value the runtimes render.
const NumDictEntry = "Main.results"

// NumDictSources are the program's modules, by file name. Num is imported by
// Main, so its exported schemes are what carries the dictionaries across.
var NumDictSources = map[string]string{
	"Num.mar": `module Num exposing (..)


bump v =
    v + 1


twice : number -> number
twice v =
    v * 2


ten : number
ten =
    10


hundred =
    100


quad : number -> number
quad v =
    twice (twice v)


countUp : number -> number -> number
countUp limit v =
    if v >= limit then
        v

    else
        countUp limit (v + 1)


step w =
    w + 3


viaHelper : number -> number
viaHelper v =
    step v


total : List number -> number
total xs =
    List.sum xs


prodAll xs =
    List.product xs
`,
	"Main.mar": `module Main exposing (..)

import Num


double : number -> number
double x =
    x * 2


pos : number -> number
pos x =
    if x > 0 then
        x

    else
        0


isZero : number -> Bool
isZero x =
    x == 0


addTwice : number -> number
addTwice v =
    let
        add1 =
            \y -> y + 1
    in
    add1 (add1 v)


scale : number -> number
scale v =
    let
        k =
            v * 3
    in
    k + 1


yn : Bool -> String
yn b =
    if b then
        "T"

    else
        "F"


dec : Decimal -> String
dec d =
    Decimal.toString d


int : Int -> String
int n =
    String.fromInt n


listSum : List Decimal -> Decimal
listSum xs =
    List.foldl (\x acc -> x + acc) 100.0 xs


listSumWith : Int -> Int
listSumWith n =
    n * 100


listProductWith : Int -> Int
listProductWith n =
    n * 1000


results : String
results =
    let
        inc =
            \x -> x + 1

        zero =
            0

        sumL =
            \xs -> List.sum xs
    in
    String.join ";"
        [ "double.int=" ++ int (double 3)
        , "double.dec=" ++ dec (double 1.5)
        , "pos.int=" ++ int (pos 4)
        , "pos.dec=" ++ dec (pos (Decimal.negate 1.5))
        , "isZero.int=" ++ yn (isZero 0)
        , "isZero.dec=" ++ yn (isZero 0.0)
        , "isZero.decNot=" ++ yn (isZero 0.5)
        , "addTwice.int=" ++ int (addTwice 1)
        , "addTwice.dec=" ++ dec (addTwice 0.5)
        , "scale.dec=" ++ dec (scale 0.5)
        , "map.dec=" ++ String.join "," (List.map dec (List.map double [ 1.5, 2.5 ]))
        , "let.int=" ++ int (inc 41)
        , "let.dec=" ++ dec (inc 0.5)
        , "letValue.both=" ++ int zero ++ "/" ++ dec zero
        , "bump.int=" ++ int (Num.bump 1)
        , "bump.dec=" ++ dec (Num.bump 0.5)
        , "twice.dec=" ++ dec (Num.twice 1.25)
        , "ten.int=" ++ int Num.ten
        , "ten.dec=" ++ dec Num.ten
        , "hundred.dec=" ++ dec Num.hundred
        , "quad.dec=" ++ dec (Num.quad 0.5)
        , "countUp.dec=" ++ dec (Num.countUp 3 0.5)
        , "viaHelper.dec=" ++ dec (Num.viaHelper 0.5)
        , "step.int=" ++ int (Num.step 1)
        , "sum.dec.empty=" ++ dec (List.sum [])
        , "total.int.empty=" ++ int (Num.total [])
        , "total.dec.empty=" ++ dec (Num.total [])
        , "total.dec=" ++ dec (Num.total [ 0.5, 0.25 ])
        , "prod.int.empty=" ++ int (Num.prodAll [])
        , "prod.dec.empty=" ++ dec (Num.prodAll [])
        , "sumLet.int=" ++ int (sumL [ 2, 3 ])
        , "sumLet.dec.empty=" ++ dec (sumL [])
        , "ownListSum.dec=" ++ dec (listSum [ 0.5 ])
        , "prod.dec=" ++ dec (List.product [ 1.5, 2.0 ])
        , "ownWith.int=" ++ int (listSumWith 2 + listProductWith 1)
        ]
`,
}

// NumDictExpected is worked out by hand from the program. A Decimal answer
// keeps the scale its arithmetic gives it: an integer literal is scale 0, so
// `1.5 * 2` is "3.0" and `1.25 * 2` is "2.50".
var NumDictExpected = map[string]string{
	"double.int":    "6",
	"double.dec":    "3.0",
	"pos.int":       "4",
	"pos.dec":       "0",
	"isZero.int":    "T",
	"isZero.dec":    "T",
	"isZero.decNot": "F",
	"addTwice.int":  "3",
	"addTwice.dec":  "2.5",
	"scale.dec":     "2.5",
	"map.dec":       "3.0,5.0",
	"let.int":       "42",
	"let.dec":       "1.5",
	"letValue.both": "0/0",
	"bump.int":      "2",
	"bump.dec":      "1.5",
	"twice.dec":     "2.50",
	"ten.int":       "10",
	"ten.dec":       "10",
	"hundred.dec":   "100",
	"quad.dec":      "2.0",
	"countUp.dec":   "3.5",
	"viaHelper.dec": "3.5",
	"step.int":      "4",

	"sum.dec.empty":    "0",
	"total.int.empty":  "0",
	"total.dec.empty":  "0",
	"total.dec":        "0.75",
	"prod.int.empty":   "1",
	"prod.dec.empty":   "1",
	"sumLet.int":       "5",
	"sumLet.dec.empty": "0",
	"ownListSum.dec":   "100.5",
	"prod.dec":         "3.00",
	"ownWith.int":      "1200",
}

// CheckNumDict compares one runtime's rendering of NumDictEntry with
// NumDictExpected and returns a line per difference, empty when it is right.
func CheckNumDict(who, out string) []string {
	return checkCases(who, out, NumDictExpected)
}

// checkCases compares out, cases written `label=answer` and joined by `;`,
// with expected, and returns a line per difference, empty when they agree.
func checkCases(who, out string, expected map[string]string) []string {
	got := map[string]string{}
	for _, c := range strings.Split(out, ";") {
		if j := strings.Index(c, "="); j > 0 {
			got[c[:j]] = c[j+1:]
		}
	}
	var problems []string
	for name, want := range expected {
		g, ok := got[name]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("%s: expected %s, but %s produces no such case", name, want, who))
		case g != want:
			problems = append(problems, fmt.Sprintf("%s: expected %s, %s says %s", name, want, who, g))
		}
	}
	for name, g := range got {
		if _, ok := expected[name]; !ok {
			problems = append(problems, fmt.Sprintf("%s: %s answers %s, and no expectation covers it", name, who, g))
		}
	}
	sort.Strings(problems)
	return problems
}
