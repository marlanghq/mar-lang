package jsserve

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"mar/internal/ast"
	"mar/internal/auth"
	"mar/internal/parser"
	"mar/internal/runtime"
	"mar/internal/typecheck"
)

// What only the dev build of the runtime holds: the reload channel, the
// time-travel panel, the dev dock. Each must be in runtime.js as written, or
// its absence from a production response would prove nothing.
var devOnlyMarkers = []string{"EventSource", "/_mar/reload", "time-travel", "mar-dev-dock", "setupDevChannel"}

// A binary from `mar build` hands browsers the production runtime, under a
// URL named by its content and cached as immutable, and no URL it serves
// hands out the dev build.
func TestAProductionServerServesTheProductionRuntime(t *testing.T) {
	for _, m := range devOnlyMarkers {
		if !strings.Contains(runtimeJS, m) {
			t.Fatalf("runtime.js no longer holds %q: pick a marker the dev build still has", m)
		}
	}
	prod, err := RuntimeJSProduction()
	if err != nil {
		t.Fatal(err)
	}
	installProductionRuntime(t, prod)
	srv := serveForTest(t, frontendProgram(t, false), nil)

	page := get(t, srv, "/", nil)
	src := runtimeScriptSrc(t, page.decoded)
	if !regexp.MustCompile(`^/_mar/runtime\.[0-9a-f]{16}\.js$`).MatchString(src) {
		t.Fatalf("the page loads its runtime from %q, not from a URL named by its content", src)
	}
	if strings.Contains(page.decoded, "/_mar/runtime.js") {
		t.Error("the page still names /_mar/runtime.js (the retry after a failed download included)")
	}
	if cc := page.header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("the page that names the runtime is stored (Cache-Control %q): a returning visitor would keep an old deploy's runtime", cc)
	}

	for _, enc := range []string{"", "gzip"} {
		rt := get(t, srv, src, map[string]string{"Accept-Encoding": enc})
		if rt.status != http.StatusOK {
			t.Fatalf("%s (Accept-Encoding %q): status %d", src, enc, rt.status)
		}
		if rt.decoded != prod {
			t.Fatalf("%s (Accept-Encoding %q) is not the production runtime (%d bytes, want %d)", src, enc, len(rt.decoded), len(prod))
		}
		for _, m := range devOnlyMarkers {
			if strings.Contains(rt.decoded, m) {
				t.Errorf("the production runtime holds the dev-only %q", m)
			}
		}
		if cc := rt.header.Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
			t.Errorf("%s: Cache-Control %q, want a year and immutable", src, cc)
		}
		if rt.header.Get("Content-Length") != strconv.Itoa(len(rt.raw)) {
			t.Errorf("%s (Accept-Encoding %q): Content-Length %q for %d bytes", src, enc, rt.header.Get("Content-Length"), len(rt.raw))
		}
	}

	// The stable name serves the same build, revalidated rather than kept.
	stable := get(t, srv, "/_mar/runtime.js", map[string]string{"Accept-Encoding": "gzip"})
	if stable.decoded != prod {
		t.Error("/_mar/runtime.js on a production server is not the production runtime")
	}
	if cc := stable.header.Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("/_mar/runtime.js: Cache-Control %q, want no-cache", cc)
	}
	again := get(t, srv, "/_mar/runtime.js", map[string]string{"Accept-Encoding": "gzip", "If-None-Match": stable.header.Get("ETag")})
	if again.status != http.StatusNotModified || len(again.raw) != 0 {
		t.Errorf("/_mar/runtime.js with its own ETag: status %d with %d bytes, want 304 and none", again.status, len(again.raw))
	}

	// A runtime this deploy does not have is not answered with another one:
	// the year-long cache would keep the wrong bytes under that name.
	if r := get(t, srv, "/_mar/runtime.0123456789abcdef.js", nil); r.status != http.StatusNotFound {
		t.Errorf("an unknown runtime hash answered %d, want 404", r.status)
	}
	if r := get(t, srv, "/_mar/reload", nil); r.status != http.StatusNotFound {
		t.Errorf("/_mar/reload answered %d on a production server", r.status)
	}
}

// `mar dev` keeps the dev build at /_mar/runtime.js, never stored, so a
// restarted mar dev with a new runtime.js is picked up by a plain reload.
func TestMarDevServesTheDevRuntime(t *testing.T) {
	lp := frontendProgram(t, true)
	srv := serveForTest(t, lp, NewReloadHub(lp))

	page := get(t, srv, "/", nil)
	if src := runtimeScriptSrc(t, page.decoded); src != "/_mar/runtime.js" {
		t.Fatalf("mar dev's page loads %q", src)
	}
	rt := get(t, srv, "/_mar/runtime.js", map[string]string{"Accept-Encoding": "gzip"})
	if rt.decoded != runtimeJS {
		t.Error("mar dev does not serve the dev runtime")
	}
	if cc := rt.header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("mar dev's runtime: Cache-Control %q, want no-store", cc)
	}
}

