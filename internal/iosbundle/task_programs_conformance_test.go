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

// swiftTaskDriver is swiftDriver for an entry that is a `Task String`: it
// runs the Task and writes the String it produces.
const swiftTaskDriver = `import Foundation

MainActor.assumeIsolated {
let data = try! Data(contentsOf: URL(fileURLWithPath: CommandLine.arguments[1]))
let program = try! MarJSONCodec.decodeProgram(data)
let env = MarBuiltins.makeEnv()
do {
    for m in program.modules { try MarLoader.load(module: m, into: env) }
    guard let v = env.lookup(CommandLine.arguments[2]) else {
        FileHandle.standardError.write("unbound: \(CommandLine.arguments[2])\n".data(using: .utf8)!)
        exit(1)
    }
    guard case .effect(let task) = v else {
        FileHandle.standardError.write("not a Task: \(v)\n".data(using: .utf8)!)
        exit(1)
    }
    let produced = try task.run()
    guard case .string(let s) = produced else {
        FileHandle.standardError.write("the Task did not produce a String: \(produced)\n".data(using: .utf8)!)
        exit(1)
    }
    FileHandle.standardOutput.write(s.data(using: .utf8)!)
} catch {
    FileHandle.standardError.write("mar error: \(error)\n".data(using: .utf8)!)
    exit(2)
}
}
`

// The Swift half of conformance.TaskPrograms; Go and JS run them from
// internal/jsserve. `<-` reaches the runtime as Task.andThen, a record-alias
// constructor as the lambda of the alias its name means in its module, and
// List.sum or List.product over Decimal as the native that takes the
// dictionary, whatever the program itself defines.
func TestTaskProgramsSwift(t *testing.T) {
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

	// One build of the headless runtime runs every program: the program
	// and its entry are arguments.
	dir := t.TempDir()
	extractHeadlessSwift(t, dir)
	write(t, filepath.Join(dir, "_headless_shims.swift"), []byte(swiftDisplayShims))
	write(t, filepath.Join(dir, "main.swift"), []byte(swiftTaskDriver))
	sources, err := filepath.Glob(filepath.Join(dir, "*.swift"))
	if err != nil || len(sources) == 0 {
		t.Fatalf("no Swift sources to compile: %v", err)
	}
	bin := filepath.Join(dir, "taskprograms")
	if out, err := exec.Command(swiftc, append([]string{"-o", bin}, sources...)...).CombinedOutput(); err != nil {
		t.Fatalf("swiftc: %v\n%s", err, out)
	}

	for _, p := range conformance.TaskPrograms {
		t.Run(p.Name, func(t *testing.T) {
			src := t.TempDir()
			for name, body := range p.Sources {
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
			programJSON, err := json.Marshal(map[string]any{"modules": serialized, "entry": p.Entry})
			if err != nil {
				t.Fatalf("marshal program: %v", err)
			}
			programPath := filepath.Join(src, "program.json")
			write(t, programPath, programJSON)

			run := exec.Command(bin, programPath, p.Entry)
			var stderr strings.Builder
			run.Stderr = &stderr
			out, err := run.Output()
			if err != nil {
				t.Fatalf("swift run: %v\n%s", err, stderr.String())
			}
			for _, problem := range p.Check("Swift", string(out)) {
				t.Error(problem)
			}
		})
	}
}
