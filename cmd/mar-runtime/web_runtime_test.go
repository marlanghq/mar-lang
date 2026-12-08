package main

import (
	"strings"
	"testing"

	"mar/internal/appbundle"
)

// A stamped binary refuses to start without the production web runtime, or
// with one made from another runtime.js than the one it was built with: the
// first would hand browsers the dev build, the second a runtime this server
// was not built to answer. Both are refused before anything is extracted.
func TestAnEmbeddedAppNeedsItsOwnWebRuntime(t *testing.T) {
	// Were a bundle let through, nothing it starts lands in the source tree.
	t.Setenv("MAR_LAUNCH_CWD", t.TempDir())
	t.Setenv("MAR_DATABASE_PATH", "")
	app := func(js, source string) *appbundle.Bundle {
		return &appbundle.Bundle{
			ManifestJSON:     []byte(`{"name":"x","locale":"en"}`),
			Sources:          map[string][]byte{"Main.mar": []byte("module Main exposing (..)\n")},
			WebRuntime:       []byte(js),
			WebRuntimeSource: source,
		}
	}
	for name, b := range map[string]*appbundle.Bundle{
		"no web runtime":           app("", ""),
		"another runtime.js's one": app("(function(){})();", strings.Repeat("0", 64)),
		"no source named":          app("(function(){})();", ""),
	} {
		err := runEmbedded(b)
		if err == nil || !strings.Contains(err.Error(), "web runtime") {
			t.Errorf("%s: started, or refused for another reason: %v", name, err)
		}
	}
}
