package iosbundle

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"mar/internal/conformance"
	"mar/internal/jsserve"
	"mar/internal/project"
)

// The Swift half of the `number` dictionary program (ADR 0045); Go and JS run
// it from internal/jsserve. A definition polymorphic over `number` that holds
// an integer literal gets the member its caller asked for, inside its own
// module and from another one.
func TestNumberDictionariesSwift(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles the Swift runtime; skipped under -short")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("the Swift runtime needs the Apple SDKs (Security, AVFoundation, Network)")
	}
	swiftc, err := exec.LookPath("swiftc")
	if err != nil {
		t.Skip("swiftc not installed; skipping the Swift run")
	}

	src := t.TempDir()
	for name, body := range conformance.NumDictSources {
		write(t, filepath.Join(src, name), []byte(body))
	}
	_, mods, err := project.LoadIntoEnvForRuntime(filepath.Join(src, "Main.mar"), nil)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	serialized := make([]any, len(mods))
	for i, m := range mods {
		serialized[i] = jsserve.SerializeModule(m)
	}
	programJSON, err := json.Marshal(map[string]any{"modules": serialized, "entry": conformance.NumDictEntry})
	if err != nil {
		t.Fatalf("marshal program: %v", err)
	}

	dir := t.TempDir()
	extractHeadlessSwift(t, dir)
	write(t, filepath.Join(dir, "program.json"), programJSON)
	write(t, filepath.Join(dir, "_headless_shims.swift"), []byte(swiftDisplayShims))
	write(t, filepath.Join(dir, "main.swift"), []byte(swiftDriver))
	sources, err := filepath.Glob(filepath.Join(dir, "*.swift"))
	if err != nil || len(sources) == 0 {
		t.Fatalf("no Swift sources to compile: %v", err)
	}
	bin := filepath.Join(dir, "numdict")
	if out, err := exec.Command(swiftc, append([]string{"-o", bin}, sources...)...).CombinedOutput(); err != nil {
		t.Fatalf("swiftc: %v\n%s", err, out)
	}

	run := exec.Command(bin, filepath.Join(dir, "program.json"), conformance.NumDictEntry)
	var stderr strings.Builder
	run.Stderr = &stderr
	out, err := run.Output()
	if err != nil {
		t.Fatalf("swift run: %v\n%s", err, stderr.String())
	}
	for _, p := range conformance.CheckNumDict("Swift", strings.TrimSpace(string(out))) {
		t.Error(p)
	}
}
