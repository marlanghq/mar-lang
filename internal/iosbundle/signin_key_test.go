package iosbundle

import (
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"mar/internal/jsserve"
)

// The phone's half of jsserve's TestTheBrowserSendsOneSignInKeyAndKeepsIt:
// a code answers only to the key it was asked for with, so every sign-in
// request the phone builds carries one key, in the header the server reads,
// in the form the browser writes. That the key outlives the app is the
// Keychain's part, which needs a signed app and is not run here.
func TestThePhoneSendsOneSignInKey(t *testing.T) {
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

	keyOf := func() (header string, keys []string) {
		t.Helper()
		out, err := exec.Command(bin, "--sign-in-requests", "https://example.invalid/_auth/request-code").CombinedOutput()
		if err != nil {
			t.Fatalf("driver: %v\n%s", err, out)
		}
		lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
		if len(lines) != 3 {
			t.Fatalf("driver printed %q", out)
		}
		return lines[0], lines[1:]
	}
	header, keys := keyOf()
	if header != jsserve.SignInKeyHeader {
		t.Errorf("the phone sends its key in %q; the server reads %q", header, jsserve.SignInKeyHeader)
	}
	if !regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`).MatchString(keys[0]) {
		t.Errorf("the key %q is not 32 random bytes in base64url", keys[0])
	}
	if keys[1] != keys[0] {
		t.Errorf("two sign-in requests carry %q and %q; a code asked for with one is refused to the other", keys[0], keys[1])
	}
	if _, other := keyOf(); other[0] == keys[0] {
		t.Error("another install made the same key")
	}
}
