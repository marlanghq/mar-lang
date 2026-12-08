package iosbundle

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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

// The phone's half of ADR 0053: a store belongs to the session it was made in.
// internal/jsserve/store_session_test.go drives the browser's stores through
// the same rule end to end.
//
// The stores live in the app (MarSharedStore.swift needs Observation), so the
// interpreter core runs the rule (MarStoreSession) and the news the network
// gives it (the sign-in and Auth.me answers, through the real MarHTTP);
// HostStubs.swift records what reached the registry. Sign-out, a 401 and the
// protected page's check run through the app around the core, so the test
// reads that each of them tells the registry.
func TestThePhoneStoresFollowTheSession(t *testing.T) {
	swiftc, err := exec.LookPath("swiftc")
	if err != nil {
		t.Skip("swiftc is not installed")
	}
	if testing.Short() {
		t.Skip("compiles the Swift core; not for -short")
	}

	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/_auth/verify-code":
			w.Header().Set("X-Mar-Auth-Token", "TOKEN")
			_, _ = io.WriteString(w, `{"id":7,"email":"ana@example.com"}`)
		case "/_auth/whoami":
			_, _ = io.WriteString(w, `{"id":7,"email":"ana@example.com"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer app.Close()

	const src = `module Main exposing (..)


type alias User =
    { id : Int
    , email : String
    }


type Msg
    = Said String


signedIn : Result Service.Error (Auth.VerifyOutcome User) -> Msg
signedIn r =
    case r of
        Ok (Auth.SignedIn u) ->
            Said ("SignedIn " ++ u.email)

        Ok _ ->
            Said "other"

        Err e ->
            Said (Service.errorToString e)


answered : Result String (Maybe User) -> Msg
answered r =
    case r of
        Ok (Just u) ->
            Said ("Just " ++ u.email)

        Ok Nothing ->
            Said "Nothing"

        Err e ->
            Said e


signIn : Cmd Msg
signIn =
    Auth.verifyCode { email = "ana@example.com", code = "123456" } signedIn


me : Cmd Msg
me =
    Auth.me answered
`
	mod, err := parser.Parse(src)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := typecheck.CheckModule(mod); err != nil {
		t.Fatalf("check: %v", err)
	}
	pj, err := json.Marshal(map[string]any{"modules": []any{jsserve.SerializeModule(mod)}})
	if err != nil {
		t.Fatal(err)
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
	progPath := filepath.Join(dir, "program.json")
	if err := os.WriteFile(progPath, pj, 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("the rule", func(t *testing.T) {
		cases := []struct{ news, want string }{
			// The first answer says which session the stores were made in.
			{"answer:id:1 change:nobody change:nobody change:id:2 change:id:2 answer:id:2 answer:nobody",
				"keep restart keep restart keep keep restart"},
			// A sign-in before any answer: the stores were made in whatever
			// session the app opened with, which is not this new one.
			{"change:id:1 answer:id:1", "restart keep"},
			// So is a sign-out, and a 401.
			{"change:nobody change:nobody", "restart keep"},
			{"answer:nobody change:id:1 change:id:1", "keep restart keep"},
		}
		for _, c := range cases {
			out, err := exec.Command(bin, append([]string{"--store-session"}, strings.Fields(c.news)...)...).CombinedOutput()
			if err != nil {
				t.Fatalf("driver: %v\n%s", err, out)
			}
			if got := strings.TrimSpace(string(out)); got != c.want {
				t.Errorf("%s\n  want: %s\n  got:  %s", c.news, c.want, got)
			}
		}
	})

	t.Run("the network's news", func(t *testing.T) {
		home := filepath.Join(dir, "home")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(bin, "--net", progPath, app.URL, "Main.signIn", "session", "Main.me", "session")
		cmd.Env = append(os.Environ(), "HOME="+home, "CFFIXED_USER_HOME="+home)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("driver: %v\n%s", err, out)
		}
		want := "Main.signIn: SignedIn ana@example.com\nsession: id:7 change\n" +
			"Main.me: Just ana@example.com\nsession: id:7 answer"
		if got := strings.TrimSpace(string(out)); got != want {
			t.Errorf("the stores heard another story of the session\n  want: %q\n  got:  %q", want, got)
		}
	})

	t.Run("the app's news", func(t *testing.T) {
		read := func(name string) string {
			body, err := os.ReadFile(filepath.Join("template", "Sources", name))
			if err != nil {
				t.Fatal(err)
			}
			return string(body)
		}
		for _, c := range []struct{ file, from, to, call, what string }{
			{"MarBuiltins.swift", `MarEffect(tag: "Auth.logout")`, `env.define("authLogout"`,
				"MarSharedRegistry.followSession(nil, answer: false)", "a sign-out"},
			{"MarHTTP.swift", "if status == 401 {", "return\n            }",
				"MarSharedRegistry.followSession(nil, answer: false)", "a 401 from a Service.call"},
			{"ContentView.swift", "let result = await MarHTTP.fetchAuthMe()", "private func unwrapJustUser",
				"MarSharedRegistry.followSession(MarStoreSession.key(ofAnswer: result), answer: true)",
				"the protected page's check"},
		} {
			body := read(c.file)
			start := strings.Index(body, c.from)
			if start < 0 {
				t.Fatalf("%s: %q not found", c.file, c.from)
			}
			end := strings.Index(body[start:], c.to)
			if end < 0 {
				t.Fatalf("%s: %q not found after %q", c.file, c.to, c.from)
			}
			if !strings.Contains(body[start:start+end], c.call) {
				t.Errorf("%s does not tell the stores (%s): %s", c.what, c.file, c.call)
			}
		}
		// Every reply a store's effect gets goes through the era check.
		store := read("MarSharedStore.swift")
		if !regexp.MustCompile(`guard MarSharedRegistry\.eras\[key, default: 0\] == era else \{ return \}`).MatchString(store) {
			t.Error("a store's effect replies without checking that the store has not started over since")
		}
	})
}
