package jsserve

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mar/internal/parser"
	"mar/internal/runtime"
	"mar/internal/typecheck"
)

// Every request the browser runtime sends that can change something passes
// the server's write gate (refuseUnsafeWrite): Service.call on each verb, a
// DELETE with no body included, the Auth commands, sign-out with no body, the
// admin panel's sign-in, and Http.post to the app's own server, as on the
// iPhone. Each request is read off a stubbed fetch, headers
// and all, and handed to the server; a client that left the header out would
// be refused with 415 here, as it would be in production.
//
// The phone's half is internal/iosbundle/write_gate_test.go.
func TestTheBrowsersWritesPassTheServersGate(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	const src = `module Main exposing (..)


type Msg
    = Got (Result Service.Error ())
    | Requested (Result Service.Error Auth.RequestOutcome)
    | Verified (Result Service.Error (Auth.VerifyOutcome { id : Int, email : String }))
    | Out (Result String ())
    | Admin (Result String ())
    | Raw (Result String String)


create : Service { name : String } ()
create =
    Service.declare POST "/api/items"


rename : Service { id : Int, name : String } ()
rename =
    Service.declare PUT "/api/items/{id:Int}"


touch : Service { id : Int, name : String } ()
touch =
    Service.declare PATCH "/api/items/{id:Int}"


remove : Service { id : Int } ()
remove =
    Service.declare DELETE "/api/items/{id:Int}"


clear : Service () ()
clear =
    Service.declare DELETE "/api/items"


list : Service () ()
list =
    Service.declare GET "/api/items"


postIt : Cmd Msg
postIt =
    Service.call create { name = "a" } Got


putIt : Cmd Msg
putIt =
    Service.call rename { id = 1, name = "b" } Got


patchIt : Cmd Msg
patchIt =
    Service.call touch { id = 1, name = "c" } Got


deleteIt : Cmd Msg
deleteIt =
    Service.call remove { id = 1 } Got


deleteAll : Cmd Msg
deleteAll =
    Service.call clear () Got


getIt : Cmd Msg
getIt =
    Service.call list () Got


requestCode : Cmd Msg
requestCode =
    Auth.requestCode { email = "a@x.test" } Requested


verifyCode : Cmd Msg
verifyCode =
    Auth.verifyCode { email = "a@x.test", code = "123456" } Verified


signOut : Cmd Msg
signOut =
    Auth.logout Out


adminRequestCode : Cmd Msg
adminRequestCode =
    Mar.Admin.requestCode { email = "admin@x.test" } Admin


adminSignOut : Cmd Msg
adminSignOut =
    Mar.Admin.signOut Admin


rawPost : Cmd Msg
rawPost =
    Http.post "/api/items" "{\"name\":\"d\"}" Raw


rawPostFullAddress : Cmd Msg
rawPostFullAddress =
    Http.post "http://app.test/api/items" "{\"name\":\"e\"}" Raw


rawPostElsewhere : Cmd Msg
rawPostElsewhere =
    Http.post "https://hooks.example.test/in" "hello" Raw
`
	mod, err := parser.Parse(src)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := typecheck.CheckModule(mod); err != nil {
		t.Fatalf("check: %v", err)
	}
	pj, err := json.Marshal(map[string]any{"modules": []any{SerializeModule(mod)}})
	if err != nil {
		t.Fatal(err)
	}
	rt, err := os.ReadFile("runtime.js")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, b := range map[string][]byte{
		"runtime.js":   rt,
		"program.json": pj,
		// The fetch stub never settles: what matters is the request, and
		// nothing after it runs.
		"driver.js": []byte(`
const fs = require('fs');
const asked = [];
globalThis.window = globalThis; globalThis.document = undefined;
// The page the program runs on: Http.post compares a URL with it.
globalThis.location = new URL('http://app.test/notes');
globalThis.fetch = (url, init) => {
  init = init || {};
  asked.push({ url, method: init.method || 'GET', headers: init.headers || {},
               body: init.body == null ? '' : String(init.body) });
  return new Promise(() => {});
};
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
for (const name of process.argv.slice(4)) {
  const before = asked.length;
  try { globalThis.__marEvalRaw(program, name).run(); } catch (e) { /* no page to deliver to */ }
  if (asked.length === before) asked.push({ name, missing: true });
}
process.stdout.write(JSON.stringify(asked));
`),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	names := []string{"postIt", "putIt", "patchIt", "deleteIt", "deleteAll", "getIt",
		"requestCode", "verifyCode", "signOut", "adminRequestCode", "adminSignOut",
		"rawPost", "rawPostFullAddress", "rawPostElsewhere"}
	args := []string{filepath.Join(dir, "driver.js"), filepath.Join(dir, "runtime.js"), filepath.Join(dir, "program.json")}
	for _, n := range names {
		args = append(args, "Main."+n)
	}
	cmd := exec.Command(node, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("node: %v\n%s%s", err, out, stderr.String())
	}
	var asked []struct {
		Name, URL, Method, Body string
		Headers                 map[string]string
		Missing                 bool
	}
	if err := json.Unmarshal(out, &asked); err != nil {
		t.Fatalf("driver output %q: %v", out, err)
	}
	if len(asked) != len(names) {
		t.Fatalf("%d requests for %d commands: %s", len(asked), len(names), out)
	}

	// The service routes the program declares, answering 200 with the
	// request they were handed. The framework endpoints are represented by
	// the gate in front of them.
	routes := []runtime.Value{
		echoService("POST", "/api/items"),
		echoService("PUT", "/api/items/{id:Int}"),
		echoService("PATCH", "/api/items/{id:Int}"),
		echoService("DELETE", "/api/items/{id:Int}"),
		echoService("DELETE", "/api/items"),
		echoService("GET", "/api/items"),
	}
	framework := jsonWrites(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })

	for i, a := range asked {
		if a.Missing {
			t.Errorf("%s sent no request", names[i])
			continue
		}
		if names[i] == "rawPostElsewhere" {
			// Another server gets the browser's default, a request that
			// needs no CORS preflight there.
			if ct := a.Headers["Content-Type"]; ct != "" {
				t.Errorf("Http.post to another server said Content-Type %q", ct)
			}
			continue
		}
		if a.URL == "http://app.test/api/items" {
			a.URL = "/api/items"
		}
		r := httptest.NewRequest(a.Method, a.URL, strings.NewReader(a.Body))
		for k, v := range a.Headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		if strings.HasPrefix(a.URL, "/_") {
			framework(w, r)
		} else if !dispatchBackend(routes, r.URL.Path, w, r) {
			t.Errorf("%s: %s %s matched no route", names[i], a.Method, a.URL)
			continue
		}
		if w.Code != http.StatusOK {
			t.Errorf("%s: the browser sent %s %s with headers %v; the server answered %d %s",
				names[i], a.Method, a.URL, a.Headers, w.Code, strings.TrimSpace(w.Body.String()))
		}
	}
}
