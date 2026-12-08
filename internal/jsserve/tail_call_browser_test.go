package jsserve

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"mar/internal/parser"
	"mar/internal/typecheck"
)

// The browser's half of the tail-call rule (the server's is
// internal/runtime/tail_call_test.go, the phone's internal/iosbundle). A
// function that calls itself in tail position goes around without nesting, so
// MAX_CALL_DEPTH (512) never sees it; MAX_TAIL_ROUNDS stops one that never
// ends, at the same million as the other two. Calls to another function, and
// calls through a pipe, still nest and still meet MAX_CALL_DEPTH.
func TestTheBrowserRunsATailLoopAndStopsOneThatNeverEnds(t *testing.T) {
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	loop := func(n int) string {
		return "module M exposing (answer)\n\n\ngo : Int -> Int -> Int\ngo acc n =\n" +
			"    if n == 0 then\n        acc\n\n    else\n        go (acc + 1) (n - 1)\n\n\n" +
			"answer : Int\nanswer =\n    go 0 " + strconv.Itoa(n) + "\n"
	}
	nests := func(body string) string {
		return "module M exposing (answer)\n\n\nhop : Int -> Int\nhop m =\n    go m\n\n\n" +
			"go : Int -> Int\ngo n =\n    " + body + "\n\n\nanswer : Int\nanswer =\n    go 1000\n"
	}
	for _, tc := range []struct{ name, src, want, wantErr string }{
		{"a million rounds", loop(1_000_000), "1000000", ""},
		{"one round more", loop(1_000_001), "", "too much recursion: a function called itself in tail position more than 1000000 times"},
		{"a tail call to another function", nests("if n == 0 then 0 else hop (n - 1)"), "", "too much recursion: more than 512 nested calls"},
		{"a pipe", nests("if n == 0 then 0 else (n - 1) |> go"), "", "too much recursion: more than 512 nested calls"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, stderr := evalInNode(t, nodePath, tc.src, "M.answer")
			if tc.wantErr != "" {
				if !strings.Contains(stderr, tc.wantErr) {
					t.Fatalf("want %q, got stdout %q stderr:\n%s", tc.wantErr, out, stderr)
				}
				return
			}
			if out != tc.want {
				t.Fatalf("got %q, want %q; stderr:\n%s", out, tc.want, stderr)
			}
		})
	}
}

// evalInNode is runInNode for a program that may fail: it returns what the
// value rendered to, or the error the runtime threw, instead of stopping the
// test.
func evalInNode(t *testing.T, nodePath, src, qualified string) (string, string) {
	t.Helper()
	mod, err := parser.Parse(src)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := typecheck.CheckModule(mod); err != nil {
		t.Fatalf("typecheck: %v", err)
	}
	dir := t.TempDir()
	programJSON, err := json.Marshal(map[string]any{"modules": []any{SerializeModule(mod)}})
	if err != nil {
		t.Fatal(err)
	}
	driver := `
const fs = require('fs');
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
try {
  process.stdout.write(String(globalThis.__marEvalValue(program, '` + qualified + `')));
} catch (e) {
  process.stderr.write(String(e && e.message || e));
}
`
	for name, body := range map[string][]byte{"runtime.js": []byte(runtimeJS), "program.json": programJSON, "driver.js": []byte(driver)} {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(nodePath, filepath.Join(dir, "driver.js"),
		filepath.Join(dir, "runtime.js"), filepath.Join(dir, "program.json"))
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("node: %v\n%s", err, stderr.String())
	}
	return strings.Trim(strings.TrimSpace(stdout.String()), `"`), stderr.String()
}
