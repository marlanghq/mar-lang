package iosbundle

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"mar/internal/jsserve"
	"mar/internal/parser"
	"mar/internal/typecheck"
	"mar/internal/wireparity"
)

// The phone checks a response against the call site's type and names the
// position that is wrong the way the server and the browser do, however deep
// a recursive type nests: MarWire.Path renders it only for the error.
// TestWireNamesADeepPosition (internal/runtime) and
// TestTheBrowserNamesADeepPositionAsTheServerDoes (internal/jsserve) hold the
// other two runtimes to the same thread and the same sentence.
func TestThePhoneNamesADeepPositionAsTheServerDoes(t *testing.T) {
	swiftc, err := exec.LookPath("swiftc")
	if err != nil {
		t.Skip("swiftc is not installed")
	}
	if testing.Short() {
		t.Skip("assembles and compiles the Swift core; not for -short")
	}
	dir := t.TempDir()
	if err := assembleSwiftCore(t, dir); err != nil {
		t.Fatalf("assembling the core: %v", err)
	}
	bin := filepath.Join(dir, "driver")
	build := exec.Command(swiftc, "-o", bin)
	sources, _ := filepath.Glob(filepath.Join(dir, "*.swift"))
	build.Args = append(build.Args, sources...)
	build.Dir = dir
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("swiftc: %v\n%s", err, out)
	}

	src := `module Main exposing (..)

type Comment
    = Comment String (List Comment)

thread : Service () Comment
thread = Service.declare GET "/api/thread"

fetchThread : Cmd (Result Service.Error Comment)
fetchThread = Service.call thread () (\r -> r)
`
	mod, err := parser.Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := typecheck.CheckModule(mod); err != nil {
		t.Fatal(err)
	}
	pj, err := json.Marshal(map[string]any{"modules": []any{jsserve.SerializeModule(mod)}})
	if err != nil {
		t.Fatal(err)
	}
	plan, _ := json.Marshal(map[string]any{
		"values":   []string{},
		"requests": []any{},
		"responses": []any{map[string]any{
			"name":  "thread",
			"body":  `{"__ctor":"Comment","__args":["re",[{"__ctor":"Comment","__args":["re",[{"__ctor":"Comment","__args":[7,[]]}]]}]]}`,
			"shape": wireparity.CallShape(t, pj, "fetchThread"),
		}},
	})
	progPath, planPath := filepath.Join(dir, "program.json"), filepath.Join(dir, "plan.json")
	if err := os.WriteFile(progPath, pj, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(planPath, plan, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "--wire-batch", progPath, planPath)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("driver: %v\n%s", err, stderr.String())
	}
	var out struct {
		Responses map[string]string `json:"responses"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("driver output: %v\n%s", err, raw)
	}
	want := "`.Comment[1][0].Comment[1][0].Comment[0]` should be a string, got a whole number"
	if got := dumpedText(out.Responses["thread"]); !strings.Contains(got, want) {
		t.Errorf("got:  %s\nwant it to contain: %s", got, want)
	}
}

// dumpedText reads back the string a wire dump spells as code points,
// `S[116,104,...]`, so the sentence can be compared as text.
func dumpedText(dump string) string {
	start := strings.Index(dump, "S[")
	if start < 0 {
		return dump
	}
	end := strings.Index(dump[start:], "]")
	if end < 0 {
		return dump
	}
	var b strings.Builder
	for _, n := range strings.Split(dump[start+2:start+end], ",") {
		r, err := strconv.Atoi(n)
		if err != nil {
			return dump
		}
		b.WriteRune(rune(r))
	}
	return b.String()
}
