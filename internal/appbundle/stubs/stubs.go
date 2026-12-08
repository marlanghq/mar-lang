// Package stubs holds the cross-compiled mar-runtime binaries that
// `mar build` concatenates with an app payload to produce a self-
// contained executable.
//
// The binaries directory is populated by `make stubs`, which cross-
// compiles cmd/mar-runtime for every target listed in TargetList. The
// resulting files are embedded into the main `mar` binary via go:embed,
// so a developer on macOS can `mar build --target linux-amd64` and the
// produced executable runs on a Linux server with zero local toolchain
// requirements.
//
// At a fresh checkout the binaries directory holds only a README:
// `go build ./cmd/mar` succeeds but `mar build` will report missing stubs
// until `make stubs` runs. `make stubs` also writes SOURCE there, the
// fingerprint of the server source the stubs were built from (Get).
package stubs

import (
	"embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"sort"
	"strings"
	"testing"

	"mar/internal/stubsource"
)

// TargetList is the set of OS/arch pairs we cross-compile a stub for.
// Adding a target here is only useful in combination with a Makefile
// rule that actually produces the binary.
var TargetList = []string{
	"darwin-amd64",
	"darwin-arm64",
	"linux-amd64",
	"linux-arm64",
	"windows-amd64",
}

//go:embed binaries
var stubFS embed.FS

// HostTarget returns the target string matching the running mar binary
// (default for `mar build` when --target isn't specified).
func HostTarget() string {
	return goruntime.GOOS + "-" + goruntime.GOARCH
}

// builtFrom is the fingerprint of the server source this mar was built from
// (stubsource.Fingerprint). The Makefile sets it with -ldflags -X; it is
// empty in a mar built any other way.
var builtFrom string

// sourceStamp is the file `make stubs` writes next to the stubs: the
// fingerprint of the server source they were built from.
const sourceStamp = "binaries/SOURCE"

// Get returns the embedded mar-runtime stub bytes for the given target
// (e.g. "linux-amd64", "darwin-arm64"). Returns an error when no stub
// was bundled: typically because `make stubs` didn't run before `mar`
// was compiled. It also refuses a stub built from server code other than
// this mar's own (checkSource): the app would run a server that is not the
// one mar was built with, and nothing at run time could tell.
func Get(target string) ([]byte, error) {
	if !validTarget(target) {
		return nil, fmt.Errorf("appbundle/stubs: unknown target %q (known: %s)", target, strings.Join(TargetList, ", "))
	}
	data, err := stubFS.ReadFile("binaries/" + stubFileName(target))
	if err != nil {
		avail := Available()
		if len(avail) == 0 {
			return nil, fmt.Errorf("appbundle/stubs: no stubs embedded: run `make stubs` and rebuild mar")
		}
		return nil, fmt.Errorf("appbundle/stubs: stub for %q not embedded (have: %s)", target, strings.Join(avail, ", "))
	}
	stamp, stampErr := stubFS.ReadFile(sourceStamp)
	if err := checkSource(ownSource(), stamp, stampErr == nil); err != nil {
		return nil, err
	}
	return data, nil
}

// ownSource is the fingerprint of the server source this mar was built from:
// the one the Makefile gave it, or else, for a mar built with `go build` in
// a checkout, the fingerprint of that checkout as it is now. Empty when
// neither is known (a mar built elsewhere, or one running as a test, whose
// stubs are whatever the checkout last built).
func ownSource() string {
	if builtFrom != "" {
		return builtFrom
	}
	if testing.Testing() {
		return ""
	}
	_, file, _, ok := goruntime.Caller(0)
	if !ok || !filepath.IsAbs(file) {
		return ""
	}
	root := filepath.Join(filepath.Dir(file), "..", "..", "..")
	if body, err := os.ReadFile(filepath.Join(root, "go.mod")); err != nil || !strings.HasPrefix(string(body), "module mar\n") {
		return ""
	}
	fp, err := stubsource.Fingerprint(root)
	if err != nil {
		return ""
	}
	return fp
}

// checkSource compares the fingerprint of the source mar was built from
// (own, empty when unknown) with the one its stubs were built from.
func checkSource(own string, stamp []byte, stamped bool) error {
	if own == "" {
		return nil
	}
	if !stamped {
		return errors.New("the server stubs inside this mar do not say what code they were built from: " +
			"run `make stubs`, then build mar again (`make build`)")
	}
	if strings.TrimSpace(string(stamp)) != own {
		return errors.New("the server stubs inside this mar were built from other server code than mar itself: " +
			"run `make stubs`, then build mar again (`make build`)")
	}
	return nil
}

// Available lists the targets for which a stub is actually present in
// the embedded FS. Useful for surfacing helpful errors and for the
// `mar build --target` help text.
func Available() []string {
	entries, err := stubFS.ReadDir("binaries")
	if err != nil {
		return nil
	}
	out := []string{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if target := targetFromFile(e.Name()); validTarget(target) {
			out = append(out, target)
		}
	}
	sort.Strings(out)
	return out
}

// stubFileName returns the on-disk filename for a target. Windows
// binaries get .exe so they keep working when extracted as-is.
func stubFileName(target string) string {
	if strings.HasPrefix(target, "windows-") {
		return target + ".exe"
	}
	return target
}

func targetFromFile(filename string) string {
	return strings.TrimSuffix(filename, ".exe")
}

func validTarget(target string) bool {
	return slices.Contains(TargetList, target)
}
