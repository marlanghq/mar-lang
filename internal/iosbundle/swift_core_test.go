package iosbundle

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mar/internal/jsserve"
	"mar/internal/parityfixture"
	"mar/internal/parser"
	"mar/internal/runtime"
	"mar/internal/typecheck"
)

// The iOS interpreter, driven from the command line.
//
// Everything Swift-side used to need a simulator: build the app with
// xcodebuild, install it, drive it. That is minutes per run, which is why the
// Swift half of a comparison was always the expensive half — and why the web
// half got tests the phone half did not.
//
// It turns out not to be necessary for the INTERPRETER. Of the template's
// Swift files, the ones that make up the interpreter — values, expressions,
// eval, env, the JSON codec, Decimal, the wire shapes, the loader, the
// builtins — import nothing but Foundation. Six symbols from the app around
// them are missing, and `tools/swiftcore/HostStubs.swift` supplies those.
//
// The stubs TRAP rather than answer, on purpose: a stub that returns something
// plausible is the lie the fake browser told for months. Reaching one means
// the probe left the interpreter, and it says so instead of passing.
//
// Assembling takes a copy and about six seconds of swiftc. That is cheap
// enough to compare the phone against the server on any pure value.
func TestTheSwiftInterpreterAgreesWithTheServer(t *testing.T) {
	swiftc, err := exec.LookPath("swiftc")
	if err != nil {
		t.Skip("swiftc is not installed")
	}
	if testing.Short() {
		t.Skip("assembles and compiles the Swift core; not for -short")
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

	// The program is compiled and serialized by THIS repo, so both sides read
	// the same bytes — the comparison is about the two evaluators, not about
	// two ways of writing a fixture.
	programJSON, values := swiftProbeProgram(t)
	progPath := filepath.Join(dir, "program.json")
	if err := os.WriteFile(progPath, programJSON, 0o644); err != nil {
		t.Fatal(err)
	}

	for name, want := range values {
		t.Run(name, func(t *testing.T) {
			out, err := exec.Command(bin, progPath, "Main."+name).CombinedOutput()
			if err != nil {
				t.Fatalf("driver: %v\n%s", err, out)
			}
			got := strings.TrimSpace(string(out))
			if got != want {
				t.Errorf("Main.%s\n  server: %s\n  phone:  %s", name, want, got)
			}
		})
	}
}

// assembleSwiftCore copies the Foundation-only template sources plus the host
// stubs and the driver into dir.
func assembleSwiftCore(t *testing.T, dir string) error {
	t.Helper()
	// The imports that mean "this file is the app, not the interpreter".
	appOnly := []string{
		"SwiftUI", "UIKit", "AVFoundation", "Combine", "Network", "Observation",
		"GameController", "QuartzCore", "Security",
	}
	harness := map[string]string{}
	for _, name := range []string{"HostStubs.swift", "main.swift"} {
		body, err := os.ReadFile(filepath.Join("..", "..", "tools", "swiftcore", name))
		if err != nil {
			return err
		}
		harness[name] = string(body)
	}
	srcDir := filepath.Join("template", "Sources")
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return err
	}
	sources := map[string]string{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".swift") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(srcDir, e.Name()))
		if err != nil {
			return err
		}
		sources[e.Name()] = string(body)
	}
	app := appSideSwift(sources, appOnly, harness["HostStubs.swift"])
	copied := 0
	for name, body := range sources {
		if app[name] {
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			return err
		}
		copied++
	}
	if copied < 15 {
		t.Fatalf("only %d interpreter sources found; the app filter is wrong, not the template", copied)
	}
	for name, body := range harness {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// swiftProbeProgram builds the fixture and answers what the SERVER computes
// for each value, so the Swift side is compared against the other runtime
// rather than against a string written here by hand.
func swiftProbeProgram(t *testing.T) ([]byte, map[string]string) {
	t.Helper()
	const src = parityfixture.Source
	mod, err := parser.Parse(src)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := typecheck.CheckModule(mod); err != nil {
		t.Fatalf("check: %v", err)
	}
	program, err := json.Marshal(map[string]any{"modules": []any{jsserve.SerializeModule(mod)}})
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := runtime.LoadModule(mod)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	want := map[string]string{}
	for _, name := range parityfixture.Names {
		v, ok := loaded.Env.Lookup(name)
		if !ok {
			t.Fatalf("%s is not bound", name)
		}
		s, ok := v.(runtime.VString)
		if !ok {
			t.Fatalf("%s is a %T, not a String", name, v)
		}
		want[name] = s.V
	}
	return program, want
}
