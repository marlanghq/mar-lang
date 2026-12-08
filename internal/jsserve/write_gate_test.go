package jsserve

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mar/internal/runtime"
)

// Login CSRF and its siblings (S3 in docs/security-review-2026-12-03.md).
// A request that can change something has to say it is JSON, and a request
// the browser marks cross-site is refused: see refuseUnsafeWrite.

// The rule itself, header by header.
func TestAWriteHasToSayItIsJSON(t *testing.T) {
	ok := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }
	cases := []struct {
		name, method  string
		contentType   []string
		fetchSite     string
		want          int
		wantError     string
		authorization string
	}{
		{"GET needs nothing", "GET", nil, "", 200, "", ""},
		{"HEAD needs nothing", "HEAD", nil, "", 200, "", ""},
		{"a cross-site GET is a link", "GET", nil, "cross-site", 200, "", ""},
		{"POST JSON", "POST", []string{"application/json"}, "", 200, "", ""},
		{"POST JSON with a charset", "POST", []string{"application/json; charset=utf-8"}, "", 200, "", ""},
		{"POST JSON in capitals", "POST", []string{"Application/JSON"}, "", 200, "", ""},
		{"POST from the same origin", "POST", []string{"application/json"}, "same-origin", 200, "", ""},
		{"POST from a sibling subdomain, as JSON", "POST", []string{"application/json"}, "same-site", 200, "", ""},
		{"POST typed in the address bar", "POST", []string{"application/json"}, "none", 200, "", ""},
		{"DELETE with no body, saying JSON", "DELETE", []string{"application/json"}, "", 200, "", ""},
		{"a text/plain form", "POST", []string{"text/plain"}, "", 415, "json_required", ""},
		{"a urlencoded form", "POST", []string{"application/x-www-form-urlencoded"}, "", 415, "json_required", ""},
		{"a multipart form", "POST", []string{"multipart/form-data; boundary=x"}, "", 415, "json_required", ""},
		{"no Content-Type", "POST", nil, "", 415, "json_required", ""},
		{"a DELETE with no Content-Type", "DELETE", nil, "", 415, "json_required", ""},
		{"PUT text/plain", "PUT", []string{"text/plain"}, "", 415, "json_required", ""},
		{"PATCH text/plain", "PATCH", []string{"text/plain;charset=UTF-8"}, "", 415, "json_required", ""},
		{"a look-alike type", "POST", []string{"application/jsonp"}, "", 415, "json_required", ""},
		{"text/json", "POST", []string{"text/json"}, "", 415, "json_required", ""},
		{"two Content-Types", "POST", []string{"application/json", "text/plain"}, "", 415, "json_required", ""},
		{"JSON marked cross-site", "POST", []string{"application/json"}, "cross-site", 403, "cross_site_request", ""},
		{"a form marked cross-site", "POST", []string{"text/plain"}, "cross-site", 403, "cross_site_request", ""},
		// A bearer token is set by the app itself, never by a browser on its
		// own: the iPhone app's requests, from this Mar or an earlier one.
		{"a DELETE with a bearer token", "DELETE", nil, "", 200, "", "Bearer tok"},
		{"sign-out with a bearer token", "POST", nil, "", 200, "", "bearer tok"},
		{"a bearer token with no token", "POST", nil, "", 415, "json_required", "Bearer "},
		{"Basic credentials, which a browser sends on its own", "POST", []string{"text/plain"}, "", 415, "json_required", "Basic dXNlcjpwYXNz"},
		{"a bearer token marked cross-site", "POST", nil, "cross-site", 403, "cross_site_request", "Bearer tok"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(c.method, "/x", strings.NewReader(`{}`))
			for _, v := range c.contentType {
				r.Header.Add("Content-Type", v)
			}
			if c.fetchSite != "" {
				r.Header.Set("Sec-Fetch-Site", c.fetchSite)
			}
			if c.authorization != "" {
				r.Header.Set("Authorization", c.authorization)
			}
			w := httptest.NewRecorder()
			jsonWrites(ok)(w, r)
			if w.Code != c.want {
				t.Fatalf("status %d, want %d (body %s)", w.Code, c.want, w.Body)
			}
			if c.wantError != "" {
				var body map[string]string
				if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body["error"] != c.wantError {
					t.Errorf("body %s, want {\"error\":%q}", w.Body, c.wantError)
				}
			}
		})
	}
}

