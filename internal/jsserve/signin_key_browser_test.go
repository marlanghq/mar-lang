package jsserve

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"mar/internal/parser"
	"mar/internal/typecheck"
)

// The browser sends one key with every request to a sign-in door, at the
// app's door and the admin panel's, and keeps it across a reload: a code
// answers only to the key it was asked for with (auth.CheckCode), so a key
// that changed between asking and guessing would refuse its owner's right
// code.
func TestTheBrowserSendsOneSignInKeyAndKeepsIt(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	const src = `module Main exposing (..)


type alias User =
    { id : Int, email : String }


type Msg
    = Got String


verified : Result Service.Error (Auth.VerifyOutcome User) -> Msg
verified _ =
    Got "verified"


ask : Cmd Msg
ask =
    Auth.requestCode { email = "a@b.c" } (\_ -> Got "asked")


verify : Cmd Msg
verify =
    Auth.verifyCode { email = "a@b.c", code = "123456" } verified


adminAsk : Cmd Msg
adminAsk =
    Mar.Admin.requestCode { email = "a@b.c" } (\_ -> Got "admin asked")


adminVerify : Cmd Msg
adminVerify =
    Mar.Admin.verifyCode { email = "a@b.c", code = "123456" } (\_ -> Got "admin verified")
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
	for name, data := range map[string][]byte{"runtime.js": rt, "program.json": pj} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// One page load: the four requests, then what localStorage holds. The
	// storage is handed in, and handed back, so a second load can start
	// from what the first left.
	drv := `
const fs = require('fs');
globalThis.window = globalThis; globalThis.document = undefined;
const stored = new Map(Object.entries(JSON.parse(process.argv[4])));
globalThis.localStorage = process.argv[5] === 'refused' ? {
  getItem: () => { throw new Error('SecurityError'); },
  setItem: () => { throw new Error('SecurityError'); },
} : {
  getItem: (k) => stored.has(k) ? stored.get(k) : null,
  setItem: (k, v) => { stored.set(k, String(v)); },
};
const sent = [];
globalThis.fetch = (url, init) => {
  sent.push({ url, key: (init.headers || {})['X-Mar-Sign-In-Key'] || null });
  return Promise.resolve({
    ok: true, status: 200, headers: { get: () => null },
    text: () => Promise.resolve('{"id":1,"email":"a@b.c"}'),
  });
};
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
(async () => {
  for (const name of ['Main.ask', 'Main.verify', 'Main.adminAsk', 'Main.adminVerify']) {
    await globalThis.__marTestRunCmd(program, name);
  }
  process.stdout.write(JSON.stringify({ sent, stored: Object.fromEntries(stored) }));
})();
`
	if err := os.WriteFile(filepath.Join(dir, "driver.js"), []byte(drv), 0o644); err != nil {
		t.Fatal(err)
	}
	type load struct {
		Sent []struct {
			URL string `json:"url"`
			Key string `json:"key"`
		} `json:"sent"`
		Stored map[string]string `json:"stored"`
	}
	pageLoadWith := func(stored map[string]string, storage string) load {
		t.Helper()
		in, _ := json.Marshal(stored)
		cmd := exec.Command(node, filepath.Join(dir, "driver.js"),
			filepath.Join(dir, "runtime.js"), filepath.Join(dir, "program.json"), string(in), storage)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("node: %v\n%s", err, stderr.String())
		}
		var l load
		if err := json.Unmarshal(out, &l); err != nil {
			t.Fatalf("driver output %s: %v", out, err)
		}
		return l
	}
	pageLoad := func(stored map[string]string) load {
		t.Helper()
		return pageLoadWith(stored, "kept")
	}

	first := pageLoad(map[string]string{})
	wantPaths := []string{"/_auth/request-code", "/_auth/verify-code", "/_mar/admin/auth/request-code", "/_mar/admin/auth/verify-code"}
	if len(first.Sent) != len(wantPaths) {
		t.Fatalf("sent %+v, want the four sign-in requests", first.Sent)
	}
	key := first.Sent[0].Key
	if !regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`).MatchString(key) {
		t.Fatalf("the key %q is not 32 random bytes in base64url", key)
	}
	for i, s := range first.Sent {
		if s.URL != wantPaths[i] || s.Key != key {
			t.Errorf("request %d: %s with key %q, want %s with %q", i, s.URL, s.Key, wantPaths[i], key)
		}
	}
	if first.Stored["mar-sign-in-key"] != key {
		t.Errorf("localStorage holds %v, want the key", first.Stored)
	}

	reloaded := pageLoad(first.Stored)
	for i, s := range reloaded.Sent {
		if s.Key != key {
			t.Errorf("after a reload, request %d carries %q, want the same key %q", i, s.Key, key)
		}
	}

	other := pageLoad(map[string]string{})
	if other.Sent[0].Key == key {
		t.Error("another browser made the same key")
	}

	// Where storage is refused, the page still uses one key throughout.
	refused := pageLoadWith(map[string]string{}, "refused")
	for i, s := range refused.Sent {
		if s.Key == "" || s.Key != refused.Sent[0].Key {
			t.Errorf("with storage refused, request %d carries %q, want %q", i, s.Key, refused.Sent[0].Key)
		}
	}
}
