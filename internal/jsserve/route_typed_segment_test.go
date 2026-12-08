package jsserve

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mar/internal/runtime"
)

// namedService is a real service route whose handler answers its own name,
// so a test can tell which route a request reached.
func namedService(verb, path, name string) runtime.Value {
	handler := runtime.VFn{
		Arity: 1,
		Native: func([]runtime.Value) (runtime.Value, error) {
			return runtime.VEffect{Run: func() (runtime.Value, error) { return runtime.VString{V: name}, nil }}, nil
		},
	}
	return runtime.ExposedServiceToRoute(runtime.VExposedService{
		Service: runtime.VService{Verb: verb, Path: path, Handler: handler},
	})
}

// A typed segment that does not decode is not a match, and the next route
// gets the URL: Elm's Url.Parser, where `int` failing on a segment hands it to
// the next parser in `oneOf`. examples/bigapp lists `GET /issues/{id:Int}`
// before `GET /issues/my-open` and `GET /issues/search`; both literal routes
// have to be reachable, and a URL no route takes is not found rather than a
// 422 from a route that could not read it.
func TestATypedSegmentThatDoesNotDecodeHandsTheURLToTheNextRoute(t *testing.T) {
	withMaxBodyBytes(t, 1<<20)
	routes := []runtime.Value{
		namedService("GET", "/issues/{id:Int}", "getIssue"),
		namedService("GET", "/issues/my-open", "myOpenIssues"),
		namedService("GET", "/issues/search", "searchIssues"),
		echoService("GET", "/files/{name:String}"),
	}
	do := func(target string) (bool, bool, int, string) {
		r := httptest.NewRequest("GET", target, nil)
		matches := anyServiceMatches(routes, r)
		w := httptest.NewRecorder()
		dispatched := dispatchBackend(routes, w, r)
		return matches, dispatched, w.Code, strings.TrimSpace(w.Body.String())
	}

	for _, c := range []struct{ target, want string }{
		{"/issues/5", `"getIssue"`},
		{"/issues/my-open", `"myOpenIssues"`},
		{`/issues/search?q={"text":"bug"}`, `"searchIssues"`},
		// A String value holding a slash travels as %2F and is one segment.
		{"/files/a%2Fb", `{"name":"a/b"}`},
	} {
		matches, dispatched, code, body := do(c.target)
		if !matches || !dispatched || code != http.StatusOK || body != c.want {
			t.Errorf("GET %s: matches=%v dispatched=%v -> %d %s, want 200 %s", c.target, matches, dispatched, code, body, c.want)
		}
	}

	// No route takes these: a backend answers 404 and a fullstack app hands
	// the URL to its pages, which is what an unmatched dispatch tells them.
	for _, target := range []string{"/issues/abc", "/issues/9007199254740992", "/issues/5/edit"} {
		matches, dispatched, code, body := do(target)
		if matches || dispatched {
			t.Errorf("GET %s: no route takes it, but matches=%v dispatched=%v -> %d %s", target, matches, dispatched, code, body)
		}
	}
}

// A service asked directly about a URL its own pattern does not take answers
// 404, the answer for a URL no route matches. 422 stays for a route that
// matched and whose query or body does not decode.
func TestAServiceAnswersNotFoundForAPathItsPatternDoesNotTake(t *testing.T) {
	route := namedService("GET", "/issues/{id:Int}", "getIssue").(runtime.VRecord)
	req := runtime.VRecord{
		Fields: map[string]runtime.Value{
			"path":  runtime.VString{V: "/issues/my-open"},
			"query": runtime.VString{V: ""},
			"body":  runtime.VString{V: ""},
		},
		Order: []string{"path", "query", "body"},
	}
	eff, err := runtime.Apply(route.Fields["handler"], req)
	if err != nil {
		t.Fatal(err)
	}
	out, err := eff.(runtime.VEffect).Run()
	if err != nil {
		t.Fatal(err)
	}
	status := out.(runtime.VRecord).Fields["status"].(runtime.VInt).V
	if status != http.StatusNotFound {
		t.Fatalf("status %d for a path the pattern does not take, want 404", status)
	}

	// A matched route whose query does not decode is still a 422.
	routes := []runtime.Value{namedService("GET", "/issues/{id:Int}", "getIssue")}
	r := httptest.NewRequest("GET", "/issues/5?q=not-json", nil)
	w := httptest.NewRecorder()
	if !dispatchBackend(routes, w, r) {
		t.Fatal("GET /issues/5 matches its route")
	}
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a query that does not decode: %d %s, want 422", w.Code, w.Body.String())
	}
}