// formRequest is what an attacker's auto-submitting form sends: method POST,
// enctype=text/plain, one hidden input named `{"email":...,"pad":"` and valued
// `"}`, which the browser joins with "=" into a body that parses as JSON.
func formRequest(t *testing.T, url, jsonPrefix, fetchSite string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(jsonPrefix+`,"pad":"="}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "text/plain")
	if fetchSite != "" {
		req.Header.Set("Sec-Fetch-Site", fetchSite)
	}
	return req
}

// The reviewer's login CSRF: a page on another site submits a text/plain form
// to /_auth/verify-code carrying the attacker's own valid code, and the
// answer's session cookie replaces the visitor's. It is refused whether the
// browser says where the request came from or not, and the attacker's code
// is left unused.
func TestLoginCSRFThroughATextPlainFormIsRefused(t *testing.T) {
	server, cleanup := authTestServer(t)
	defer cleanup()
	client := server.Client()

	out := captureStdout(t, func() {
		resp, _ := postJSON(t, client, server.URL+"/_auth/request-code",
			map[string]string{"email": "attacker@evil.test"})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("request-code: %d", resp.StatusCode)
		}
	})
	code := extractSinkCode(t, out)
	prefix := `{"email":"attacker@evil.test","code":"` + code + `"`

	// A current browser marks the request cross-site; an older one does not
	// say, and the form's Content-Type alone gives it away.
	for _, site := range []string{"cross-site", ""} {
		resp, err := client.Do(formRequest(t, server.URL+"/_auth/verify-code", prefix, site))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK || len(resp.Cookies()) != 0 {
			t.Fatalf("Sec-Fetch-Site %q: the form signed in: %d %s, cookies %v",
				site, resp.StatusCode, body, resp.Cookies())
		}
	}

	// The code was not consumed: the attacker's own JSON request still uses it.
	resp, body := postJSON(t, client, server.URL+"/_auth/verify-code",
		map[string]string{"email": "attacker@evil.test", "code": code})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the attacker's own sign-in: %d %s", resp.StatusCode, body)
	}
}

// A cross-site form to /_auth/logout would sign visitors out. It changes
// nothing: the session still answers.
func TestACrossSiteFormCannotSignSomeoneOut(t *testing.T) {
	server, cleanup := authTestServer(t)
	defer cleanup()
	client := server.Client()

	out := captureStdout(t, func() {
		_, _ = postJSON(t, client, server.URL+"/_auth/request-code",
			map[string]string{"email": "victim@x.test"})
	})
	resp, _ := postJSON(t, client, server.URL+"/_auth/verify-code",
		map[string]string{"email": "victim@x.test", "code": extractSinkCode(t, out)})
	var session *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == cookieName {
			session = c
		}
	}
	if session == nil {
		t.Fatal("no session cookie")
	}

	// A form with no fields: method POST, no body, the visitor's cookie.
	logout, _ := http.NewRequest(http.MethodPost, server.URL+"/_auth/logout", nil)
	logout.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	logout.AddCookie(session)
	resp, err := client.Do(logout)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("logout form: status %d, want 415", resp.StatusCode)
	}

	whoami, _ := http.NewRequest(http.MethodGet, server.URL+"/_auth/whoami", nil)
	whoami.AddCookie(session)
	resp, err = client.Do(whoami)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "victim@x.test") {
		t.Errorf("the form signed the visitor out: whoami says %s", body)
	}
}

// The reviewer's second case: a page on a sibling subdomain is same-site, so
// the SameSite=Lax session cookie rides along with its text/plain POST to a
// service. The POST does not reach the handler.
func TestASiblingOriginCannotPostToAServiceAsAForm(t *testing.T) {
	withMaxBodyBytes(t, 1<<20)
	ran := false
	handler := runtime.VFn{Arity: 1, Native: func(args []runtime.Value) (runtime.Value, error) {
		return runtime.VEffect{Run: func() (runtime.Value, error) {
			ran = true
			return runtime.VRecord{
				Fields: map[string]runtime.Value{"status": runtime.VInt{V: 200}, "body": runtime.VString{V: "{}"}},
				Order:  []string{"status", "body"},
			}, nil
		}}, nil
	}}
	route := runtime.VRecord{
		Fields: map[string]runtime.Value{
			"method":  runtime.VString{V: "POST"},
			"path":    runtime.VString{V: "/entries"},
			"handler": handler,
		},
		Order: []string{"method", "path", "handler"},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dispatchBackend([]runtime.Value{route}, r.URL.Path, w, r)
	}))
	defer srv.Close()

	req := formRequest(t, srv.URL+"/entries", `{"body":"csrf-from-sibling"`, "same-site")
	req.Header.Set("Origin", "https://www.sibling.example")
	req.AddCookie(&http.Cookie{Name: cookieName, Value: "the-visitors-session"})
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnsupportedMediaType || ran {
		t.Fatalf("a text/plain POST from a sibling origin: %d %s, handler ran: %v", resp.StatusCode, body, ran)
	}
	if strings.TrimSpace(string(body)) != `{"error":"json_required"}` {
		t.Errorf("body %s", body)
	}
}

// The admin panel's sign-in endpoints hold to the same rule.
func TestTheAdminSignInRefusesAForm(t *testing.T) {
	server, cleanup := adminTestServer(t, []string{"admin@x.com"})
	defer cleanup()
	for _, path := range []string{"request-code", "verify-code", "logout"} {
		resp, err := server.Client().Do(formRequest(t, server.URL+"/_mar/admin/auth/"+path,
			`{"email":"admin@x.com","code":"000000"`, ""))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnsupportedMediaType {
			t.Errorf("%s: a text/plain form got %d, want 415", path, resp.StatusCode)
		}
	}
}

// Every app sign-in endpoint that takes a POST refuses a form, request-code
// included: a form there would mail a code to any address with the visitor's
// network paying for it. No mail goes out.
func TestEverySignInEndpointRefusesAForm(t *testing.T) {
	server, cleanup := authTestServer(t)
	defer cleanup()
	for _, path := range []string{"request-code", "verify-code", "logout"} {
		out := captureStdout(t, func() {
			resp, err := server.Client().Do(formRequest(t, server.URL+"/_auth/"+path,
				`{"email":"someone@x.test","code":"000000"`, ""))
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnsupportedMediaType {
				t.Errorf("%s: a text/plain form got %d %s, want 415", path, resp.StatusCode, body)
			}
		})
		if codeRegex.FindString(out) != "" {
			t.Errorf("%s: a form got a code mailed: %q", path, out)
		}
	}
}

// An iPhone app built with an earlier Mar signs out with a POST that has no
// body and no Content-Type, only its bearer token. The token is something a
// form cannot send, so the request passes and the session is gone. Refused,
// the app would show the user signed out while the server kept the session.
func TestAnIPhoneAppFromAnEarlierMarStillSignsOut(t *testing.T) {
	server, cleanup := authTestServer(t)
	defer cleanup()
	client := server.Client()

	out := captureStdout(t, func() {
		_, _ = postJSON(t, client, server.URL+"/_auth/request-code",
			map[string]string{"email": "phone@x.test"})
	})
	resp, _ := postJSON(t, client, server.URL+"/_auth/verify-code",
		map[string]string{"email": "phone@x.test", "code": extractSinkCode(t, out)})
	tok := resp.Header.Get(bearerTokenHeader)
	if tok == "" {
		t.Fatal("no bearer token")
	}

	// What MarBuiltins.swift's Auth.logout sent: method and token, nothing
	// else.
	logout, _ := http.NewRequest(http.MethodPost, server.URL+"/_auth/logout", nil)
	logout.Header.Set("Authorization", "Bearer "+tok)
	resp, err := client.Do(logout)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sign-out: %d %s", resp.StatusCode, body)
	}

	whoami, _ := http.NewRequest(http.MethodGet, server.URL+"/_auth/whoami", nil)
	whoami.Header.Set("Authorization", "Bearer "+tok)
	resp, err = client.Do(whoami)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.TrimSpace(string(body)) != "null" {
		t.Errorf("the session outlived sign-out: whoami says %s", body)
	}
}