// program.json is kept by the browser and the iPhone app and revalidated:
// a repeat load whose program has not changed costs a 304, in either
// encoding, and a changed program is sent whole. The gzip is made before the
// response starts, so it goes out with a Content-Length.
func TestProgramJSONIsRevalidatedRatherThanRedownloaded(t *testing.T) {
	for _, dev := range []bool{false, true} {
		lp := frontendProgram(t, dev)
		var hub *ReloadHub
		if dev {
			hub = NewReloadHub(lp)
		}
		srv := serveForTest(t, lp, hub)
		for _, enc := range []string{"", "gzip"} {
			first := get(t, srv, "/_mar/program.json", map[string]string{"Accept-Encoding": enc})
			if first.status != http.StatusOK || first.decoded != string(lp.ProgramJSON()) {
				t.Fatalf("dev=%v enc=%q: status %d, body is the program: %v", dev, enc, first.status, first.decoded == string(lp.ProgramJSON()))
			}
			if cc := first.header.Get("Cache-Control"); cc != "no-cache" {
				t.Errorf("dev=%v enc=%q: Cache-Control %q, want no-cache (no-store forbids the copy the ETag validates)", dev, enc, cc)
			}
			if first.header.Get("Content-Length") != strconv.Itoa(len(first.raw)) {
				t.Errorf("dev=%v enc=%q: Content-Length %q for %d bytes", dev, enc, first.header.Get("Content-Length"), len(first.raw))
			}
			etag := first.header.Get("ETag")
			if etag == "" {
				t.Fatalf("dev=%v enc=%q: no ETag", dev, enc)
			}
			repeat := get(t, srv, "/_mar/program.json", map[string]string{"Accept-Encoding": enc, "If-None-Match": etag})
			if repeat.status != http.StatusNotModified || len(repeat.raw) != 0 {
				t.Errorf("dev=%v enc=%q: an unchanged program answered %d with %d bytes, want 304 and none", dev, enc, repeat.status, len(repeat.raw))
			}
			if repeat.header.Get("ETag") != etag || repeat.header.Get("Cache-Control") != "no-cache" {
				t.Errorf("dev=%v enc=%q: the 304 does not carry the ETag and Cache-Control a cache refreshes its copy with", dev, enc)
			}
		}
		// Each encoding has its own validator: a copy in one is not a copy
		// of the other.
		plain := get(t, srv, "/_mar/program.json", nil).header.Get("ETag")
		if r := get(t, srv, "/_mar/program.json", map[string]string{"Accept-Encoding": "gzip", "If-None-Match": plain}); r.status != http.StatusOK {
			t.Errorf("dev=%v: the identity ETag validated the gzip representation (%d)", dev, r.status)
		}

		// A new program is sent whole to a client holding the old one.
		old := get(t, srv, "/_mar/program.json", map[string]string{"Accept-Encoding": "gzip"}).header.Get("ETag")
		if err := lp.Update(nil, []*ast.Module{checkedModule(t, "other")}, "main"); err != nil {
			t.Fatal(err)
		}
		changed := get(t, srv, "/_mar/program.json", map[string]string{"Accept-Encoding": "gzip", "If-None-Match": old})
		if changed.status != http.StatusOK || changed.decoded != string(lp.ProgramJSON()) {
			t.Errorf("dev=%v: a changed program answered %d to the old ETag, want 200 and the new program", dev, changed.status)
		}
	}
}

// The gzip of a program is made once for that program, not per request. A
// body compressed while it is written cannot say how long it is before it
// starts, so once it outgrows the server's write buffer it goes out chunked;
// one compressed beforehand goes out with its Content-Length.
func TestProgramJSONIsCompressedOncePerProgram(t *testing.T) {
	// Letters from a fixed LCG: a program that stays large after gzip.
	var big strings.Builder
	for x := uint32(1); big.Len() < 200_000; {
		x = x*1664525 + 1013904223
		big.WriteByte(byte('a' + x>>24%26))
	}
	lp := &LiveProgram{}
	if err := lp.Update(nil, []*ast.Module{checkedModule(t, big.String())}, "main"); err != nil {
		t.Fatal(err)
	}
	srv := serveForTest(t, lp, nil)
	prog := lp.program()
	gz := prog.gzipped()
	if len(gz) < 64<<10 {
		t.Fatalf("the program compresses to %d bytes: too small to need streaming", len(gz))
	}
	for i := 0; i < 2; i++ {
		r := get(t, srv, "/_mar/program.json", map[string]string{"Accept-Encoding": "gzip"})
		if !bytes.Equal(r.raw, gz) {
			t.Fatalf("request %d: the bytes sent are not the program's one gzip", i)
		}
		if r.header.Get("Content-Length") != strconv.Itoa(len(gz)) {
			t.Errorf("request %d: Content-Length %q for %d bytes: compressed while being sent", i, r.header.Get("Content-Length"), len(gz))
		}
	}
	if again := prog.gzipped(); &again[0] != &gz[0] {
		t.Error("the program was compressed again")
	}
}

