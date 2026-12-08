package jsserve

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mar/internal/parser"
	"mar/internal/typecheck"
)

// The browser checks a response against the call site's type and names the
// position that is wrong the way the server does for a request, however deep
// a recursive type nests: wirePathText renders it only for the error, in
// internal/runtime/wire.go's words. TestWireNamesADeepPosition there has the
// same thread and the same sentence.
func TestTheBrowserNamesADeepPositionAsTheServerDoes(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	src := `module Main exposing (..)

type Comment
    = Comment String (List Comment)

thread : Service () Comment
thread = Service.declare GET "/api/thread"

type Msg
    = GotThread (Result Service.Error Comment)

fetchThread : Cmd Msg
fetchThread = Service.call thread () GotThread
`
	mod, err := parser.Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := typecheck.CheckModule(mod); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	programJSON, err := json.Marshal(map[string]any{"modules": []any{SerializeModule(mod)}})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"__ctor":"Comment","__args":["re",[{"__ctor":"Comment","__args":["re",[{"__ctor":"Comment","__args":[7,[]]}]]}]]}`
	driver := `
const fs = require('fs');
globalThis.fetch = () => Promise.resolve({
  ok: true, status: 200, headers: { get: () => null },
  text: () => Promise.resolve(` + "`" + body + "`" + `),
});
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
globalThis.__marTestRunCmd(program, 'Main.fetchThread')
  .then(v => process.stdout.write(String(v)));
`
	for name, b := range map[string][]byte{"runtime.js": []byte(runtimeJS), "program.json": programJSON, "driver.js": []byte(driver)} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(node, filepath.Join(dir, "driver.js"), filepath.Join(dir, "runtime.js"), filepath.Join(dir, "program.json"))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, stderr.String())
	}
	want := "`.Comment[1][0].Comment[1][0].Comment[0]` should be a string, got a whole number"
	if !strings.Contains(string(out), want) {
		t.Errorf("got:  %s\nwant it to contain: %s", out, want)
	}
}
