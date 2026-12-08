package iosbundle

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"mar/internal/jsserve"
	"mar/internal/parser"
	"mar/internal/typecheck"
)

// On iOS a runaway recursion ran until the thread's stack was gone, which is a
// crash the app cannot catch or report: the user watches it vanish. The Go
// server got a guard first because there one request could take down every
// other user; this is the same protection for the phone.
//
// The Go runtime carries the depth on the function value, because its requests
// are concurrent and a shared counter would be wrong. Swift's interpreter runs
// on the main actor, so an ambient counter is both correct and simpler, and
// being ambient is what makes it see recursion routed through a higher-order
// builtin without any value having to carry anything.

// buildHeadlessSwift compiles the shipped Swift runtime into a host binary and
// returns its path, skipping the test when the toolchain is not available.
func buildHeadlessSwift(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("compiles the Swift runtime; skipped under -short")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("the Swift runtime needs the Apple SDKs")
	}
	swiftc, err := exec.LookPath("swiftc")
	if err != nil {
		t.Skip("swiftc not installed")
	}
	dir := t.TempDir()
	shimmed := extractHeadlessSwift(t, dir)
	assertShimsHideNoStdlib(t, shimmed)
	write(t, filepath.Join(dir, "_headless_shims.swift"), []byte(swiftDisplayShims))
	write(t, filepath.Join(dir, "main.swift"), []byte(swiftDriver))

	sources, err := filepath.Glob(filepath.Join(dir, "*.swift"))
	if err != nil || len(sources) == 0 {
		t.Fatalf("no Swift sources: %v", err)
	}
	bin := filepath.Join(dir, "run")
	// -O wholemodule matches how the iOS template actually ships (see the
	// Xcode settings the generator writes); an unoptimized build has much
	// fatter frames and would measure a limit the real app never sees.
	build := exec.Command(swiftc, append([]string{"-O", "-wmo", "-o", bin}, sources...)...)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("swiftc: %v\n%s", err, out)
	}
	return bin
}

// runSwift evaluates a Mar program in the compiled runtime and returns stdout
// and stderr. A program that fails at runtime reports on stderr rather than
// trapping, which is what lets this assert on the message.
func runSwift(t *testing.T, bin, src, entry string) (string, string) {
	t.Helper()
	mod, err := parser.Parse(src)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := typecheck.CheckModule(mod); err != nil {
		t.Fatalf("typecheck: %v", err)
	}
	programJSON, err := json.Marshal(map[string]any{
		"modules": []any{jsserve.SerializeModule(mod)},
		"entry":   entry,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "program.json")
	write(t, path, programJSON)

	cmd := exec.Command(bin, path, entry)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		// A refused program exits non-zero on purpose, so the error itself is
		// not a failure, but a crash with no output is, and that looks the
		// same unless the exit status is reported.
		t.Logf("swift exit: %v", err)
	}
	return stdout.String(), stderr.String()
}