// The admin panel's page loads the runtime on every app that has the panel,
// a backend-only one included, which serves no page of its own.
func TestTheAdminPanelLoadsItsRuntimeOnABackendOnlyApp(t *testing.T) {
	runtime.SetDBPath(filepath.Join(t.TempDir(), "admin.db"))
	SetAuthRuntime("test-secret-32bytes-padding-padding-padding", auth.SMTPConfig{AllowStdoutSink: true})
	t.Cleanup(func() {
		SetAuthRuntime("", auth.SMTPConfig{})
		runtime.SetDBPath("")
	})
	prod, err := RuntimeJSProduction()
	if err != nil {
		t.Fatal(err)
	}
	for _, production := range []bool{false, true} {
		if production {
			installProductionRuntime(t, prod)
		}
		lp := &LiveProgram{}
		if err := lp.Update([]runtime.Value{}, nil, ""); err != nil {
			t.Fatal(err)
		}
		srv := serveForTest(t, lp, nil)
		shell := get(t, srv, "/_mar/admin", nil)
		if shell.status != http.StatusOK {
			t.Fatalf("production=%v: the admin shell answered %d", production, shell.status)
		}
		src := runtimeScriptSrc(t, shell.decoded)
		rt := get(t, srv, src, nil)
		if rt.status != http.StatusOK {
			t.Fatalf("production=%v: the admin page's runtime %s answered %d", production, src, rt.status)
		}
		want := runtimeJS
		if production {
			want = prod
		}
		if rt.decoded != want {
			t.Errorf("production=%v: the admin page gets the wrong runtime build", production)
		}
	}
}

// A runtime made from another runtime.js than the server's is refused, and so
// is none at all: the page would run code the server was not built with.
func TestAProductionRuntimeMustComeFromThisRuntimeSource(t *testing.T) {
	t.Cleanup(func() { prodRuntime = nil })
	if err := SetProductionRuntime(nil, RuntimeSourceHash()); err == nil {
		t.Error("an empty runtime was installed")
	}
	if err := SetProductionRuntime([]byte("x"), strings.Repeat("0", 64)); err == nil {
		t.Error("a runtime from another runtime.js was installed")
	}
	if productionRuntime() != nil {
		t.Error("a refused runtime was left installed")
	}
}

// ---- helpers ----

type fetched struct {
	status  int
	header  http.Header
	raw     []byte // as sent
	decoded string // after Content-Encoding
}

// get fetches path with the given headers and no help from the client: no
// gzip asked for or undone behind the test's back.
func get(t *testing.T, srv *httptest.Server, path string, headers map[string]string) fetched {
	t.Helper()
	req, err := http.NewRequest("GET", srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	decoded := raw
	if resp.Header.Get("Content-Encoding") == "gzip" && len(raw) > 0 {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if decoded, err = io.ReadAll(zr); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	return fetched{status: resp.StatusCode, header: resp.Header, raw: raw, decoded: string(decoded)}
}

var scriptSrc = regexp.MustCompile(`<script src="([^"]+)"></script>`)

// runtimeScriptSrc is the one external script a Mar page loads, and checks
// that the retry after a failed download asks for the same URL.
func runtimeScriptSrc(t *testing.T, page string) string {
	t.Helper()
	m := scriptSrc.FindAllStringSubmatch(page, -1)
	if len(m) != 1 {
		t.Fatalf("want one <script src> in the page, found %d", len(m))
	}
	src := m[0][1]
	if !strings.Contains(page, "__marWhenRuntime('marBootstrap', '"+src+"'") {
		t.Errorf("the retry after a failed download does not ask for %s", src)
	}
	return src
}

func installProductionRuntime(t *testing.T, js string) {
	t.Helper()
	if err := SetProductionRuntime([]byte(js), RuntimeSourceHash()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { prodRuntime = nil })
}

func serveForTest(t *testing.T, lp *LiveProgram, hub *ReloadHub) *httptest.Server {
	t.Helper()
	h, err := newServerHandler(lp, hub)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// frontendProgram is a frontend-only LiveProgram holding a real, checked
// program.
func frontendProgram(t *testing.T, dev bool) *LiveProgram {
	t.Helper()
	lp := &LiveProgram{}
	lp.SetDevMode(dev)
	if err := lp.Update(nil, []*ast.Module{checkedModule(t, "hi")}, "main"); err != nil {
		t.Fatal(err)
	}
	return lp
}

func checkedModule(t *testing.T, greeting string) *ast.Module {
	t.Helper()
	mod, err := parser.Parse("module Main exposing (..)\n\n\ngreeting : String\ngreeting =\n    \"" + greeting + "\"\n")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := typecheck.CheckModule(mod); err != nil {
		t.Fatalf("check: %v", err)
	}
	return mod
}
