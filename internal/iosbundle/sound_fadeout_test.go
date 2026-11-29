package iosbundle

import (
	"encoding/json"
	"math"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"mar/internal/jsserve"
	"mar/internal/parser"
	"mar/internal/typecheck"
)

// Sound.fadeOut on the phone (ADR 0042), measured where it is heard: what the
// synth's render writes into the output buffer. The web's half is
// internal/jsserve/sound_fadeout_test.go, which reads the gain node the
// runtime builds; this side has no node to read, so it plays.
//
// The engine here is an offline MarSound: the same render the audio thread
// runs, driven a buffer at a time by the driver, with no AVAudioEngine moving
// the clock underneath. Every window below is named by where it falls on that
// clock, and the levels are the loudest sample in it.
const fadeOutSourceIOS = `module FadeConform exposing (..)


long : Sound
long =
    Sound.tone Sound.Square 440 1000


blip : Sound
blip =
    Sound.tone Sound.Square 880 100


tap : Sound
tap =
    Sound.tone Sound.Triangle 660 400


later : Sound
later =
    Sound.sequence [ Sound.rest 400, Sound.tone Sound.Square 440 300 ]


fade : Cmd msg
fade =
    Sound.fadeOut 150
`

const fadeOutDriverSwift = `import Foundation

MainActor.assumeIsolated {
let data = try! Data(contentsOf: URL(fileURLWithPath: CommandLine.arguments[1]))
let program = try! MarJSONCodec.decodeProgram(data)
let env = MarBuiltins.makeEnv()
do {
    for m in program.modules { try MarLoader.load(module: m, into: env) }
} catch {
    FileHandle.standardError.write("mar error: \(error)\n".data(using: .utf8)!)
    exit(2)
}
func value(_ name: String) -> MarValue {
    guard let v = env.lookup("FadeConform." + name) else {
        FileHandle.standardError.write("unbound: \(name)\n".data(using: .utf8)!)
        exit(1)
    }
    return v
}
let long = value("long"), blip = value("blip"), tap = value("tap"), later = value("later")

var out: [String] = []
func put(_ key: String, _ x: Double) { out.append("\(key) \(String(format: "%.12g", x))") }

// An offline engine and how far it has rendered, so a window is asked for by
// the millisecond it ends at rather than by a frame count.
final class Tape {
    let e = MarSound.offlineEngine()
    var at = 0
    func to(_ ms: Double) -> Double {
        let target = Int((ms * 44.1).rounded())
        let p = e.renderPeak(frames: target - at)
        at = target
        return p
    }
}

// 1. A one-shot sounding fades along a line and is then silent and gone. The
// fade starts at 100 ms and runs 150 ms, so it is a third of the way down to
// nothing at 200 ms and over at 250 ms.
do {
    let t = Tape()
    t.e.playOnce(long)
    put("fade.before", t.to(100))
    t.e.fadeOut(150)
    _ = t.to(200)
    put("fade.late", t.to(225))
    _ = t.to(250)
    put("fade.after", t.to(400))
    put("fade.voices", Double(t.e.liveVoiceCount))
}

// 2. A one-shot booked to start after the fade has ended never sounds: the note
// of "later" is due at 420 ms and the fade is over at 200 ms. The control
// proves the note is there to lose.
do {
    let t = Tape()
    t.e.playOnce(later)
    _ = t.to(50)
    t.e.fadeOut(150)
    put("pending.faded", t.to(1000))
    put("pending.voices", Double(t.e.liveVoiceCount))
    let c = Tape()
    c.e.playOnce(later)
    put("pending.control", c.to(1000))
}

// 3. A Sound.play right after the fade, in the same batch, is heard whole: once
// the faded music is gone the tap is exactly what it is when played alone.
do {
    let t = Tape()
    t.e.playOnce(long)
    _ = t.to(100)
    t.e.fadeOut(150)
    t.e.playOnce(tap)
    _ = t.to(260)
    put("batch.tap", t.to(500))
    let c = Tape()
    _ = c.to(100)
    c.e.playOnce(tap)
    _ = c.to(260)
    put("batch.control", c.to(500))
}

// 4. Subscriptions are not the fade's. A Sound.once and a Sound.loop play next
// to a one-shot that is faded, and sound on exactly as they do with no fade.
do {
    let t = Tape()
    let h = t.e.startOnce(long)
    t.e.playOnce(blip)
    _ = t.to(100)
    t.e.fadeOut(150)
    _ = t.to(260)
    put("once.faded", t.to(400))
    t.e.stop(h)
    let c = Tape()
    let hc = c.e.startOnce(long)
    c.e.playOnce(blip)
    _ = c.to(260)
    put("once.control", c.to(400))
    c.e.stop(hc)
}
do {
    let t = Tape()
    let h = t.e.startLoop(long)
    t.e.playOnce(blip)
    _ = t.to(100)
    t.e.fadeOut(150)
    _ = t.to(260)
    put("loop.faded", t.to(400))
    t.e.stop(h)
    let c = Tape()
    let hc = c.e.startLoop(long)
    c.e.playOnce(blip)
    _ = c.to(260)
    put("loop.control", c.to(400))
    c.e.stop(hc)
}

// 5. A second fade takes what was played since the first and leaves the first
// fade's line alone. The blip (120 to 220 ms) is gone by 170 ms; the long tone
// goes on down its 1000 ms line exactly as it does with no second fade.
do {
    let t = Tape()
    t.e.playOnce(long)
    _ = t.to(100)
    t.e.fadeOut(1000)
    t.e.playOnce(blip)
    _ = t.to(150)
    t.e.fadeOut(20)
    _ = t.to(180)
    put("second.first", t.to(300))
    let c = Tape()
    c.e.playOnce(long)
    _ = c.to(100)
    c.e.fadeOut(1000)
    _ = c.to(180)
    put("second.control", c.to(300))
}

// 6. The builtin is a Cmd tagged soundFadeOut that runs; on the shared engine,
// where nothing was played, it has nothing to fade. And a page beneath a sheet
// may play a sound but may not fade them all, the sheet's included.
if case .effect(let eff) = value("fade") {
    out.append("builtin.tag \(eff.tag)")
    _ = try? eff.run()
} else {
    out.append("builtin.tag none")
}
let beneathFade = MarDispatcher.shared.issuing({ _ in }, showing: .beneath) {
    MarDispatcher.shared.refusedFromCovered("Sound.fadeOut")
}
let beneathPlay = MarDispatcher.shared.issuing({ _ in }, showing: .beneath) {
    MarDispatcher.shared.refusedFromCovered("Sound.play")
}
out.append("beneath.fadeRefused \(beneathFade)")
out.append("beneath.playRefused \(beneathPlay)")

FileHandle.standardOutput.write(out.joined(separator: "\n").data(using: .utf8)!)
}
`

