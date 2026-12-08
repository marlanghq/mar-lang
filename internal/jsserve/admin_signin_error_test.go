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

// The admin panel's sign-in calls hand the page the error the server
// answered with, as Service.call does: the panel tells a refused code
// ("invalid_code") from a server it could not reach, and words each one.
func TestTheAdminSignInHandsThePageTheServersError(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	const src = `module Main exposing (..)


type Msg
    = Said String


said : Result String a -> Msg
said r =
    case r of
        Ok _ ->
            Said "ok"

        Err e ->
            Said ("Err " ++ e)


ask : Cmd Msg
ask =
    Mar.Admin.requestCode { email = "a@b.c" } said


verify : Cmd Msg
verify =
    Mar.Admin.verifyCode { email = "a@b.c", code = "123456" } said


signOut : Cmd Msg
signOut =
    Mar.Admin.signOut said
`
	mod, err := parser.Parse(src)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := typecheck.CheckModule(mod); err != nil {
		t.Fatalf("check: %v", err)
	}
	dir := t.TempDir()
	rt, err := os.ReadFile("runtime.js")
	if err != nil {
		t.Fatal(err)
	}
	pj, err := json.Marshal(map[string]any{"modules": []any{SerializeModule(mod)}})
	if err != nil {
		t.Fatal(err)
	}
	drv := `
const fs = require('fs');
globalThis.window = globalThis; globalThis.document = undefined;
globalThis.localStorage = { getItem: () => null, setItem: () => {} };
globalThis.console = { ...console, warn: () => {} };
const answers = {
  '/_mar/admin/auth/request-code': [400, '{"error":"invalid_email"}'],
  '/_mar/admin/auth/verify-code': [401, '{"error":"invalid_code"}'],
  '/_mar/admin/auth/logout': [500, 'boom'],
};
globalThis.fetch = (url) => {
  const [status, body] = answers[url];
  return Promise.resolve({
    ok: false, status, headers: { get: () => null },
    text: () => Promise.resolve(body),
  });
};
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
(async () => {
  const out = [];
  for (const name of ['Main.ask', 'Main.verify', 'Main.signOut']) {
    out.push(await globalThis.__marTestRunCmd(program, name));
  }
  process.stdout.write(out.join('\n'));
})();
`
	for name, data := range map[string][]byte{"runtime.js": rt, "program.json": pj, "driver.js": []byte(drv)} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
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
	want := "Said (\"Err invalid_email\")\nSaid (\"Err invalid_code\")\nSaid (\"Err boom\")"
	if got := strings.TrimSpace(string(out)); got != want {
		t.Errorf("the page was handed\n%s\nwant\n%s", got, want)
	}
}