func TestSwiftRuntimeRefusesRunawayRecursion(t *testing.T) {
	bin := buildHeadlessSwift(t)

	for _, tc := range []struct{ name, src string }{
		{"self recursion", `module M exposing (boom)


loop : Int -> Int
loop n =
    loop (n + 1)


boom : Int
boom =
    loop 0
`},
		// Routed through a Go-style loop inside a builtin. An ambient counter
		// sees it; a counter threaded only through the evaluator would not.
		{"through List.foldl", `module M exposing (boom)


loop : Int -> Int
loop n =
    List.foldl (\_ _ -> loop (n + 1)) 0 [ 1 ]


boom : Int
boom =
    loop 0
`},
		{"through a pipe", `module M exposing (boom)


loop : Int -> Int
loop n =
    n |> loop


boom : Int
boom =
    loop 0
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, stderr := runSwift(t, bin, tc.src, "M.boom")
			if !strings.Contains(stderr, "too much recursion") {
				t.Fatalf("expected the recursion guard, got stderr:\n%s", stderr)
			}
		})
	}
}

// The guard has to leave honest programs alone, and the ambient counter has to
// unwind: a deep call that RETURNS must leave the depth where it found it, or
// the next evaluation starts partway to the limit.
func TestSwiftRuntimeAllowsDeepTerminatingRecursion(t *testing.T) {
	bin := buildHeadlessSwift(t)
	stdout, stderr := runSwift(t, bin, `module M exposing (answer)


countDown : Int -> Int
countDown n =
    if n <= 0 then
        0

    else
        1 + countDown (n - 1)


-- Runs the deep recursion twice. If the counter did not unwind, the second
-- pass would start at 400 and the two together would trip the 512 limit.
answer : String
answer =
    String.fromInt (countDown 400 + countDown 400)
`, "M.answer")
	if stderr != "" {
		t.Fatalf("legitimate deep recursion was refused: %s", stderr)
	}
	if strings.TrimSpace(stdout) != "800" {
		t.Fatalf("countDown 400 twice = %q, want 800", strings.TrimSpace(stdout))
	}
}

// The guard holds on the stack the thread has, not on an assumed one. An
// iPhone app evaluates on its main thread, which has 1 MB; the Mac and the
// simulator give 8 MB. The core runs here with each, set by `ulimit -s`,
// built as the app ships (-O -wmo). Every run answers what the server
// answers or raises the guard's error: a crash (a signal) is the failure.
//
// The programs are a recursion whose calls are fat (a record, a list and a
// tuple around the recursive call), one whose calls are lean, and one whose
// body is a 60-deep `else if` chain, which nests between two calls. On 1 MB
// the fat one fits fewer than 300 calls, so `rec 300` has to stop with the
// guard's message, and `rec 200` and `str 300` still answer. On 8 MB the
// count stops `rec 600` at 512, as on the web.
//
// A fourth, `leaf`, nests deeper between two calls than the reserve the
// guard keeps (Eval.stackReserve): every call adds up an expression 450
// levels deep before its recursive call, about 175 KB of evaluator frames.
// When the stack has room for one more call, that expression alone needs
// more than the reserve, so only the check every expression makes
// (Eval.eval), not the one every call makes, stops it before the stack
// ends.
func TestSwiftRecursionGuardHoldsOnTheThreadsOwnStack(t *testing.T) {
	bin := buildHeadlessSwift(t)

	rec := func(n int) string {
		return `module M exposing (v)


rec : Int -> Int
rec n =
    if n == 0 then
        0

    else
        let
            r =
                { a = Tuple.first ( List.length [ rec (n - 1) ] + 1, 0 ), b = 2 }
        in
        case Just r of
            Just x ->
                x.a + 1

            Nothing ->
                0


v : String
v =
    String.fromInt (rec ` + strconv.Itoa(n) + `)
`
	}
	str := func(n int) string {
		return `module M exposing (v)


str : Int -> String
str n =
    if n == 0 then
        ""

    else
        String.join "" [ "a", String.fromInt (String.length (str (n - 1))) ]


v : String
v =
    str ` + strconv.Itoa(n) + `
`
	}
	chain := func(n int) string {
		var b strings.Builder
		b.WriteString("module M exposing (v)\n\n\nf : Int -> Int\nf n =\n    if n == 0 then\n        0\n\n")
		for i := 0; i < 60; i++ {
			b.WriteString("    else if n == " + strconv.Itoa(-1-i) + " then\n        0\n\n")
		}
		b.WriteString("    else\n        1 + f (n - 1)\n\n\nv : String\nv =\n    String.fromInt (f " + strconv.Itoa(n) + ")\n")
		return b.String()
	}

	leaf := func(n int) string {
		return `module M exposing (v)


leaf : Int -> Int
leaf n =
    if n == 0 then
        0

    else
        ` + strings.Repeat("(1 + ", 20) + "(" + strings.Repeat("(1 + ", 450) + "n" + strings.Repeat(")", 450) +
			") + leaf (n - 1)" + strings.Repeat(")", 20) + `


v : String
v =
    String.fromInt (leaf ` + strconv.Itoa(n) + `)
`
	}

	const guardError = "too much recursion: more than "
	for _, tc := range []struct {
		name, src, answer string
		// What each stack size must give: "answer", "guard", or "either"
		// (the answer or the guard's error, as the stack decides).
		mb1, mb8 string
	}{
		{"rec 200", rec(200), "3", "answer", "answer"},
		{"rec 300", rec(300), "3", "guard", "answer"},
		{"rec 500", rec(500), "3", "guard", "answer"},
		{"rec 600", rec(600), "3", "guard", "guard"},
		{"str 300", str(300), "a2", "answer", "answer"},
		{"str 450", str(450), "a2", "either", "answer"},
		{"str 510", str(510), "a2", "either", "answer"},
		{"else if chain 100", chain(100), "100", "either", "answer"},
		{"leaf 150", leaf(150), "81825", "guard", "answer"},
	} {
		for _, stack := range []struct {
			kb   int
			want string
		}{{1024, tc.mb1}, {8192, tc.mb8}} {
			t.Run(tc.name+" on "+strconv.Itoa(stack.kb/1024)+" MB", func(t *testing.T) {
				stdout, stderr, crashed := runSwiftOnStack(t, bin, tc.src, "M.v", stack.kb)
				if crashed != "" {
					t.Fatalf("the core crashed (%s) instead of answering or raising the guard's error\nstderr: %s",
						crashed, stderr)
				}
				answered := strings.TrimSpace(stdout) == tc.answer && stderr == ""
				guarded := strings.Contains(stderr, guardError)
				switch {
				case stack.want == "answer" && !answered:
					t.Errorf("want %q, got stdout %q, stderr %q", tc.answer, stdout, stderr)
				case stack.want == "guard" && !guarded:
					t.Errorf("want the guard's error, got stdout %q, stderr %q", stdout, stderr)
				case stack.want == "either" && !answered && !guarded:
					t.Errorf("want %q or the guard's error, got stdout %q, stderr %q", tc.answer, stdout, stderr)
				}
				if tc.name == "rec 600" && stack.kb == 8192 && !strings.Contains(stderr, guardError+"512 nested calls") {
					t.Errorf("on 8 MB the 512-call count stops it, got stderr %q", stderr)
				}
			})
		}
	}
}

// runSwiftOnStack is runSwift with the process's stack limited to kb
// kilobytes, which macOS gives the main thread, and it reports a crash: the
// signal that ended the process, or "" when it exited.
func runSwiftOnStack(t *testing.T, bin, src, entry string, kb int) (string, string, string) {
	t.Helper()
	mod, err := parser.Parse(src)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := typecheck.CheckModule(mod); err != nil {
		t.Fatalf("typecheck: %v", err)
	}
	programJSON, err := json.Marshal(map[string]any{
		"modules": []any{jsserve.SerializeModule(mod)},
		"entry":   entry,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	path := filepath.Join(t.TempDir(), "program.json")
	write(t, path, programJSON)

	// exec replaces the shell, so a signal that ends the core ends the
	// process this test waits for.
	cmd := exec.Command("/bin/sh", "-c", `ulimit -s "$1" || exit 99; shift; exec "$@"`,
		"sh", strconv.Itoa(kb), bin, path, entry)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	if cmd.ProcessState == nil {
		t.Fatalf("running the core: %v", err)
	}
	if cmd.ProcessState.ExitCode() == 99 {
		t.Skipf("cannot set a %d KB stack here: %s", kb, stderr.String())
	}
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return stdout.String(), stderr.String(), ws.Signal().String()
	}
	return stdout.String(), stderr.String(), ""
}
