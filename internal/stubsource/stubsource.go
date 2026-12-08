// Package stubsource fingerprints the source a server binary is built from:
// every package of this module that cmd/mar-runtime imports, with the files
// they embed, the module's go.mod and go.sum, and the Go version.
//
// `make stubs` writes the fingerprint next to the stubs it cross-compiles
// (internal/appbundle/stubs/binaries/SOURCE), and `make build` gives mar the
// fingerprint of the tree it builds mar from. `mar build` refuses to put a
// stub inside an app when the two differ: the stub would run server code
// other than the code mar was built with (see internal/appbundle/stubs).
package stubsource

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// Fingerprint returns the fingerprint of the server source in the module at
// root. It needs the go command.
func Fingerprint(root string) (string, error) {
	files, err := ServerFiles(root)
	if err != nil {
		return "", err
	}
	version, err := goOutput(root, "env", "GOVERSION")
	if err != nil {
		return "", err
	}
	return HashFiles(root, files, strings.TrimSpace(version))
}

// ServerFiles lists, relative to root and sorted, the files the server binary
// is built from: every .go file other than a test in each package of the
// module that cmd/mar-runtime imports, whatever its build constraints (a stub
// is built for several systems), the files those packages embed, and go.mod
// and go.sum.
func ServerFiles(root string) ([]string, error) {
	out, err := goOutput(root, "list", "-deps",
		"-f", "{{if .Module}}{{if .Module.Main}}{{.Dir}}\t{{join .EmbedFiles \"\\t\"}}{{end}}{{end}}",
		"./cmd/mar-runtime")
	if err != nil {
		return nil, err
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	set := map[string]bool{"go.mod": true, "go.sum": true}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		fields := strings.Split(sc.Text(), "\t")
		if fields[0] == "" {
			continue
		}
		dir := fields[0]
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		names := fields[1:]
		for _, e := range entries {
			n := e.Name()
			if !e.IsDir() && strings.HasSuffix(n, ".go") && !strings.HasSuffix(n, "_test.go") {
				names = append(names, n)
			}
		}
		for _, n := range names {
			if n == "" {
				continue
			}
			rel, err := filepath.Rel(absRoot, filepath.Join(dir, n))
			if err != nil {
				return nil, err
			}
			set[filepath.ToSlash(rel)] = true
		}
	}
	files := make([]string, 0, len(set))
	for f := range set {
		files = append(files, f)
	}
	sort.Strings(files)
	return files, nil
}

// HashFiles hashes each file's path and contents, in the order given, with
// the Go version the binaries are built with.
func HashFiles(root string, files []string, goVersion string) (string, error) {
	h := sha256.New()
	fmt.Fprintf(h, "go %s\n", goVersion)
	for _, f := range files {
		body, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f)))
		if err != nil {
			return "", err
		}
		sum := sha256.Sum256(body)
		fmt.Fprintf(h, "%s %s\n", hex.EncodeToString(sum[:]), f)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func goOutput(root string, args ...string) (string, error) {
	cmd := exec.Command("go", args...)
	cmd.Dir = root
	// The stubs are built with cgo off.
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return string(out), nil
}
