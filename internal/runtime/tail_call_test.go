package runtime

import (
	"strings"
	"testing"
)

// A function that calls itself in tail position runs in constant stack, as in
// Elm, where the same calls are compiled into a loop: the body itself, a branch
// of an `if` or a `case` there, the body of a `let` there.
//
// The proof that no stack is spent is the budget: with MaxEvalDepth cut to 200
// levels, plain recursion stops after about fifty calls, and each loop below
// goes around a million times.
func TestATailCallToItselfSpendsNoStack(t *testing.T) {
	defer func(saved int) { MaxEvalDepth = saved }(MaxEvalDepth)
	MaxEvalDepth = 200

	for _, tc := range []struct{ name, decls, answer, want string }{
		{"if", `
go : Int -> Int -> Int
go acc n =
    if n == 0 then
        acc

    else
        go (acc + 1) (n - 1)
`, "go 0 1000000", "1000000"},
		{"case", `
go : Int -> List Int -> Int
go acc xs =
    case xs of
        [] ->
            acc

        x :: rest ->
            go (acc + x) rest
`, "go 0 (List.range 1 300000)", "45000150000"},
		{"let", `
go : Int -> Int -> Int
go acc n =
    let
        next =
            n - 1
    in
    if n == 0 then
        acc

    else
        go (acc + 2) next
`, "go 0 300000", "600000"},
		{"number dictionary", `
go : number -> Int -> number
go acc n =
    if n == 0 then
        acc

    else
        go (acc + 1) (n - 1)
`, "go 0.5 300000", "300000.5"},
		{"entered through a partial application", `
go : Int -> Int -> Int
go acc n =
    if n == 0 then
        acc

    else
        go (acc + 1) (n - 1)


start : Int -> Int
start =
    go 0
`, "start 300000", "300000"},
		{"entered from List.map", `
go : Int -> Int -> Int
go acc n =
    if n == 0 then
        acc

    else
        go (acc + 1) (n - 1)
`, "List.sum (List.map (go 0) [ 300000, 1 ])", "300001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, err := evalTop(t, "module M exposing (answer)\n\n"+tc.decls+"\n\nanswer =\n    "+tc.answer+"\n", "answer")
			if err != nil {
				t.Fatalf("a tail call to itself spent stack: %v", err)
			}
			if got := v.Display(); got != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}

// What Elm does not turn into a loop is not one here either: a tail call to
// another function, and a call through `|>`, are ordinary calls, and still
// nest.
func TestOnlyADirectCallToItselfIsALoop(t *testing.T) {
	defer func(saved int) { MaxEvalDepth = saved }(MaxEvalDepth)
	MaxEvalDepth = 200

	for name, body := range map[string]string{
		"another function": "if n == 0 then 0 else hop (n - 1)",
		"a pipe":           "if n == 0 then 0 else (n - 1) |> go",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := evalTop(t, "module M exposing (answer)\n\n\nhop : Int -> Int\nhop m =\n    go m\n\n\n"+
				"go : Int -> Int\ngo n =\n    "+body+"\n\n\nanswer : Int\nanswer =\n    go 1000\n", "answer")
			wantRecursionError(t, err, name)
		})
	}
}

// A loop spends no stack, so the depth budget never stops one that never ends.
// The round count does, at the same number as the browser and the phone, and
// the message says where the call is.
func TestALoopThatNeverEndsStopsAfterMaxTailRounds(t *testing.T) {
	src := func(n string) string {
		return "module M exposing (answer)\n\n\ngo : Int -> Int -> Int\ngo acc n =\n" +
			"    if n == 0 then\n        acc\n\n    else\n        go (acc + 1) (n - 1)\n\n\n" +
			"answer : Int\nanswer =\n    go 0 " + n + "\n"
	}
	v, err := evalTop(t, src(itoa(MaxTailRounds)), "answer")
	if err != nil {
		t.Fatalf("%d rounds is the budget, and it was refused: %v", MaxTailRounds, err)
	}
	if v.Display() != itoa(MaxTailRounds) {
		t.Fatalf("got %s", v.Display())
	}

	_, err = evalTop(t, src(itoa(MaxTailRounds+1)), "answer")
	wantRecursionError(t, err, "one round past the budget")
	if !strings.Contains(err.Error(), "at 10:9:") || !strings.Contains(err.Error(), "tail position") {
		t.Fatalf("the message should name the call and say what ran out: %v", err)
	}
}
