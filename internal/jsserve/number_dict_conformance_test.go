package jsserve

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mar/internal/ast"
	"mar/internal/conformance"
	"mar/internal/project"
)

// A definition polymorphic over `number` that holds an integer literal gets
// the member its caller asked for, on the Go runtime and on the web, inside
// its own module and from another one (ADR 0045). The Swift runtime runs the
// same program from internal/iosbundle.
func TestNumberDictionariesGoJS(t *testing.T) {
	mods, goOut := loadNumDictProgram(t)
	for _, p := range conformance.CheckNumDict("Go", goOut) {
		t.Error(p)
	}

	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; the JS half is skipped")
	}
	serialized := make([]any, len(mods))
	for i, m := range mods {
		serialized[i] = SerializeModule(m)
	}
	programJSON, err := json.Marshal(map[string]any{"modules": serialized})
	if err != nil {
		t.Fatalf("marshal program: %v", err)
	}
	dir := t.TempDir()
	for name, body := range map[string][]byte{
		"runtime.js":   []byte(runtimeJS),
		"program.json": programJSON,
		"driver.js": []byte(`
const fs = require('fs');
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
process.stdout.write(String(globalThis.__marEvalValue(program, '` + conformance.NumDictEntry + `')));
`),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(nodePath, filepath.Join(dir, "driver.js"),
		filepath.Join(dir, "runtime.js"), filepath.Join(dir, "program.json"))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("node run: %v\n%s", err, stderr.String())
	}
	for _, p := range conformance.CheckNumDict("JS", strings.Trim(strings.TrimSpace(string(out)), `"`)) {
		t.Error(p)
	}
}

// loadNumDictProgram loads conformance.NumDictSources the way `mar dev` loads
// a project, checked and elaborated, and returns its modules in load order
// with the Go runtime's rendering of the entry value.
func loadNumDictProgram(t *testing.T) ([]*ast.Module, string) {
	t.Helper()
	dir := t.TempDir()
	for name, src := range conformance.NumDictSources {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env, mods, err := project.LoadIntoEnvForRuntime(filepath.Join(dir, "Main.mar"), nil)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	v, ok := env.Lookup(conformance.NumDictEntry)
	if !ok {
		t.Fatalf("the Go runtime has no %s", conformance.NumDictEntry)
	}
	return mods, strings.Trim(v.Display(), `"`)
}
