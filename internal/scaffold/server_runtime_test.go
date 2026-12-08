package scaffold

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mar/internal/appbundle"
	"mar/internal/appbundle/stubs"
	"mar/internal/jsserve"
	"mar/internal/runtime"
)

// A server binary from `mar build` carries the production runtime, the same
// build a static dist/ ships, with the hash of the runtime.js it was made
// from, which is the one its server half was built with.
func TestAServerBinaryCarriesTheProductionRuntime(t *testing.T) {
	t.Cleanup(runtime.ResetForReload)
	if _, err := stubs.Get(stubs.HostTarget()); err != nil {
		t.Skipf("no runtime stub embedded for this host: %v", err)
	}
	dir, err := filepath.Abs(filepath.Join("..", "..", "examples", "guestbook"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "Main.mar")); err != nil {
		t.Skipf("guestbook fixture missing: %v", err)
	}
	out := t.TempDir()
	if err := Build(dir, out, ""); err != nil {
		t.Fatal(err)
	}
	b, err := appbundle.LoadExecutable(filepath.Join(out, outputName(dir, stubs.HostTarget())))
	if err != nil {
		t.Fatal(err)
	}
	want, err := jsserve.RuntimeJSProduction()
	if err != nil {
		t.Fatal(err)
	}
	if string(b.WebRuntime) != want {
		t.Fatalf("the binary carries %d bytes of web runtime, want the %d of the production build", len(b.WebRuntime), len(want))
	}
	if strings.Contains(string(b.WebRuntime), "EventSource") {
		t.Error("the carried runtime holds the dev reload channel")
	}
	if b.WebRuntimeSource != jsserve.RuntimeSourceHash() {
		t.Errorf("the carried runtime names source %q, want this runtime.js's %q", b.WebRuntimeSource, jsserve.RuntimeSourceHash())
	}
}
