package runtime

import (
	"os"
	"os/exec"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
)

// The shapes a recursive call can sit in, each one level of the evaluator or
// several: under operators, inside constructors, behind a builtin that runs a
// callback. "25 concatenations" is a CSV row builder: its call sits under 25
// `++`, thirty levels a call, and counted by calls it overflowed the stack and
// took the server down. A call to itself in tail position is not here: it
// does not nest (tail_call_test.go). A tail call to a second function does.
var nestingShapes = []struct{ name, body string }{
	{"tail call to a second function", "if n == 0 then 0 else hop (n - 1)"},
	{"sum after the call", "if n == 0 then 0 else 1 + deep (n - 1)"},
	{"case around the call", "case n of\n        0 ->\n            0\n\n        _ ->\n            1 + deep (n - 1)"},
	{"call inside a list", "if n == 0 then 0 else List.length [ deep (n - 1) ]"},
	{"call inside a tuple", "if n == 0 then 0 else Tuple.first ( 1 + deep (n - 1), 0 )"},
	{"call inside a record", "if n == 0 then 0 else .a { a = deep (n - 1), b = 2 }"},
	{"record in a list in a tuple", "if n == 0 then 0 else Tuple.first ( List.length [ .a { a = deep (n - 1) } ], 0 )"},
	{"forward pipe", "if n == 0 then 0 else (n - 1) |> deep"},
	{"backward pipe", "if n == 0 then 0 else deep <| (n - 1)"},
	{"call under a let", "if n == 0 then 0 else\n        let\n            inner =\n                deep (n - 1)\n        in\n        1 + inner"},
	{"three arguments", "if n == 0 then 0 else add3 1 2 (deep (n - 1))"},
	{"negated", "if n == 0 then 0 else -(deep (n - 1))"},
	{"condition", "if n == 0 then 0 else (if deep (n - 1) > 0 then 1 else 0)"},
	{"25 concatenations", "if n == 0 then 0 else String.length (\"a\" ++ \"b\" ++ \"c\" ++ \"d\" ++ \"e\" ++ \"f\" ++ \"g\" ++ \"h\" ++ \"i\" ++ \"j\" ++ \"k\" ++ \"l\" ++ \"m\" ++ \"n\" ++ \"o\" ++ \"p\" ++ \"q\" ++ \"r\" ++ \"s\" ++ \"t\" ++ \"u\" ++ \"v\" ++ \"w\" ++ \"x\" ++ \"y\" ++ String.fromInt (deep (n - 1)))"},
	{"List.foldl", "if n == 0 then 0 else List.foldl (\\_ acc -> acc + deep (n - 1)) 0 [ 1 ]"},
	{"List.map", "if n == 0 then 0 else List.sum (List.map (\\_ -> deep (n - 1)) [ 1 ])"},
	{"List.sortWith", "if n == 0 then 0 else List.length (List.sortWith (\\a b -> if a + deep (n - 1) < b then LT else GT) [ 2, 1 ])"},
	{"Dict.foldl", "if n == 0 then 0 else Dict.foldl (\\_ _ acc -> acc + deep (n - 1)) 0 (Dict.singleton 1 1)"},
	{"Maybe.map", "if n == 0 then 0 else Maybe.withDefault 0 (Maybe.map (\\_ -> deep (n - 1)) (Just 1))"},
}

func nestingSource(body string, n int) string {
	return "module M exposing (boom)\n\n\nadd3 : Int -> Int -> Int -> Int\nadd3 a b c =\n    a + b + c\n\n\n" +
		"hop : Int -> Int\nhop m =\n    deep m\n\n\n" +
		"deep : Int -> Int\ndeep n =\n    " + body + "\n\n\nboom : Int\nboom =\n    deep " + strconv.Itoa(n) + "\n"
}

// worstCaseLevelBytes is a measurement, so it is held to one: with the safety
// factor taken away, a budget of the whole usable stack must still stop every
// shape before the stack does. A level that costs more than the constant says,
// because evalAt grew a field or a path nobody measured is costlier, overflows
// here, in a child process with a small stack, instead of in a server.
func TestEveryLevelOfNestingFitsItsBudget(t *testing.T) {
	if os.Getenv("MAR_NESTING_CHILD") == "1" {
		debug.SetMaxStack(64 << 20)
		MaxEvalDepth = usableStackBytes() / worstCaseLevelBytes
		for _, s := range nestingShapes {
			_, err := evalTop(t, nestingSource(s.body, MaxEvalDepth), "boom")
			if err == nil || !strings.Contains(err.Error(), "too much recursion") {
				t.Fatalf("%s: want the recursion guard, got %v", s.name, err)
			}
		}
		os.Stdout.WriteString("every shape stopped at the guard\n")
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestEveryLevelOfNestingFitsItsBudget$", "-test.count=1")
	cmd.Env = append(os.Environ(), "MAR_NESTING_CHILD=1")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "every shape stopped at the guard") {
		tail := string(out)
		if len(tail) > 1500 {
			tail = tail[:1500]
		}
		t.Fatalf("a shape ran past its budget (%v). With %d B a level the stack overflowed first:\n%s",
			err, worstCaseLevelBytes, tail)
	}
}

// And at the real stack, with the factor in place, the guard is what answers.
func TestNestedOperatorsAroundACallStopAtTheGuard(t *testing.T) {
	for _, s := range nestingShapes {
		t.Run(s.name, func(t *testing.T) {
			_, err := evalTop(t, nestingSource(s.body, MaxEvalDepth), "boom")
			wantRecursionError(t, err, s.name)
		})
	}
}
