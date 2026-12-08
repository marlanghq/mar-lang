package iosbundle

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mar/internal/conformance"
	"mar/internal/jsserve"
	"mar/internal/parser"
	"mar/internal/typecheck"
)

// The phone's halves of conformance.RaiseCases and the scalar sweep, run by
// TestStdlibSwiftConformance with the binary it builds; Go and JS run them
// from internal/jsserve.

// swiftProgram checks src and writes it where bin can read it.
func swiftProgram(t *testing.T, dir, name, src string) string {
	t.Helper()
	mod, err := parser.Parse(src)
	if err != nil {
		t.Fatalf("%s: parse: %v", name, err)
	}
	if _, err := typecheck.CheckModule(mod); err != nil {
		t.Fatalf("%s: check: %v", name, err)
	}
	pj, err := json.Marshal(map[string]any{"modules": []any{jsserve.SerializeModule(mod)}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name+".json")
	write(t, path, pj)
	return path
}

// swiftRaises answers each RaiseCases program on the phone: the value, or
// the sentence of the error that stopped loading it.
func swiftRaises(t *testing.T, bin, dir string) {
	for _, c := range conformance.RaiseCases {
		prog := swiftProgram(t, dir, "raise-"+c.Name, conformance.RaiseProgram(c.Expr))
		run := exec.Command(bin, prog, conformance.RaiseEntry)
		var stderr strings.Builder
		run.Stderr = &stderr
		out, err := run.Output()
		if err == nil {
			if got := string(out); got != c.Says {
				t.Errorf("%s:\n  phone: %s\n  want:  %s", c.Name, got, c.Says)
			}
			continue
		}
		// The driver reports a load error as `mar error: message("…")`; a
		// crash prints no such line, and neither does a different sentence.
		if !strings.Contains(stderr.String(), `mar error: message("`+c.Says+`")`) {
			t.Errorf("%s:\n  phone: %v %s\n  want:  %s", c.Name, err, stderr.String(), c.Says)
		}
	}
}

// swiftUnassigned lists the scalars the host Swift standard library leaves
// unassigned, as "lo-hi" ranges: the edition CheckSweep has to allow for.
const swiftUnassigned = `var out: [String] = []
var lo: UInt32 = 0
var hi: UInt32 = 0
var open = false
for v in UInt32(0)...0x10FFFF {
    guard let s = Unicode.Scalar(v), s.properties.generalCategory == .unassigned else { continue }
    if open && hi == v - 1 { hi = v; continue }
    if open { out.append("\(lo)-\(hi)") }
    lo = v; hi = v; open = true
}
if open { out.append("\(lo)-\(hi)") }
print(out.joined(separator: ","))
`

// swiftSweep runs the scalar sweep on the phone.
func swiftSweep(t *testing.T, swiftc, bin, dir string) {
	prog := swiftProgram(t, dir, "sweep", conformance.SweepSource)
	run := exec.Command(bin, prog, conformance.SweepEntry)
	var stderr strings.Builder
	run.Stderr = &stderr
	out, err := run.Output()
	if err != nil {
		t.Fatalf("swift run: %v\n%s", err, stderr.String())
	}

	src := filepath.Join(dir, "unassigned.swift")
	write(t, src, []byte(swiftUnassigned))
	lister := filepath.Join(dir, "unassigned")
	if o, err := exec.Command(swiftc, "-O", "-o", lister, src).CombinedOutput(); err != nil {
		t.Fatalf("swiftc: %v\n%s", err, o)
	}
	ranges, err := exec.Command(lister).Output()
	if err != nil {
		t.Fatalf("unassigned: %v", err)
	}
	unassigned, err := conformance.ParseCodeRanges(string(ranges))
	if err != nil {
		t.Fatal(err)
	}
	skipped, problems := conformance.CheckSweep("Swift", string(out), unassigned)
	for _, p := range problems {
		t.Error(p)
	}
	t.Logf("General_Category compared on every scalar both Unicode editions assign; %d scalars left out", skipped)
}
