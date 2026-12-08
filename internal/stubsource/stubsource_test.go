package stubsource

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The fingerprint covers what the server binary is built from, and only that:
// a change to the CLI alone does not make the stubs stale.
func TestServerFilesAreTheServersSource(t *testing.T) {
	files, err := ServerFiles(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"go.mod",
		"go.sum",
		"cmd/mar-runtime/main.go",
		"internal/runtime/app.go",
		"internal/jsserve/runtime.js",
		"internal/jsserve/admin_panel.mar",
	} {
		if !slices.Contains(files, want) {
			t.Errorf("the fingerprint leaves out %s", want)
		}
	}
	for _, f := range files {
		switch {
		case strings.HasSuffix(f, "_test.go"):
			t.Errorf("the fingerprint takes in a test: %s", f)
		case strings.HasPrefix(f, "cmd/mar/"), strings.HasPrefix(f, "internal/iosbundle/"), strings.HasPrefix(f, "internal/scaffold/"):
			t.Errorf("the fingerprint takes in code the server is not built from: %s", f)
		}
	}
}

func TestHashFilesChangesWithTheSource(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	hash := func(files []string, version string) string {
		h, err := HashFiles(dir, files, version)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	write("a.go", "package a\n")
	write("b.go", "package a\n")
	base := hash([]string{"a.go", "b.go"}, "go1.0")
	if again := hash([]string{"a.go", "b.go"}, "go1.0"); again != base {
		t.Fatalf("the same source gives two fingerprints: %s, %s", base, again)
	}
	if hash([]string{"a.go", "b.go"}, "go1.1") == base {
		t.Error("another Go version gives the same fingerprint")
	}
	if hash([]string{"a.go"}, "go1.0") == base {
		t.Error("a file less gives the same fingerprint")
	}
	write("b.go", "package b\n")
	if hash([]string{"a.go", "b.go"}, "go1.0") == base {
		t.Error("a changed file gives the same fingerprint")
	}
	if _, err := HashFiles(dir, []string{"missing.go"}, "go1.0"); err == nil {
		t.Error("a missing file gives a fingerprint")
	}
}
