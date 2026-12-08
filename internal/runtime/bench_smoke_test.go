package runtime

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every benchmark in this package runs once as part of `go test`, in a child
// run of this same test binary with -test.benchtime=1x. A benchmark is only
// run by hand, so one that breaks (a program that does not evaluate,
// a setup that fails) would otherwise measure nothing until someone tries it.
//
// The benchmarks are found by reading this package's test files, so a new one
// is covered without being listed here, and one the child did not run is a
// failure too.
func TestEveryBenchmarkRunsOnce(t *testing.T) {
	names := benchmarkNames(t)
	if len(names) == 0 {
		t.Fatal("found no benchmarks in this package's test files")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$", "-test.bench=.", "-test.benchtime=1x")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("a benchmark failed: %v\n%s", err, out)
	}
	for _, name := range names {
		ran := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(name) + `(-\d+)?\s+1\s`)
		if !ran.Match(out) {
			t.Errorf("%s did not run once:\n%s", name, out)
		}
	}
}

// benchmarkNames lists the Benchmark functions declared in this package's
// test files.
func benchmarkNames(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var names []string
	for _, f := range files {
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Benchmark") {
				names = append(names, fn.Name.Name)
			}
		}
	}
	return names
}
