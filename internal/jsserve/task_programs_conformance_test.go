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
	"mar/internal/runtime"
)

// The Go runtime and the web run conformance.TaskPrograms here; the Swift
// runtime runs them from internal/iosbundle. `<-` reaches them as
// Task.andThen, a record-alias constructor as the record-building lambda of
// the alias the name means in its module, and List.sum or List.product over
// Decimal as the native that takes the dictionary, whatever the program
// itself defines.
func TestTaskProgramsGoJS(t *testing.T) {
	for _, p := range conformance.TaskPrograms {
		t.Run(p.Name, func(t *testing.T) { runTaskProgramGoJS(t, p) })
	}
}

func runTaskProgramGoJS(t *testing.T, p conformance.TaskProgram) {
	mods, goOut, goErr := loadTaskProgram(t, p)
	if goErr != nil {
		t.Errorf("Go: %v", goErr)
	} else {
		for _, problem := range p.Check("Go", goOut) {
			t.Error(problem)
		}
	}

	serialized := make([]any, len(mods))
	for i, m := range mods {
		serialized[i] = SerializeModule(m)
	}
	programJSON, err := json.Marshal(map[string]any{"modules": serialized})
	if err != nil {
		t.Fatalf("marshal program: %v", err)
	}
	// The program the clients receive says Task.andThen, and nothing in it
	// asks them to treat a binding as a `<-`.
	if strings.Contains(string(programJSON), `"isBind":true`) {
		t.Error("program.json carries a `<-` binding; the clients would read it as `=`")
	}

	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; the JS half is skipped")
	}
	dir := t.TempDir()
	for name, body := range map[string][]byte{
		"runtime.js":   []byte(runtimeJS),
		"program.json": programJSON,
		"driver.js": []byte(`
const fs = require('fs');
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
const task = globalThis.__marEvalRaw(program, '` + p.Entry + `');
if (!task || task.k !== 'E') throw new Error('the entry is not a Task');
const out = task.run();
if (!out || out.k !== 'S') throw new Error('the Task did not produce a String');
process.stdout.write(out.s);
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
		t.Fatalf("JS: node run: %v\n%s", err, stderr.String())
	}
	for _, problem := range p.Check("JS", string(out)) {
		t.Error(problem)
	}
}

// loadTaskProgram loads p the way `mar dev` loads a project and runs its
// entry Task on the Go runtime. It returns the modules in load order, for
// the other runtimes, with what the run produced or why it produced nothing.
// A program that does not load stops the test: there is nothing to hand the
// other runtimes.
func loadTaskProgram(t *testing.T, p conformance.TaskProgram) ([]*ast.Module, string, error) {
	t.Helper()
	dir := t.TempDir()
	for name, src := range p.Sources {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env, mods, err := project.LoadIntoEnvForRuntime(filepath.Join(dir, "Main.mar"), nil)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	v, ok := env.Lookup(p.Entry)
	if !ok {
		t.Fatalf("the Go runtime has no %s", p.Entry)
	}
	task, ok := v.(runtime.VEffect)
	if !ok {
		t.Fatalf("%s is %s, not a Task", p.Entry, v.Display())
	}
	produced, err := task.Run()
	if err != nil {
		return mods, "", err
	}
	s, ok := produced.(runtime.VString)
	if !ok {
		t.Fatalf("%s produced %s, not a String", p.Entry, produced.Display())
	}
	return mods, s.V, nil
}
