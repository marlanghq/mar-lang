package iosbundle

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mar/internal/jsserve"
	"mar/internal/parity"
	"mar/internal/parityfixture"
)

// The phone's half of parityfixture.CmdOrderCases: the real Cmd.perform,
// Random.generate and Cmd.batch builtins, with replies through MarDispatcher,
// driven by a page's update loop on the host through the Swift core.
func TestThePhoneDeliversCmdMessagesInOrder(t *testing.T) {
	swiftc, err := exec.LookPath("swiftc")
	if err != nil {
		t.Skip("swiftc is not installed")
	}
	if testing.Short() {
		t.Skip("compiles the Swift core; not for -short")
	}
	program, err := parity.Compile(parityfixture.CmdOrderSource, jsserve.SerializeModule)
	if err != nil {
		t.Fatalf("compiling the fixture: %v", err)
	}
	dir := t.TempDir()
	programPath := filepath.Join(dir, "program.json")
	if err := os.WriteFile(programPath, program, 0o644); err != nil {
		t.Fatal(err)
	}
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

	args := []string{"--update-order", programPath, "Main.update"}
	for _, c := range parityfixture.CmdOrderCases {
		args = append(args, "Main."+c.Msg)
	}
	out, err := exec.Command(bin, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("driver: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(lines) != len(parityfixture.CmdOrderCases) {
		t.Fatalf("the driver answered %d cases of %d:\n%s", len(lines), len(parityfixture.CmdOrderCases), out)
	}
	for i, c := range parityfixture.CmdOrderCases {
		if lines[i] != c.Log {
			t.Errorf("%s (%s)\n  phone: %s\n  want:  %s", c.Msg, c.Why, lines[i], c.Log)
		}
	}
}
