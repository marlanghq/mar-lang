package parityfixture

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"mar/internal/parser"
	"mar/internal/runtime"
	"mar/internal/typecheck"
)

// The three runtimes stop runaway recursion at three different depths, and that
// is right: a Go goroutine stack is not a V8 stack is not a phone's main
// thread. Both clients say so where the number is written, and the Swift one
// puts it plainly -- "a program that recurses 5000 deep does not work on a
// phone today either. This turns the crash into a message."
//
// What nothing said is the DIRECTION. The clients are the tighter budget on
// purpose, so a program that runs on a phone runs on the server; the asymmetry
// is only honest that way round. The clients count calls; the server counts
// levels of nesting, derived from its stack (runtime.MaxEvalDepth), so the two
// are compared the only way they can be: the server has to answer a recursion
// as deep as the clients allow, in the shapes the clients document, a plain
// `1 + count (n - 1)` and a call wrapped in a record, a list and a tuple.
//
// What this catches: raising a client above what the server answers, the
// server's budget shrinking under the clients', and either client constant
// being renamed so the scan stops seeing it.
func TestTheServerAllowsAtLeastAsMuchRecursionAsTheClients(t *testing.T) {
	js := constantIn(t, "../jsserve/runtime.js",
		`MAX_CALL_DEPTH = ([0-9_]+)`)
	swift := constantIn(t, "../iosbundle/template/Sources/MarEval.swift",
		`maxCallDepth = ([0-9_]+)`)
	deepest := max(js, swift)

	for name, body := range map[string]string{
		"plain":   "if n <= 0 then 0 else 1 + count (n - 1)",
		"wrapped": "if n <= 0 then 0 else Tuple.first ( List.length [ .a { a = 1 + count (n - 1) } ], 0 )",
	} {
		src := "module M exposing (answer)\n\n\ncount : Int -> Int\ncount n =\n    " + body +
			"\n\n\nanswer : Int\nanswer =\n    count " + strconv.Itoa(deepest) + "\n"
		mod, err := parser.Parse(src)
		if err != nil {
			t.Fatalf("%s: parse: %v", name, err)
		}
		if _, err := typecheck.CheckModule(mod); err != nil {
			t.Fatalf("%s: typecheck: %v", name, err)
		}
		loaded, err := runtime.LoadModule(mod)
		if err == nil {
			_, err = loaded.Get("answer")
		}
		if err != nil {
			t.Errorf("%s: the browser and the phone allow %d calls, and the server refuses them: %v.\n"+
				"    The clients are meant to be the tighter budget, so that a program which runs\n"+
				"    on a phone runs on the server.", name, deepest, err)
		}
	}

	// A floor on the clients too: below this an app breaks on honest recursion,
	// and the message stops being a guard and becomes an obstacle.
	const clientFloor = 256
	if js < clientFloor || swift < clientFloor {
		t.Errorf("browser %d, phone %d: below %d an ordinary recursive function stops working",
			js, swift, clientFloor)
	}

	if !t.Failed() {
		t.Logf("recursion stops at %d nested levels on the server, %d calls in the browser, %d on the phone",
			runtime.MaxEvalDepth, js, swift)
	}
}

func constantIn(t *testing.T, path, pattern string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	m := regexp.MustCompile(pattern).FindStringSubmatch(string(b))
	if m == nil {
		t.Fatalf("%s: no match for %s; the constant moved and this test stopped looking",
			path, pattern)
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		t.Fatalf("%s: %q is not a number", path, m[1])
	}
	return n
}

// The other number three runtimes have to share, and this one by EQUALITY
// rather than by direction. decimal.go states the stake itself: "The 34-digit
// bound is what keeps the three runtimes bit-identical". A money calculation
// that overflows at 34 digits on the server and at some other width in the
// browser does not fail differently -- it SUCCEEDS differently, and the two
// answers are both plausible.
//
// The promise census did not cover it: that pass looks for a comment saying one
// implementation mirrors another, and this one states a shared constraint
// instead. Same kind of claim, different words, so it needed its own check.
//
// The SENTENCES are identical in all three too. They are raised, not
// returned, so they cannot ride in Source; DecimalBoundCases compares them as
// raised, one program per case, and this checks the words are there at all.
func TestTheThreeRuntimesBoundDecimalsAtTheSameWidth(t *testing.T) {
	widths := map[string]int{
		"server":  constantIn(t, "../runtime/decimal.go", `maxDecimalDigits = ([0-9_]+)`),
		"browser": constantIn(t, "../jsserve/runtime.js", `MAX_DEC_DIGITS = ([0-9_]+)`),
		"phone":   constantIn(t, "../iosbundle/template/Sources/MarDecimal.swift", `maxDigits = ([0-9_]+)`),
	}
	first := widths["server"]
	for who, n := range widths {
		if n != first {
			t.Errorf("%s bounds a Decimal at %d digits and the server at %d.\n"+
				"    decimal.go says this bound is what keeps the three bit-identical, so a\n"+
				"    money calculation would not fail differently -- it would SUCCEED\n"+
				"    differently, with two plausible answers.", who, n, first)
		}
	}

	// The second bound, the places (ADR 0039). shared_constants_test.go
	// already compares the three constants by their common name; this pins
	// that each runtime HAS one, so a rename cannot drop it out of that scan.
	places := map[string]int{
		"server":  constantIn(t, "../runtime/decimal.go", `maxDecimalPlaces = ([0-9_]+)`),
		"browser": constantIn(t, "../jsserve/runtime.js", `MAX_DECIMAL_PLACES = ([0-9_]+)`),
		"phone":   constantIn(t, "../iosbundle/template/Sources/MarDecimal.swift", `maxDecimalPlaces = ([0-9_]+)`),
	}
	for who, n := range places {
		if n != places["server"] {
			t.Errorf("%s bounds a Decimal at %d places and the server at %d", who, n, places["server"])
		}
	}

	// The sentences are raised, so the behaviour is compared by
	// parityfixture.DecimalBoundCases, one program per case; this is the
	// cheaper check that the words are there at all.
	for _, sentence := range []string{
		": Decimal overflow — the result exceeds ",
		": Decimal overflow — the result needs more than ",
		" decimal places a Decimal can hold",
	} {
		for _, f := range []struct{ label, path string }{
			{"server", "../runtime/decimal.go"},
			{"browser", "../jsserve/runtime.js"},
			{"phone", "../iosbundle/template/Sources/MarDecimal.swift"},
		} {
			b, err := os.ReadFile(f.path)
			if err != nil {
				t.Fatalf("%s: %v", f.label, err)
			}
			if !strings.Contains(string(b), sentence) {
				t.Errorf("the %s runtime no longer says %q at a Decimal's bounds",
					f.label, sentence)
			}
		}
	}

	if !t.Failed() {
		t.Logf("all three bound a Decimal at %d significant digits and %d places, and word the bounds the same", first, places["server"])
	}
}
