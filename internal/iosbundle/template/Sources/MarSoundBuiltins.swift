// The Sound module's builtins (Sound.tone, Sound.play, Sound.loop and the
// rest): the .mar builders that assemble an opaque Sound value, and the Cmds
// and Subs that hand it to the engine (MarSound).

import Foundation

extension MarSound {
    // MARK: builtin registration

    static func register(_ env: Env) {
        // The Sound.Wave constructors (Square/Triangle/Sawtooth/Noise) come
        // from the generated registry: see MarBuiltinCtors.swift.

        // --- builders: assemble the opaque Sound value ---
        // A fresh voice's fields, built once: each voice copies them and sets
        // its wave, freq and ms.
        let voiceDefaults: [String: MarValue] = [
            "wave": .string(""), "freq": .int(0), "ms": .int(0),
            "endFreq": .int(0), "holdMs": .int(0), "volume": .int(60),
            "delayMs": .int(0), "duty": .int(0), "vibDepth": .int(0),
            "vibRate": .int(0), "tremDepth": .int(0), "tremRate": .int(0), "arp": .unit,
            "lowCut": .int(0), "highCut": .int(0),
            "decay": .int(0), "sustain": .int(100), "detune": .int(0),
            "pan": .int(0)
        ]
        let voiceOrder = [
            "wave", "freq", "ms", "endFreq", "holdMs", "volume", "delayMs", "duty",
            "vibDepth", "vibRate", "tremDepth", "tremRate", "arp", "lowCut", "highCut",
            "decay", "sustain", "detune", "pan"]
        func mkVoice(wave: String, freq: Int, ms: Int) -> MarValue {
            var fields = voiceDefaults
            fields["wave"] = .string(wave)
            fields["freq"] = .int(freq)
            fields["ms"] = .int(ms)
            return .record(fields: fields, order: voiceOrder)
        }
        func mkSound(_ voices: [MarValue]) -> MarValue { .ctor(tag: "__Snd", args: [.list(voices)]) }
        func voicesOfVal(_ snd: MarValue) -> [MarValue] {
            if case .ctor(let t, let a) = snd, t == "__Snd", let f = a.first, case .list(let xs) = f { return xs }
            return []
        }
        func setField(_ rec: MarValue, _ key: String, _ val: MarValue) -> MarValue {
            guard case .record(var f, let order) = rec else { return rec }
            f[key] = val
            return .record(fields: f, order: order)
        }
        // ONE RULE: a combinator patches EVERY voice. `patchLast` is gone.
        //
        // Half the combinators used to patch only the LAST voice, and nothing in
        // the type said which half. `Sound.lowCut 800 (chord [bass, lead])` filtered
        // the lead and left the bass wide open -- no error, just a mix that was
        // quietly wrong. It cost a real evening: two takes of the same guitar part
        // measured 1.2 dB apart and the code was identical, because a `chord` had
        // moved inside the filter. A rule you cannot see in the type has to be the
        // rule that surprises nobody, so every combinator now distributes.
        //
        // What you lose is reaching the last layer implicitly. What you get back is
        // saying it: build that layer, patch it, and put it in the chord.
        func patchAll(_ snd: MarValue, _ f: (MarValue) -> MarValue) -> MarValue {
            mkSound(voicesOfVal(snd).map(f))
        }
        func intArg(_ v: MarValue) -> Int { if case .int(let n) = v { return n }; return 0 }
        func fieldInt(_ rec: MarValue, _ key: String, _ dflt: Int) -> Int {
            guard case .record(let f, _) = rec else { return dflt }
            if case .int(let n)? = f[key] { return n }
            return dflt
        }

        env.defineFn("soundTone", "Sound.tone", 3) { a in
            let wave: String = { if case .ctor(let t, _) = a[0] { return t }; return "Square" }()
            return mkSound([mkVoice(wave: wave, freq: intArg(a[1]), ms: intArg(a[2]))])
        }
        env.defineFn("soundVolume", "Sound.volume", 2) { a in
            patchAll(a[1]) { setField($0, "volume", .int(max(0, min(100, intArg(a[0]))))) }
        }
        env.defineFn("soundSweep", "Sound.sweep", 2) { a in patchAll(a[1]) { setField($0, "endFreq", .int(intArg(a[0]))) } }
        env.defineFn("soundLowCut", "Sound.lowCut", 2) { a in patchAll(a[1]) { setField($0, "lowCut", .int(max(0, intArg(a[0])))) } }
        env.defineFn("soundHighCut", "Sound.highCut", 2) { a in patchAll(a[1]) { setField($0, "highCut", .int(max(0, intArg(a[0])))) } }
        env.defineFn("soundHoldPitch", "Sound.holdPitch", 2) { a in patchAll(a[1]) { setField($0, "holdMs", .int(intArg(a[0]))) } }
        env.defineFn("soundAttack", "Sound.attack", 2) { a in patchAll(a[1]) { setField($0, "attack", .int(max(0, intArg(a[0])))) } }
        env.defineFn("soundRelease", "Sound.release", 2) { a in patchAll(a[1]) { setField($0, "release", .int(max(0, intArg(a[0])))) } }
        // decay : fall time in ms, then the level to hold, as a percent of this
        // voice's own volume. patchAll for the same reason attack and release are:
        // a chord is one note on several oscillators, so a per-layer envelope
        // would make it click and speak twice.
        env.defineFn("soundDecay", "Sound.decay", 3) { a in
            patchAll(a[2]) {
                setField(setField($0, "decay", .int(max(0, intArg(a[0])))),
                         "sustain", .int(max(0, min(100, intArg(a[1])))))
            }
        }
        // pan : -100 hard left, 0 centre, +100 hard right. Clamped here and again
        // in panGains, because the law reads pan directly and an unclamped 400
        // would produce a NEGATIVE gain: a polarity inversion three times too
        // loud, which cancels against the other voices instead of falling silent.
        env.defineFn("soundPan", "Sound.pan", 2) { a in patchAll(a[1]) { setField($0, "pan", .int(max(-100, min(100, intArg(a[0]))))) } }
        env.defineFn("soundDuty", "Sound.duty", 2) { a in patchAll(a[1]) { setField($0, "duty", .int(max(1, min(99, intArg(a[0]))))) } }
        // detune : signed cents.
        //
        // A unison is layers that DIFFER, so the way to write one is a chord of
        // two separately detuned tones -- not one detune over both, which now
        // (correctly) moves them together.
        //
        // Clamped to two octaves: past that it has stopped being a detune and
        // become a transpose, which Sound.transpose says better.
        env.defineFn("soundDetune", "Sound.detune", 2) { a in
            patchAll(a[1]) { setField($0, "detune", .int(max(-2400, min(2400, intArg(a[0]))))) }
        }
        env.defineFn("soundVibrato", "Sound.vibrato", 3) { a in
            patchAll(a[2]) {
                setField(setField($0, "vibDepth", .int(max(0, intArg(a[0])))), "vibRate", .int(max(1, intArg(a[1]))))
            }
        }
        // tremolo : the wobble in LOUDNESS, as vibrato is the wobble in pitch.
        // Depth is a percentage of the voice's own level rather than cents,
        // because that is the unit amplitude has; rate is Hz, as there. Clamped
        // at 100, past which there is nothing left to take away.
        env.defineFn("soundTremolo", "Sound.tremolo", 3) { a in
            patchAll(a[2]) {
                setField(setField($0, "tremDepth", .int(max(0, min(100, intArg(a[0]))))),
                         "tremRate", .int(max(1, intArg(a[1]))))
            }
        }
        // arp : SEMITONE OFFSETS from the voice's own pitch, cycled fast on one
        // oscillator -- the chiptune trick for a chord from a single channel. They
        // used to be absolute Hz while the reference said semitones; relative is
        // both the documented API and the correct one, because it distributes over
        // a chord and it survives Sound.transpose. With absolute Hz a transposed
        // passage moved its base note and left the arpeggio in the old key.
        env.defineFn("soundArp", "Sound.arp", 2) { a in
            let list: MarValue = { if case .list = a[0] { return a[0] }; return .list([]) }()
            return patchAll(a[1]) { setField($0, "arp", list) }
        }
        // gain : a percentage OF the current level, so it lowers a part without
        // touching the balance inside it. `volume` is absolute and cannot say this.
        env.defineFn("soundGain", "Sound.gain", 2) { a in
            let pct = max(0, intArg(a[0]))
            return patchAll(a[1]) {
                setField($0, "volume", .int(max(0, min(100, Int((Double(fieldInt($0, "volume", 60)) * Double(pct) / 100).rounded())))))
            }
        }
        // sweepBy : bend by a musical distance rather than to a fixed frequency,
        // so a chord keeps its intervals. A rest has no pitch and is left alone.
        env.defineFn("soundSweepBy", "Sound.sweepBy", 2) { a in
            let cents = Double(intArg(a[0]))
            return patchAll(a[1]) {
                let f = fieldInt($0, "freq", 0)
                if f == 0 { return $0 }
                return setField($0, "endFreq", .int(max(1, Int((Double(f) * pow(2, cents / 1200)).rounded()))))
            }
        }
        // transpose : the same passage, n semitones away. Moves the pitch and any
        // sweep target with it; the arpeggio is offsets and therefore already
        // moves. A rest and an unpitched noise voice (freq 0) both stay put.
        env.defineFn("soundTranspose", "Sound.transpose", 2) { a in
            let r = pow(2, Double(intArg(a[0])) / 12)
            return patchAll(a[1]) {
                var v = $0
                let f = fieldInt(v, "freq", 0)
                if f != 0 { v = setField(v, "freq", .int(max(1, Int((Double(f) * r).rounded())))) }
                let e = fieldInt(v, "endFreq", 0)
                if e != 0 { v = setField(v, "endFreq", .int(max(1, Int((Double(e) * r).rounded())))) }
                return v
            }
        }
        // stretch : the same passage at a percentage of its speed. 50 is half
        // speed, 200 is double. EVERY time in the voice scales -- its length, its
        // place in the sequence, and its envelope -- because a note played at half
        // speed is a longer note, not a short note that arrives late.
        env.defineFn("soundStretch", "Sound.stretch", 2) { a in
            let k = Double(max(1, intArg(a[0]))) / 100
            func at(_ x: Int) -> Int { max(0, Int((Double(x) / k).rounded())) }
            return patchAll(a[1]) {
                // Scale the END of the note, not its LENGTH. Rounding each
                // duration on its own breaks the one invariant a chord has --
                // every voice must span the same total ms -- because two voices
                // that ended together can round apart by a millisecond, and
                // under Sound.loop that millisecond accumulates on every pass
                // until the parts are playing different music. Rounding the
                // absolute end time instead gives every voice that ended at T
                // the same new end, so a chord that was square stays square.
                let start = fieldInt($0, "delayMs", 0)
                let end = start + fieldInt($0, "ms", 0)
                var v = setField($0, "delayMs", .int(at(start)))
                v = setField(v, "ms", .int(max(1, at(end) - at(start))))
                for key in ["holdMs", "attack", "release", "decay"] {
                    v = setField(v, key, .int(at(fieldInt(v, key, 0))))
                }
                return v
            }
        }
        env.defineFn("soundRest", "Sound.rest", 1) { a in
            mkSound([setField(setField(mkVoice(wave: "Rest", freq: 0, ms: intArg(a[0])), "volume", .int(0)), "wave", .string("Rest"))])
        }
        env.defineFn("soundChord", "Sound.chord", 1) { a in
            guard case .list(let parts) = a[0] else { return mkSound([]) }
            return mkSound(parts.flatMap { voicesOfVal($0) })
        }
        env.defineFn("soundSequence", "Sound.sequence", 1) { a in
            guard case .list(let parts) = a[0] else { return mkSound([]) }
            var out: [MarValue] = []; var off = 0
            for part in parts {
                var span = 0
                for voice in voicesOfVal(part) {
                    let base = { if case .record(let f, _) = voice, case .int(let n)? = f["delayMs"] { return n }; return 0 }()
                    let ms = { if case .record(let f, _) = voice, case .int(let n)? = f["ms"] { return n }; return 0 }()
                    out.append(setField(voice, "delayMs", .int(base + off)))
                    span = max(span, base + ms)
                }
                off += span
            }
            return mkSound(out)
        }

        // --- play (Cmd) + loop/ambient/once (Sub) + app controls ---
        env.defineFn("soundPlay", "Sound.play", 1) { a in
            let snd = a[0]
            return .effect(MarEffect(tag: "soundPlay") {
                // A page that is not on screen does not play sound behind the
                // one that is (MarDispatcher.refusedFromCovered).
                if !MarDispatcher.shared.refusedFromCovered("Sound.play") { MarSound.shared.playOnce(snd) }
                return .unit
            })
        }
        func soundSub(_ mode: String, _ snd: MarValue) -> MarValue {
            .ctor(tag: "__Sub", args: [.ctor(tag: "__SubSound", args: [.string(mode), snd])])
        }
        env.defineFn("soundLoop", "Sound.loop", 1) { a in soundSub("loop", a[0]) }
        env.defineFn("soundVoice", "Sound.voice", 1) { a in soundSub("voice", a[0]) }
        env.defineFn("soundGlide", "Sound.glide", 1) { a in soundSub("glide", a[0]) }
        env.defineFn("soundOnce", "Sound.once", 1) { a in soundSub("once", a[0]) }
        env.defineFn("soundSetMuted", "Sound.setMuted", 1) { a in
            let b: Bool = { if case .bool(let x) = a[0] { return x }; return false }()
            return .effect(MarEffect(tag: "soundSetMuted") { MarSound.shared.setMuted(b); return .unit })
        }
        env.defineFn("soundMaster", "Sound.master", 1) { a in
            let n = intArg(a[0])
            return .effect(MarEffect(tag: "soundMaster") { MarSound.shared.setMaster(n); return .unit })
        }
        env.defineFn("soundFadeOut", "Sound.fadeOut", 1) { a in
            let ms = max(0, intArg(a[0]))
            return .effect(MarEffect(tag: "soundFadeOut") {
                // Refused for any page not on top, the one beneath a sheet
                // included: one-shots belong to no page, so its fade would
                // quiet the sheet's sounds too (ADR 0042).
                if !MarDispatcher.shared.refusedFromCovered("Sound.fadeOut") { MarSound.shared.fadeOut(ms) }
                return .unit
            })
        }

        // Note helpers: octave -> Hz (equal temperament, A4 = 440). Written as
        // literal defineFn calls (not a loop) so the drift test sees the names.
        func noteHz(_ semi: Int, _ oct: Int) -> Int {
            let midi = 12 * (oct + 1) + semi
            return Int((440 * pow(2, Double(midi - 69) / 12)).rounded())
        }
        env.defineFn("soundPitch_c",   "Sound.c",   1) { a in .int(noteHz(0, intArg(a[0]))) }
        env.defineFn("soundPitch_cs",  "Sound.cs",  1) { a in .int(noteHz(1, intArg(a[0]))) }
        env.defineFn("soundPitch_d",   "Sound.d",   1) { a in .int(noteHz(2, intArg(a[0]))) }
        env.defineFn("soundPitch_ds",  "Sound.ds",  1) { a in .int(noteHz(3, intArg(a[0]))) }
        env.defineFn("soundPitch_e",   "Sound.e",   1) { a in .int(noteHz(4, intArg(a[0]))) }
        env.defineFn("soundPitch_f",   "Sound.f",   1) { a in .int(noteHz(5, intArg(a[0]))) }
        env.defineFn("soundPitch_fs",  "Sound.fs",  1) { a in .int(noteHz(6, intArg(a[0]))) }
        env.defineFn("soundPitch_g",   "Sound.g",   1) { a in .int(noteHz(7, intArg(a[0]))) }
        env.defineFn("soundPitch_gs",  "Sound.gs",  1) { a in .int(noteHz(8, intArg(a[0]))) }
        env.defineFn("soundPitch_a",   "Sound.a",   1) { a in .int(noteHz(9, intArg(a[0]))) }
        env.defineFn("soundPitch_as_", "Sound.as_", 1) { a in .int(noteHz(10, intArg(a[0]))) }
        env.defineFn("soundPitch_b",   "Sound.b",   1) { a in .int(noteHz(11, intArg(a[0]))) }
    }
}
