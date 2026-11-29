package jsserve

import "testing"

// Browsers keep a new AudioContext suspended until the page's first tap or
// key, and a suspended context's clock does not move: every one-shot booked
// against it lands on the same frozen instant, and the tap that resumes the
// context lets the whole pile go as one chord (a title screen whose music is
// one Sound.play a beat piles up about 16 notes a second).
//
// So a one-shot asked for while the context is stopped is dropped, unless a
// tap is waking it: resume() answers asynchronously, so the tap's own sound is
// asked for while the context still reads 'suspended', and must still play.
const lockedContextSrc = `module Chirp exposing (..)


beep : Cmd msg
beep =
    Sound.play (Sound.tone Sound.Square 440 100)
`

// A fake AudioContext that starts suspended and refuses resume() unless a tap
// is in progress (`tapping`), as the autoplay rule does. Every start() is
// counted: that is what would sound.
const lockedContextHarness = `
const fs = require('fs');
let state = 'suspended';
let tapping = false;
let starts = 0;
const param = () => ({
  value: 0,
  setValueAtTime() {}, setTargetAtTime() {}, cancelScheduledValues() {},
  linearRampToValueAtTime() {}, exponentialRampToValueAtTime() {},
});
function mk(kind, extra) {
  return Object.assign({
    connect(dst) { return dst; },
    disconnect() {}, setPeriodicWave() {}, stop() {},
    start() { if (kind === 'osc' || kind === 'src') starts++; },
  }, extra);
}
// resume() inside a tap settles a moment later, the way the browser answers:
// the state flips on a later task, not during the tap's handlers.
let answered = Promise.resolve();
const ctx = {
  currentTime: 0, sampleRate: 44100,
  get state() { return state; },
  resume() {
    if (!tapping) return new Promise(() => {});   // refused: never settles
    answered = new Promise((res) => setTimeout(() => { state = 'running'; res(); }, 0));
    return answered;
  },
  destination: { connect() {} },
  createGain: () => mk('gain', { gain: param() }),
  createOscillator: () => mk('osc', { frequency: param(), detune: param(), type: '' }),
  createBufferSource: () => mk('src', { playbackRate: param(), detune: param(), buffer: null, loop: false }),
  createBiquadFilter: () => mk('biquad', { frequency: param(), Q: param(), type: '' }),
  createBuffer: (ch, len) => ({ getChannelData: () => new Float32Array(len) }),
  createPeriodicWave: () => ({}),
  createWaveShaper: () => mk('shaper', { curve: null, oversample: '' }),
};
const listeners = {};
globalThis.window = { AudioContext: function () { return ctx; } };
globalThis.document = { addEventListener(kind, fn) { listeners[kind] = fn; } };
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
globalThis.__marTestArmAudioUnlock();
const evalRaw = globalThis.__marEvalRaw || window.__marEvalRaw;
const beep = () => evalRaw(program, 'Chirp.beep').run();
`

func TestOneShotsWaitingForTheFirstTapDoNotPileUp(t *testing.T) {
	got := runSoundDriverSrc(t, lockedContextSrc, lockedContextHarness+`
(async () => {
  // Five seconds of a title screen before anyone taps: a beat a step.
  for (let i = 0; i < 20; i++) beep();
  const waiting = starts;
  // The first tap: the unlock listener runs, then the tap's own sound, while
  // the context still reads 'suspended' (the browser has not answered yet).
  tapping = true;
  listeners.pointerdown();
  tapping = false;
  beep();
  const tap = starts - waiting;
  await answered;
  await new Promise((r) => setTimeout(r, 0));
  beep();
  const after = starts - waiting - tap;
  // A call comes in (Safari's 'interrupted'): stopped again, nobody waking it.
  state = 'interrupted';
  beep();
  const interrupted = starts - waiting - tap - after;
  process.stdout.write('waiting=' + waiting + ' tap=' + tap + ' after=' + after + ' interrupted=' + interrupted);
})();
`)
	// waiting=20 is the bug: twenty notes booked at the frozen instant, all let
	// go by the tap. tap=1 is the tap's own sound, which must survive the
	// guard; after=1 is the context running normally.
	if got != "waiting=0 tap=1 after=1 interrupted=0" {
		t.Fatalf("one-shots asked for before the first tap piled up, or the tap's own sound was lost.\n"+
			" got: %s\nwant: waiting=0 tap=1 after=1 interrupted=0", got)
	}
}
