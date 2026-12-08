package jsserve

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"mar/internal/conformance"
	"mar/internal/parser"
	"mar/internal/runtime"
	"mar/internal/typecheck"
)

// The server's and the browser's halves of conformance.RaiseCases: each case
// is its own program, and the answer is the value or the sentence it raises.
// The phone's half runs from internal/iosbundle.
func TestStdlibRaisesGoJS(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	var programs []json.RawMessage
	for _, c := range conformance.RaiseCases {
		mod, err := parser.Parse(conformance.RaiseProgram(c.Expr))
		if err != nil {
			t.Fatalf("%s: parse: %v", c.Name, err)
		}
		if _, err := typecheck.CheckModule(mod); err != nil {
			t.Fatalf("%s: check: %v", c.Name, err)
		}
		pj, err := json.Marshal(map[string]any{"modules": []any{SerializeModule(mod)}})
		if err != nil {
			t.Fatal(err)
		}
		programs = append(programs, pj)

		var says string
		if loaded, err := runtime.LoadModule(mod); err != nil {
			says = err.Error()
		} else if v, err := loaded.Get("x"); err != nil {
			says = err.Error()
		} else {
			says = strings.Trim(v.Display(), `"`)
		}
		if says != c.Says {
			t.Errorf("%s:\n  server: %s\n  want:   %s", c.Name, says, c.Says)
		}
	}

	dir := t.TempDir()
	all, err := json.Marshal(programs)
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{"runtime.js": []byte(runtimeJS), "programs.json": all, "driver.js": []byte(`
const fs = require('fs');
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const out = JSON.parse(fs.readFileSync(process.argv[3], 'utf8')).map(program => {
  try { return String(globalThis.__marEvalValue(program, '` + conformance.RaiseEntry + `')); }
  catch (e) { return 'THREW: ' + String((e && e.message) || e); }
});
process.stdout.write(JSON.stringify(out));
`)} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(node, filepath.Join(dir, "driver.js"), filepath.Join(dir, "runtime.js"), filepath.Join(dir, "programs.json"))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, stderr.String())
	}
	var answers []string
	if err := json.Unmarshal(out, &answers); err != nil {
		t.Fatalf("driver output: %v\n%s", err, out)
	}
	for i, c := range conformance.RaiseCases {
		got := answers[i]
		if msg, ok := strings.CutPrefix(got, "THREW: "); ok {
			got = msg
		} else if unquoted, err := strconv.Unquote(got); err == nil {
			got = unquoted
		}
		if got != c.Says {
			t.Errorf("%s:\n  browser: %s\n  want:    %s", c.Name, got, c.Says)
		}
	}
}

// The server's and the browser's halves of the scalar sweep
// (conformance.SweepSource). The phone's half runs from internal/iosbundle.
func TestStdlibSweepGoJS(t *testing.T) {
	if testing.Short() {
		t.Skip("evaluates every Unicode scalar; skipped under -short")
	}
	mod, err := parser.Parse(conformance.SweepSource)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := typecheck.CheckModule(mod); err != nil {
		t.Fatalf("typecheck: %v", err)
	}
	loaded, err := runtime.LoadModule(mod)
	if err != nil {
		t.Fatalf("go runtime load: %v", err)
	}
	goVal, err := loaded.Get("results")
	if err != nil {
		t.Fatalf("go runtime get: %v", err)
	}
	_, problems := conformance.CheckSweep("Go", goVal.Display(), nil)
	for _, p := range problems {
		t.Error(p)
	}

	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed; the JS half is skipped")
	}
	// The engine's own Unicode edition, as the scalars \p{Cn} matches.
	unassignedJS := `
const out = [];
for (let r = 0; r <= 0x10FFFF; r++) {
  if (r >= 0xD800 && r <= 0xDFFF || !/\p{Cn}/u.test(String.fromCodePoint(r))) continue;
  const last = out[out.length - 1];
  if (last && last[1] === r - 1) last[1] = r; else out.push([r, r]);
}
process.stdout.write(out.map(([a, b]) => a + '-' + b).join(','));
`
	ranges, err := exec.Command(nodePath, "-e", unassignedJS).Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	unassigned, err := conformance.ParseCodeRanges(string(ranges))
	if err != nil {
		t.Fatal(err)
	}
	skipped, problems := conformance.CheckSweep("JS", runInNode(t, nodePath, mod, conformance.SweepEntry), unassigned)
	for _, p := range problems {
		t.Error(p)
	}
	t.Logf("General_Category compared on every scalar both Unicode editions assign; %d scalars left out "+
		"(Go's edition is %s, node's is %s)", skipped, unicode.Version, nodeUnicode(t, nodePath))
}

func nodeUnicode(t *testing.T, nodePath string) string {
	out, err := exec.Command(nodePath, "-p", "process.versions.unicode").Output()
	if err != nil {
		t.Logf("node unicode version: %v", err)
		return "unknown"
	}
	return strings.TrimSpace(string(out))
}
