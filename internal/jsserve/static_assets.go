package jsserve

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"mar/internal/pwa"
)

// The assets below are the same bytes for every request, and each used to be
// rebuilt per request: runtime.js went through gzip every time a page loaded
// (three quarters of a megabyte, on a response marked no-store so it is never
// skipped), and every icon was decoded, resampled and re-encoded per fetch.
// They are computed on first use and kept.
//
// What is sent does not change: the same headers, and the same bytes the
// per-request path produced, because they come out of the same encoder fed the
// same input in the same single Write.

var (
	runtimeJSGzipOnce sync.Once
	runtimeJSGzipped  []byte
)

// runtimeJSGzip is runtime.js exactly as withCompression would have streamed
// it: one Write of the whole source through a default-level gzip.Writer.
func runtimeJSGzip() []byte {
	runtimeJSGzipOnce.Do(func() {
		var buf bytes.Buffer
		gw := gzip.NewWriter(&buf)
		_, _ = io.WriteString(gw, runtimeJS)
		_ = gw.Close()
		runtimeJSGzipped = buf.Bytes()
	})
	return runtimeJSGzipped
}

// handleRuntimeJS serves the embedded runtime, the dev build, at
// /_mar/runtime.js. `mar dev` uses it, and so does `mar-runtime` run on a
// project folder; a binary from `mar build` serves the production runtime
// instead (see SetProductionRuntime).
//
// no-store: a rebuilt mar embeds a new runtime.js under the same URL, and
// Safari/Chrome happily serve a cached copy unless told not to. `no-store`
// is stricter than `no-cache`: it guarantees a network fetch, not a 304
// Not Modified.
func handleRuntimeJS(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	if acceptsGzip(r.Header.Get("Accept-Encoding")) {
		// The three header edits withCompression makes, in its order.
		h.Set("Content-Encoding", "gzip")
		h.Add("Vary", "Accept-Encoding")
		h.Del("Content-Length")
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Type", "application/javascript; charset=utf-8")
		_, _ = w.Write(runtimeJSGzip())
		return
	}
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Type", "application/javascript; charset=utf-8")
	_, _ = io.WriteString(w, runtimeJS)
}

// servedBody is a response body that stays the same once made: the
// production runtime for the life of the process, a program.json for the life
// of one program swap. Its hash is taken when it is made and its gzip on the
// first request that accepts one, so serving it never hashes or compresses
// again.
type servedBody struct {
	raw    []byte
	hash   string // contentHash(raw): the ETag and, for the runtime, the URL
	gzOnce sync.Once
	gz     []byte
}

func newServedBody(raw []byte) *servedBody {
	return &servedBody{raw: raw, hash: contentHash(raw)}
}

// contentHash is the first 16 hex digits of the body's sha256: plenty of
// room for one app's deploy history.
func contentHash(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:8])
}

func (b *servedBody) gzipped() []byte {
	b.gzOnce.Do(func() {
		var buf bytes.Buffer
		gw := gzip.NewWriter(&buf)
		_, _ = gw.Write(b.raw)
		_ = gw.Close()
		b.gz = buf.Bytes()
	})
	return b.gz
}

// serveBody answers a request for b. The representation follows
// Accept-Encoding, gzip or identity, and each has its own strong ETag, since
// they are different bytes. A request whose If-None-Match names the
// representation it would get is answered 304 with no body. Vary is sent on
// both representations, so a shared cache keeps them apart.
func serveBody(w http.ResponseWriter, r *http.Request, b *servedBody, contentType, cacheControl string) {
	h := w.Header()
	h.Set("Cache-Control", cacheControl)
	h.Add("Vary", "Accept-Encoding")
	gz := acceptsGzip(r.Header.Get("Accept-Encoding"))
	etag := `"` + b.hash + `"`
	if gz {
		etag = `"` + b.hash + `-gzip"`
	}
	h.Set("ETag", etag)
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	body := b.raw
	if gz {
		body = b.gzipped()
		h.Set("Content-Encoding", "gzip")
	}
	h.Set("Content-Type", contentType)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	_, _ = w.Write(body)
}

// etagMatches reports whether an If-None-Match header names etag. The
// comparison is the weak one RFC 9110 asks of If-None-Match: a W/ prefix is
// ignored, a list matches if any member does, and "*" matches anything.
func etagMatches(header, etag string) bool {
	for _, tag := range strings.Split(header, ",") {
		tag = strings.TrimSpace(tag)
		if tag == "*" || strings.TrimPrefix(tag, "W/") == etag {
			return true
		}
	}
	return false
}

