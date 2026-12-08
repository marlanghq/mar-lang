package iosbundle

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mar/internal/parityfixture"
)

// The phone's half of parityfixture.PathMatchCases: the matchers the page
// router (ContentView's matchPath, through DecodedPage.matchURL) resolves a
// URL with, MarPath.match for a dynamic page and MarPath.namesStaticPage for
// a static one, run on the host through the Swift core.
func TestThePhoneMatchesPathsAsTheServerDoes(t *testing.T) {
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

	args := []string{"--path-match"}
	for _, c := range parityfixture.PathMatchCases {
		args = append(args, c.Pattern, c.URL)
	}
	out, err := exec.Command(bin, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("driver: %v\n%s", err, out)
	}
	// One line per case, and a match with no params is an empty line, so
	// only the final newline is taken off.
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(lines) != len(parityfixture.PathMatchCases) {
		t.Fatalf("the driver answered %d cases of %d:\n%s", len(lines), len(parityfixture.PathMatchCases), out)
	}
	for i, c := range parityfixture.PathMatchCases {
		want := c.Params
		if c.NoMatch {
			want = "no match"
		}
		if lines[i] != want {
			t.Errorf("%s on %s (%s)\n  phone: %s\n  want:  %s", c.URL, c.Pattern, c.Why, lines[i], want)
		}
	}
}
