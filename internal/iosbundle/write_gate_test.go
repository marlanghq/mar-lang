package iosbundle

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"mar/internal/jsserve"
	"mar/internal/parser"
	"mar/internal/typecheck"
)

// The phone's half of internal/jsserve/write_gate_clients_test.go: every
// request the phone sends its own server that can change something passes the
// server's write gate (jsserve.WriteRefusal). Service.call on each verb, a
// DELETE with no body included, the Auth commands and sign-out with no body.
//
// The requests are built by the phone's own code: buildServiceRequest for a
// Service.call's URL and body, and MarHTTP.appRequest, which every one of
// those requests is built with, for the method and headers.
func TestThePhonesWritesPassTheServersGate(t *testing.T) {
	swiftc, err := exec.LookPath("swiftc")
	if err != nil {
		t.Skip("swiftc is not installed")
	}
	if testing.Short() {
		t.Skip("compiles the Swift core; not for -short")
	}
	const src = `module Main exposing (..)


item : { id : Int, name : String }
item =
    { id = 1, name = "a" }


byId : { id : Int }
byId =
    { id = 1 }


nothing : ()
nothing =
    ()
`
	mod, err := parser.Parse(src)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := typecheck.CheckModule(mod); err != nil {
		t.Fatalf("check: %v", err)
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
	pj, err := json.Marshal(map[string]any{"modules": []any{jsserve.SerializeModule(mod)}})
	if err != nil {
		t.Fatal(err)
	}
	progPath := filepath.Join(dir, "program.json")
	if err := os.WriteFile(progPath, pj, 0o644); err != nil {
		t.Fatal(err)
	}

	type sent struct{ method, url, body string }
	var requests []sent
	for _, c := range []struct{ verb, path, value string }{
		{"POST", "/api/items", "item"},
		{"PUT", "/api/items/{id:Int}", "item"},
		{"PATCH", "/api/items/{id:Int}", "item"},
		{"DELETE", "/api/items/{id:Int}", "byId"},
		{"DELETE", "/api/items", "nothing"},
		{"GET", "/api/items/{id:Int}", "byId"},
	} {
		out, err := exec.Command(bin, "--service-request", progPath, c.verb, c.path, "Main."+c.value).CombinedOutput()
		if err != nil {
			t.Fatalf("%s %s: %v\n%s", c.verb, c.path, err, out)
		}
		lines := strings.SplitN(strings.TrimSuffix(string(out), "\n"), "\n", 2)
		if len(lines) != 2 {
			t.Fatalf("driver printed %q", out)
		}
		requests = append(requests, sent{c.verb, lines[0], lines[1]})
	}
	requests = append(requests,
		sent{"POST", "/_auth/request-code", `{"email":"a@x.test"}`},
		sent{"POST", "/_auth/verify-code", `{"code":"123456","email":"a@x.test"}`},
		sent{"POST", "/_auth/logout", ""}, // Auth.logout: no body
	)

	for _, s := range requests {
		args := []string{"--app-request", s.method, "https://example.invalid" + s.url}
		if s.body != "" {
			args = append(args, s.body)
		}
		out, err := exec.Command(bin, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s %s: %v\n%s", s.method, s.url, err, out)
		}
		lines := strings.SplitN(strings.TrimSuffix(string(out), "\n"), "\n", 3)
		if len(lines) != 3 {
			t.Fatalf("driver printed %q", out)
		}
		req, err := http.NewRequest(lines[0], "https://example.invalid"+s.url, strings.NewReader(lines[2]))
		if err != nil {
			t.Fatal(err)
		}
		if lines[1] != "" {
			req.Header.Set("Content-Type", lines[1])
		}
		if status, code := jsserve.WriteRefusal(req); status != 0 {
			t.Errorf("the phone sends %s %s with Content-Type %q; the server refuses it: %d %s",
				lines[0], s.url, lines[1], status, code)
		}
		if lines[2] != s.body {
			t.Errorf("%s %s: the body went out as %q, want %q", s.method, s.url, lines[2], s.body)
		}
	}
}

// The test above holds MarHTTP.appRequest to the gate, which says something
// only if the phone's requests are built with it. A request with a method is
// built in exactly two places: appRequest, for the app's own server, and
// send, the Http.get / Http.post client, which talks to any URL and labels a
// POST as JSON itself. A line belongs to the nearest func declared above it.
func TestEveryPhoneRequestWithAMethodIsBuiltByAppRequest(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("template", "Sources", "*.swift"))
	if err != nil || len(files) == 0 {
		t.Fatalf("the phone's sources: %v", err)
	}
	funcDecl := regexp.MustCompile(`\bfunc\s+(\w+)`)
	found := 0
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		enclosing := ""
		for i, line := range strings.Split(string(src), "\n") {
			if m := funcDecl.FindStringSubmatch(line); m != nil {
				enclosing = m[1]
			}
			if !strings.Contains(line, ".httpMethod =") {
				continue
			}
			found++
			if enclosing != "appRequest" && enclosing != "send" {
				t.Errorf("%s:%d sets a request's method outside appRequest and send: %s\nbuild the request with MarHTTP.appRequest so it carries the JSON header the server requires",
					filepath.Base(f), i+1, strings.TrimSpace(line))
			}
		}
	}
	if found == 0 {
		t.Fatal("no request sets a method: the scan is not reading what it should")
	}
}