// The production runtime: runtime.js with `__MAR_DEV__ = false`, minified
// (RuntimeJSProduction), so it holds none of the dev tooling: no reload
// channel, no time-travel panel, no dev dock. `mar build` makes it, because
// the minifier (esbuild) is linked into mar, and carries it in the app
// bundle; the server binary installs it at boot. Linking esbuild into the
// server stub instead would add about 4 MB to every deployed binary.
//
// A server with it installed serves it under a URL named by its content,
// /_mar/runtime.<hash>.js, cached for a year as immutable: a deploy with a
// different runtime has a different URL, and the page that names it is
// never stored (renderShell). /_mar/runtime.js stays as the stable name,
// with the same bytes revalidated on every use, so no URL of a production
// server hands out the dev build.
var (
	prodRuntimeMu sync.RWMutex
	prodRuntime   *servedBody
)

// runtimeSourceHash is RuntimeSourceHash, computed once.
var runtimeSourceHash = sync.OnceValue(func() string {
	sum := sha256.Sum256([]byte(runtimeJS))
	return hex.EncodeToString(sum[:])
})

// RuntimeSourceHash identifies the runtime.js this binary embeds. `mar build`
// records it next to the production runtime it makes, and the server binary
// compares it with its own: the two are the same file only when mar and the
// runtime stub were built from the same tree.
func RuntimeSourceHash() string { return runtimeSourceHash() }

// SetProductionRuntime installs the production runtime a server binary
// carries. source is the RuntimeSourceHash of the runtime.js it was made from;
// one that is not this binary's means mar and its runtime stubs were built
// from different trees, and the page would run a runtime the server was not
// built with, so it is refused. Called once at boot, before ServeLive.
func SetProductionRuntime(js []byte, source string) error {
	if len(js) == 0 {
		return errors.New("this binary carries no web runtime: build it again with `mar build`")
	}
	if source != RuntimeSourceHash() {
		return errors.New("this binary's web runtime was made from a different runtime.js " +
			"than its server was built with: run `make stubs`, rebuild mar, and build the app again")
	}
	prodRuntimeMu.Lock()
	prodRuntime = newServedBody(js)
	prodRuntimeMu.Unlock()
	return nil
}

func productionRuntime() *servedBody {
	prodRuntimeMu.RLock()
	defer prodRuntimeMu.RUnlock()
	return prodRuntime
}

const devRuntimeURL = "/_mar/runtime.js"

// runtimeScriptURL is the URL a page loads the runtime from: the production
// runtime's own URL when one is installed, /_mar/runtime.js otherwise.
func runtimeScriptURL() string {
	if b := productionRuntime(); b != nil {
		return prodRuntimeURL(b)
	}
	return devRuntimeURL
}

func prodRuntimeURL(b *servedBody) string {
	return "/_mar/runtime." + b.hash + ".js"
}

const jsContentType = "application/javascript; charset=utf-8"

// mountRuntime registers the runtime routes for whichever build this server
// serves. An address under /_mar/ that names no route, such as the runtime of
// an earlier deploy, falls through to serveStaticOrShell's 404.
func mountRuntime(mux *http.ServeMux) {
	b := productionRuntime()
	if b == nil {
		mux.HandleFunc(devRuntimeURL, handleRuntimeJS)
		return
	}
	mux.HandleFunc(prodRuntimeURL(b), func(w http.ResponseWriter, r *http.Request) {
		serveBody(w, r, b, jsContentType, "public, max-age=31536000, immutable")
	})
	mux.HandleFunc(devRuntimeURL, func(w http.ResponseWriter, r *http.Request) {
		serveBody(w, r, b, jsContentType, "no-cache")
	})
}

// iconKey is everything pwa.IconPNG's output depends on: the config, the
// requested size, and, when the icon comes from a file, that file's identity.
// The file is stat'ed per request so replacing the icon while `mar dev` runs
// still shows up on the next fetch, as it did when every fetch re-read it.
type iconKey struct {
	cfg   pwa.Config
	size  int
	mtime time.Time
	bytes int64
}

var (
	iconCacheMu sync.Mutex
	iconCache   = map[int]iconCacheEntry{} // by size: at most one entry per endpoint
)

type iconCacheEntry struct {
	key iconKey
	png []byte
}

// cachedIconPNG is pwa.IconPNG, remembered per size until the config or the
// icon file changes. A failure is never remembered.
func cachedIconPNG(cfg pwa.Config, size int) ([]byte, error) {
	key := iconKey{cfg: cfg, size: size}
	if cfg.IconPath != "" {
		info, err := os.Stat(cfg.IconPath)
		if err != nil {
			// Let IconPNG produce the error it always produced.
			return pwa.IconPNG(cfg, size)
		}
		key.mtime, key.bytes = info.ModTime(), info.Size()
	}
	iconCacheMu.Lock()
	entry, ok := iconCache[size]
	iconCacheMu.Unlock()
	if ok && entry.key == key {
		return entry.png, nil
	}
	b, err := pwa.IconPNG(cfg, size)
	if err != nil {
		return nil, err
	}
	iconCacheMu.Lock()
	iconCache[size] = iconCacheEntry{key: key, png: b}
	iconCacheMu.Unlock()
	return b, nil
}
