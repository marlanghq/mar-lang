package typecheck

import (
	"strings"
	"testing"
)

// Two open records with the same row variable describe the same unknown rest,
// so they are one type only when they also name the same fields. Elm reports
// a type error when they do not; the checker must too, and must reach that
// answer rather than extend each side by the other's fields without end.

func TestSameRowDifferentFieldsIsATypeError(t *testing.T) {
	cases := []struct{ name, src string }{
		{"rename", `module M exposing (..)

rename : { a | name : String } -> { a | title : String }
rename r =
    r
`},
		{"one value as both arguments", `module M exposing (..)

g : { a | x : Int } -> { a | y : Int } -> Int
g p q =
    0


h r =
    g r r
`},
	}
	for _, c := range cases {
		err := checkSrcErr(t, c.src)
		if err == nil {
			t.Errorf("%s: expected a type error, got none", c.name)
			continue
		}
		if !strings.Contains(err.Error(), "cannot unify") && !strings.Contains(err.Error(), "wrong type") {
			t.Errorf("%s: expected a unification error, got: %v", c.name, err)
		}
	}
}

func TestSameRowSameFieldsChecks(t *testing.T) {
	cases := []struct{ name, src string }{
		{"identity", `module M exposing (..)

same : { a | name : String } -> { a | name : String }
same r =
    r
`},
		{"update", `module M exposing (..)

rename : { a | name : String } -> { a | name : String }
rename r =
    { r | name = "x" }
`},
		{"one value as both arguments", `module M exposing (..)

g : { a | x : Int } -> { a | x : Int } -> Int
g p q =
    p.x + q.x


h r =
    g r { r | x = 1 }
`},
		{"fields learned on each side", `module M exposing (..)

both r =
    ( r.name, r.title, r )


pick : { a | name : String, title : String } -> String
pick r =
    let
        ( n, t, same ) =
            both r
    in
    n ++ t ++ same.name
`},
	}
	for _, c := range cases {
		if err := checkSrcErr(t, c.src); err != nil {
			t.Errorf("%s: should typecheck, got: %v", c.name, err)
		}
	}
}