func TestFadeOutOnIOSQuietsOnlyTheOneShots(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles the Swift runtime; skipped under -short")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("the Swift runtime needs the Apple SDKs (Security, AVFoundation, Network)")
	}
	swiftc, err := exec.LookPath("swiftc")
	if err != nil {
		t.Skip("swiftc not installed")
	}

	mod, err := parser.Parse(fadeOutSourceIOS)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := typecheck.CheckModule(mod); err != nil {
		t.Fatalf("typecheck: %v", err)
	}
	programJSON, err := json.Marshal(map[string]any{"modules": []any{jsserve.SerializeModule(mod)}})
	if err != nil {
		t.Fatalf("marshal program: %v", err)
	}

	dir := t.TempDir()
	shimmed := extractHeadlessSwift(t, dir)
	assertShimsHideNoStdlib(t, shimmed)
	write(t, filepath.Join(dir, "program.json"), programJSON)
	write(t, filepath.Join(dir, "_headless_shims.swift"), []byte(swiftDisplayShims))
	write(t, filepath.Join(dir, "main.swift"), []byte(fadeOutDriverSwift))
	sources, err := filepath.Glob(filepath.Join(dir, "*.swift"))
	if err != nil || len(sources) == 0 {
		t.Fatalf("no Swift sources to compile: %v", err)
	}
	bin := filepath.Join(dir, "fadeout")
	if out, err := exec.Command(swiftc, append([]string{"-o", bin}, sources...)...).CombinedOutput(); err != nil {
		t.Fatalf("swiftc: %v\n%s", err, out)
	}
	cmd := exec.Command(bin, filepath.Join(dir, "program.json"))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("swift run: %v\n%s", err, stderr.String())
	}

	got := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if k, v, ok := strings.Cut(line, " "); ok {
			got[k] = v
		}
	}
	num := func(k string) float64 {
		t.Helper()
		v, err := strconv.ParseFloat(got[k], 64)
		if err != nil {
			t.Fatalf("the driver printed no number for %s (output: %q)", k, raw)
		}
		return v
	}
	same := func(a, b float64) bool { return math.Abs(a-b) <= 1e-9 }

	// 1. Faded along a line, then silent, then let go.
	before, late := num("fade.before"), num("fade.late")
	if before < 0.05 {
		t.Fatalf("the one-shot never sounded before the fade (peak %g), so nothing below means anything", before)
	}
	// 100 to 125 ms into a 150 ms line the level runs from 1/3 down to 1/6, so
	// the loudest sample of that window is a third of full. A cut reads 0 and a
	// fade that never happened reads 1.
	if r := late / before; r < 0.25 || r > 0.4 {
		t.Errorf("100 ms into a 150 ms fade the one-shot is at %.3f of its level; a straight line puts it at 1/3", r)
	}
	if v := num("fade.after"); v != 0 {
		t.Errorf("the one-shot still sounds after its fade ended (peak %g)", v)
	}
	if v := num("fade.voices"); v != 0 {
		t.Errorf("%g faded voice(s) still held by the engine after the fade; they should be dropped", v)
	}

	// 2. Booked to start after the fade: never heard.
	if v := num("pending.control"); v < 0.05 {
		t.Fatalf("the delayed note does not sound even without a fade (peak %g)", v)
	}
	if v := num("pending.faded"); v != 0 {
		t.Errorf("a note booked to start after the fade ended was heard anyway (peak %g)", v)
	}
	if v := num("pending.voices"); v != 0 {
		t.Errorf("%g voice(s) booked before the fade are still held after it", v)
	}

	// 3. Played right after the fade, in the same batch: heard whole.
	if a, b := num("batch.tap"), num("batch.control"); b < 0.05 || !same(a, b) {
		t.Errorf("a Sound.play right after the fade came out at peak %g; played alone it is %g", a, b)
	}

	// 4. Subscriptions: untouched.
	for _, sub := range []string{"once", "loop"} {
		if a, b := num(sub+".faded"), num(sub+".control"); b < 0.05 || !same(a, b) {
			t.Errorf("Sound.%s was touched by the fade: peak %g, and %g without it", sub, a, b)
		}
	}

	// 5. A second fade leaves the first one's line alone.
	if a, b := num("second.first"), num("second.control"); b < 0.05 || !same(a, b) {
		t.Errorf("after a second fade the first fade's sound peaks at %g; with no second fade it is %g "+
			"(the second fade touched it, or its own one-shot was not faded)", a, b)
	}

	// 6. The builtin and its refusal.
	if got["builtin.tag"] != "soundFadeOut" {
		t.Errorf("Sound.fadeOut 150 evaluated to %q, want an effect tagged soundFadeOut", got["builtin.tag"])
	}
	if got["beneath.fadeRefused"] != "true" || got["beneath.playRefused"] != "false" {
		t.Errorf("beneath a sheet: fade refused=%s, play refused=%s; want the fade refused and the play let through",
			got["beneath.fadeRefused"], got["beneath.playRefused"])
	}
}
