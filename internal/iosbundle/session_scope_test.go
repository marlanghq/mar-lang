package iosbundle

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mar/internal/jsserve"
	"mar/internal/parityfixture"
	"mar/internal/parser"
	"mar/internal/typecheck"
)

// The phone's session goes to the app's own server and nowhere else, and the
// Keychain is the only place the phone keeps it.
//
// The real builtins run in the Swift core (tools/swiftcore, mode --net)
// through URLSession against two local servers, so what each server receives
// is what a phone sends:
//
//   - Http.get / Http.post to another origin (another port, or another host
//     on the same port) carry no Authorization header. The browser sends its
//     cookie same-origin only, and the server accepts a Bearer from anyone,
//     so a Bearer sent to another origin hands that origin the session.
//   - Http.get / Http.post with a root-relative URL ("/levels.json", a file
//     in public/) go to the app's server, with the session, as the browser
//     resolves them relative to the page; a scheme-relative one ("//host/x")
//     goes to that host, and is another origin when the host is.
//   - Service.call keeps to the app's server for every value of a path param
//     (parityfixture.ServicePathCases, which the browser is held to as well).
//   - Sign-in stores no cookie, and a cookie in the shared jar is not sent,
//     by Http.*, Service.call or the Auth requests. The server sets a
//     mar_session cookie on sign-in and accepts it when no Bearer comes, so
//     a jar holding it would sign the person back in after a sign-out whose
//     POST failed.
//   - Sign-out removes a session cookie left in the shared jar, and so does
//     launch (MarHTTP.forgetSessionCookies; TestLaunchForgetsSessionCookies
//     holds AppViewModel to calling it).
func TestThePhoneGivesItsSessionOnlyToItsServer(t *testing.T) {
	swiftc, err := exec.LookPath("swiftc")
	if err != nil {
		t.Skip("swiftc is not installed")
	}
	if testing.Short() {
		t.Skip("compiles the Swift core; not for -short")
	}

	const token = "SESSION-TOKEN-FROM-SIGN-IN"
	const oldCookie = "OLD-COOKIE-TOKEN" // what the driver's old-cookie step stores
	type seen struct{ Method, Host, URI, Auth, Cookie string }
	var mu sync.Mutex
	var log []seen
	record := func(r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		log = append(log, seen{r.Method, r.Host, r.RequestURI, r.Header.Get("Authorization"), r.Header.Get("Cookie")})
	}
	ok := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `"ok"`)
	}
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(r)
		switch r.URL.Path {
		case "/_auth/verify-code":
			// What internal/jsserve answers a sign-in with: the token both as
			// a persistent cookie, for browsers, and in a header, for phones.
			http.SetCookie(w, &http.Cookie{Name: "mar_session", Value: token, Path: "/",
				Expires: time.Now().Add(24 * time.Hour), MaxAge: 86400, HttpOnly: true})
			w.Header().Set("X-Mar-Auth-Token", token)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":1,"email":"ana@example.com"}`)
		case "/_auth/whoami":
			// The server's rule (extractSessionToken): the Bearer, else the
			// cookie.
			in := r.Header.Get("Authorization") == "Bearer "+token
			if c, err := r.Cookie("mar_session"); err == nil && (c.Value == token || c.Value == oldCookie) {
				in = true
			}
			w.Header().Set("Content-Type", "application/json")
			if in {
				_, _ = io.WriteString(w, `{"id":1,"email":"ana@example.com"}`)
			} else {
				_, _ = io.WriteString(w, `null`)
			}
		case "/_auth/logout":
			// A sign-out whose POST does not get through: the server deletes
			// nothing and clears no cookie.
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		default:
			ok(w)
		}
	}))
	defer app.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(r)
		ok(w)
	}))
	defer other.Close()
	appHost := strings.TrimPrefix(app.URL, "http://")
	otherHost := strings.TrimPrefix(other.URL, "http://")
	// The same server under another name: the same port, another origin.
	aliasHost := "localhost:" + appHost[strings.LastIndex(appHost, ":")+1:]

	src := parityfixture.ServicePathProgram() + `

type alias User =
    { id : Int
    , email : String
    }


said : Result String String -> Msg
said r =
    case r of
        Ok body ->
            Said ("Ok " ++ body)

        Err e ->
            Said ("Err " ++ e)


signedIn : Result Service.Error (Auth.VerifyOutcome User) -> Msg
signedIn r =
    case r of
        Ok (Auth.SignedIn u) ->
            Said ("SignedIn " ++ u.email)

        Ok Auth.WrongCode ->
            Said "WrongCode"

        Ok Auth.TooManyAttempts ->
            Said "TooManyAttempts"

        Err e ->
            Said (Service.errorToString e)


signIn : Cmd Msg
signIn =
    Auth.verifyCode { email = "ana@example.com", code = "123456" } signedIn


getOwn : Cmd Msg
getOwn =
    Http.get "http://` + appHost + `/own" said


getOtherPort : Cmd Msg
getOtherPort =
    Http.get "http://` + otherHost + `/third-party" said


postOtherPort : Cmd Msg
postOtherPort =
    Http.post "http://` + otherHost + `/third-party" "{}" said


getOtherHost : Cmd Msg
getOtherHost =
    Http.get "http://` + aliasHost + `/other-name" said


getRootRelative : Cmd Msg
getRootRelative =
    Http.get "/levels.json" said


postRootRelative : Cmd Msg
postRootRelative =
    Http.post "/levels.json" "{}" said


getSchemeRelative : Cmd Msg
getSchemeRelative =
    Http.get "//` + aliasHost + `/scheme-relative" said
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

	steps := []string{
		"Main.signIn", "jar",
		// A session cookie in the shared jar from here on: a request that
		// went through URLSession.shared instead of MarHTTP.session would
		// carry it, to the app's server and to the other servers alike.
		"old-cookie",
		"Main.getOwn", "Main.getOtherPort", "Main.postOtherPort", "Main.getOtherHost",
		"Main.getRootRelative", "Main.postRootRelative", "Main.getSchemeRelative",
	}
	for i := range parityfixture.ServicePathCases {
		steps = append(steps, "Main."+parityfixture.ServicePathCall(i))
	}
	steps = append(steps,
		// Sign-out on the phone when its POST never arrives: the token
		// leaves the Keychain, and that has to be the end of the session.
		"drop-token", "whoami",
		// A cookie a version of the app that kept cookies left behind.
		"old-cookie", "whoami",
		// Sign in again and sign out, the POST failing: the cookie goes too.
		"Main.signIn", "logout", "jar", "whoami",
		// Launch removes it as well.
		"old-cookie", "forget", "jar")
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, append([]string{"--net", progPath, app.URL}, steps...)...)
	// The shared cookie jar of a command-line process is a file under its
	// home folder; keep it in the test's folder.
	cmd.Env = append(os.Environ(), "HOME="+home, "CFFIXED_USER_HOME="+home)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("driver: %v\n%s", err, out)
	}
	printed := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	mu.Lock()
	got := append([]seen(nil), log...)
	mu.Unlock()

	// What the phone printed, in order.
	want := []string{
		"Main.signIn: SignedIn ana@example.com",
		"jar: ",
		"Main.getOwn: Ok \"ok\"",
		"Main.getOtherPort: Ok \"ok\"",
		"Main.postOtherPort: Ok \"ok\"",
		"Main.getOtherHost: Ok \"ok\"",
		"Main.getRootRelative: Ok \"ok\"",
		"Main.postRootRelative: Ok \"ok\"",
		"Main.getSchemeRelative: Ok \"ok\"",
	}
	for i, c := range parityfixture.ServicePathCases {
		if c.Refused != "" {
			want = append(want, "Main."+parityfixture.ServicePathCall(i)+": ServerError "+c.Refused)
		} else {
			want = append(want, "Main."+parityfixture.ServicePathCall(i)+": Ok ok")
		}
	}
	want = append(want,
		"whoami: Nothing",
		"whoami: Nothing",
		"Main.signIn: SignedIn ana@example.com",
		"jar: ",
		"whoami: Nothing",
		"jar: ")
	if strings.Join(printed, "\n") != strings.Join(want, "\n") {
		t.Errorf("the phone answered\n  %s\nwant\n  %s", strings.Join(printed, "\n  "), strings.Join(want, "\n  "))
	}

	// What reached the servers. No request carries a cookie: the phone keeps
	// none and sends none. The Bearer goes to the app's server and only there.
	sawPath := map[string]seen{}
	var whoamis, logouts []seen
	for _, s := range got {
		if s.Cookie != "" {
			t.Errorf("%s http://%s%s carried the cookie %q", s.Method, s.Host, s.URI, s.Cookie)
		}
		if s.Host != appHost && s.Auth != "" {
			t.Errorf("%s http://%s%s carried %q to a server that is not the app's", s.Method, s.Host, s.URI, s.Auth)
		}
		switch {
		case s.URI == "/_auth/whoami":
			whoamis = append(whoamis, s)
		case s.URI == "/_auth/logout":
			logouts = append(logouts, s)
		case s.Host == appHost:
			sawPath[s.URI] = s
		}
	}
	if s, ok := sawPath["/own"]; !ok || s.Auth != "Bearer "+token {
		t.Errorf("Http.get to the app's own server should carry the session, got %+v", s)
	}
	var relative, schemeRelative []seen
	for _, s := range got {
		switch s.URI {
		case "/levels.json":
			relative = append(relative, s)
		case "/scheme-relative":
			schemeRelative = append(schemeRelative, s)
		}
	}
	if len(relative) != 2 || relative[0].Method != "GET" || relative[1].Method != "POST" {
		t.Errorf("Http.get and Http.post to /levels.json should reach the app's server once each, it saw %+v", relative)
	}
	for _, s := range relative {
		if s.Host != appHost || s.Auth != "Bearer "+token {
			t.Errorf("%s /levels.json should go to the app's server with the session, got %+v", s.Method, s)
		}
	}
	if len(schemeRelative) != 1 || schemeRelative[0].Host != aliasHost || schemeRelative[0].Auth != "" {
		t.Errorf("Http.get //%s/scheme-relative should reach %s once, without the session, got %+v",
			aliasHost, aliasHost, schemeRelative)
	}
	for _, from := range []string{otherHost, aliasHost} {
		found := false
		for _, s := range got {
			found = found || s.Host == from
		}
		if !found {
			t.Errorf("nothing reached %s; the cross-origin cases did not run", from)
		}
	}
	for _, c := range parityfixture.ServicePathCases {
		if c.Refused != "" {
			continue
		}
		if s, ok := sawPath[c.Path]; !ok || s.Auth != "Bearer "+token {
			t.Errorf("owner %q: want %s on the app's server, with the session; got %+v", c.Owner, c.Path, s)
		}
	}
	for _, s := range got {
		if strings.Contains(s.URI, "evil.invalid") && !strings.HasPrefix(s.URI, "/") {
			t.Errorf("a request left for %s", s.URI)
		}
	}
	for _, s := range whoamis {
		if s.Auth != "" {
			t.Errorf("whoami after sign-out carried %q", s.Auth)
		}
	}
	if len(whoamis) != 3 {
		t.Errorf("want 3 whoami requests, the server saw %d", len(whoamis))
	}
	if len(logouts) != 1 || logouts[0].Auth != "Bearer "+token {
		t.Errorf("sign-out should POST once with the session so the server can end it, got %+v", logouts)
	}
}

// Whom the phone gives its session: the server's origin, and only it. A
// missing port is the scheme's default, and scheme and host are compared
// without case, as a browser compares origins.
func TestThePhoneKnowsItsServersOrigin(t *testing.T) {
	swiftc, err := exec.LookPath("swiftc")
	if err != nil {
		t.Skip("swiftc is not installed")
	}
	if testing.Short() {
		t.Skip("compiles the Swift core; not for -short")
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
	cases := []struct {
		server string
		urls   map[string]bool
	}{
		{"https://app.example.com", map[string]bool{
			"https://app.example.com/services/x":            true,
			"https://APP.example.com:443/x":                 true,
			"HTTPS://app.example.com/x?q=1":                 true,
			"http://app.example.com/x":                      false,
			"https://app.example.com:8443/x":                false,
			"https://api.example.com/x":                     false,
			"https://app.example.com.evil.example/x":        false,
			"https://evil.example/?https://app.example.com": false,
			"https://app.example.com@evil.example/x":        false,
		}},
		{"http://localhost:3000", map[string]bool{
			"http://localhost:3000/_auth/whoami": true,
			"http://localhost/x":                 false,
			"http://127.0.0.1:3000/x":            false,
			"http://localhost:3001/x":            false,
		}},
		{"http://192.168.0.12:80", map[string]bool{
			"http://192.168.0.12/x":    true,
			"http://192.168.0.12:80/x": true,
		}},
	}
	for _, c := range cases {
		args := []string{"--server-origin", c.server}
		for u := range c.urls {
			args = append(args, u)
		}
		out, err := exec.Command(bin, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("driver: %v\n%s", err, out)
		}
		// One answer per URL, each "true" or "false": a URL the driver
		// skipped, or one it answered twice, is a failure too.
		answered := map[string]int{}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			u, got, _ := strings.Cut(line, " ")
			want, asked := c.urls[u]
			switch {
			case !asked:
				t.Errorf("server %s: the phone answered %q, a URL it was not asked about", c.server, line)
			case got != "true" && got != "false":
				t.Errorf("server %s, URL %s: the phone says %q, want true or false", c.server, u, got)
			case (got == "true") != want:
				t.Errorf("server %s, URL %s: the phone says %s, want %v", c.server, u, got, want)
			}
			answered[u]++
		}
		for u := range c.urls {
			if n := answered[u]; n != 1 {
				t.Errorf("server %s, URL %s: answered %d times, want once", c.server, u, n)
			}
		}
	}
}

// Launch removes a session cookie left in the shared jar. AsyncImage (UI.image)
// sends whatever that jar holds, so a cookie a version of the app that kept
// cookies stored there is still a copy of a session that sign-out cannot
// reach, until something deletes it. AppViewModel.init is app-only code that
// the core harness above cannot run, so this reads it: the call has to be in
// the initializer's own body, outside a comment.
func TestLaunchForgetsSessionCookies(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("template", "Sources", "AppViewModel.swift"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	start := strings.Index(src, "\n    init() {\n")
	if start < 0 {
		t.Fatal("AppViewModel.swift has no `init() {` at the class's indentation")
	}
	body := src[start:]
	// The initializer ends at the first brace back at its own indentation.
	end := strings.Index(body, "\n    }\n")
	if end < 0 {
		t.Fatal("the end of AppViewModel.init was not found")
	}
	body = body[:end]
	if !containsStatement(body, "MarHTTP.forgetSessionCookies()") {
		t.Error("AppViewModel.init does not call MarHTTP.forgetSessionCookies().\n" +
			"  symptom: a session cookie an earlier version of the app left in the shared jar " +
			"stays there, and AsyncImage keeps sending it after sign-out.")
	}
}
