package iosbundle

import (
	"strconv"
	"strings"
	"testing"
)

// The phone's half of the tail-call rule (the server's is
// internal/runtime/tail_call_test.go, the browser's internal/jsserve). A
// function that calls itself in tail position goes around without nesting, so
// neither maxCallDepth (512) nor the thread's stack sees it; maxTailRounds
// stops one that never ends, at the same million as the other two. Calls to
// another function, and calls through a pipe, still nest and still meet
// maxCallDepth.
func TestThePhoneRunsATailLoopAndStopsOneThatNeverEnds(t *testing.T) {
	bin := buildHeadlessSwift(t)
	loop := func(n int) string {
		return "module M exposing (answer)\n\n\ngo : Int -> Int -> Int\ngo acc n =\n" +
			"    if n == 0 then\n        acc\n\n    else\n        go (acc + 1) (n - 1)\n\n\n" +
			"answer : String\nanswer =\n    String.fromInt (go 0 " + strconv.Itoa(n) + ")\n"
	}
	nests := func(body string) string {
		return "module M exposing (answer)\n\n\nhop : Int -> Int\nhop m =\n    go m\n\n\n" +
			"go : Int -> Int\ngo n =\n    " + body + "\n\n\nanswer : String\nanswer =\n    String.fromInt (go 1000)\n"
	}
	for _, tc := range []struct{ name, src, want, wantErr string }{
		{"a million rounds", loop(1_000_000), "1000000", ""},
		{"one round more", loop(1_000_001), "", "too much recursion: a function called itself in tail position more than 1000000 times"},
		{"a tail call to another function", nests("if n == 0 then 0 else hop (n - 1)"), "", "too much recursion: more than 512 nested calls"},
		{"a pipe", nests("if n == 0 then 0 else (n - 1) |> go"), "", "too much recursion: more than 512 nested calls"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr := runSwift(t, bin, tc.src, "M.answer")
			if tc.wantErr != "" {
				if !strings.Contains(stderr, tc.wantErr) {
					t.Fatalf("want %q, got stdout %q stderr:\n%s", tc.wantErr, stdout, stderr)
				}
				return
			}
			if got := strings.TrimSpace(stdout); got != tc.want {
				t.Fatalf("got %q, want %q; stderr:\n%s", got, tc.want, stderr)
			}
		})
	}
}
