package jsserve

import "testing"

// Sound.fadeOut (ADR 0042). A game that plays its music a step at a time with
// Sound.play quiets the notes still sounding when its screen changes, so they
// do not ring over the next screen's music. The one-shots go through a bus of
// their own; a fade ramps it to silence and lets it go, and the next one-shot
// opens a fresh bus at full level, so a sound played right after the fade (the
// tap that changed the screen) is heard whole.
const fadeOutSrc = `module Chirp exposing (..)


beep : Cmd msg
beep =
    Sound.play (Sound.tone Sound.Square 440 100)


fade : Cmd msg
fade =
    Sound.fadeOut 150
`

// A fake AudioContext that names every gain node it makes and records what is
// done to its level, and which node each node is connected to.
const fadeOutHarness = `
const fs = require('fs');
let now = 1;
let made = 0;
const log = [];
const param = (owner) => ({
  value: 1,
  setValueAtTime(v, t) { log.push(owner + '.set(' + v + '@' + t + ')'); },
  linearRampToValueAtTime(v, t) { log.push(owner + '.ramp(' + v + '@' + (+t.toFixed(3)) + ')'); },
  setTargetAtTime() {}, cancelScheduledValues() {}, exponentialRampToValueAtTime() {},
});
function mk(kind, extra) {
  const id = kind + (++made);
  const node = Object.assign({
    __id: id,
    connect(dst) { log.push(id + '->' + (dst && dst.__id || 'out')); return dst; },
    disconnect() { log.push(id + '.off'); }, setPeriodicWave() {}, stop() {}, start() {},
  }, extra);
  if (node.gain) node.gain = param(id);
  return node;
}
const ctx = {
  get currentTime() { return now; }, sampleRate: 44100, state: 'running', resume() { return Promise.resolve(); },
  destination: { __id: 'dest', connect() {} },
  createGain: () => mk('gain', { gain: true }),
  createOscillator: () => mk('osc', { frequency: param('f'), detune: param('d'), type: '' }),
  createBufferSource: () => mk('src', { playbackRate: param('r'), detune: param('d'), buffer: null, loop: false }),
  createBiquadFilter: () => mk('biquad', { frequency: param('f'), Q: param('q'), type: '' }),
  createBuffer: (ch, len) => ({ getChannelData: () => new Float32Array(len) }),
  createPeriodicWave: () => ({}),
  createWaveShaper: () => mk('shaper', { curve: null, oversample: '' }),
  createDynamicsCompressor: () => mk('comp', { threshold: param('t'), knee: param('k'), ratio: param('r'), attack: param('a'), release: param('l') }),
};
globalThis.window = { AudioContext: function () { return ctx; } };
const timers = [];
globalThis.setTimeout = (fn, ms) => { timers.push({ fn, ms }); return timers.length; };
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
const evalRaw = globalThis.__marEvalRaw || window.__marEvalRaw;
const run = (name) => evalRaw(program, name).run();
`

func TestFadeOutQuietsTheOneShotsSoundingAndNoneAfter(t *testing.T) {
	got := runSoundDriverSrc(t, fadeOutSrc, fadeOutHarness+`
run('Chirp.beep');
// The bus is the gain the first one-shot's voice was wired to, besides its own.
const busOf = () => { const m = log.map((l) => l.match(/^(gain\d+)->(gain\d+)$/)).filter(Boolean); return m.length ? m[m.length - 1][2] : '-'; };
const first = busOf();
log.length = 0;
now = 2;
run('Chirp.fade');
const ramp = log.filter((l) => l.startsWith(first + '.')).map((l) => l.replace(first, 'bus')).join(' ');
const off = timers.length > 0;
timers.forEach((x) => x.fn());
const gone = log.includes(first + '.off');
log.length = 0;
now = 3;
run('Chirp.beep');
const second = busOf();
process.stdout.write('ramp=' + ramp + ' disconnected=' + (off && gone) + ' newBus=' + (second !== first && second !== '-'));
`)
	want := "ramp=bus.set(1@2) bus.ramp(0@2.15) disconnected=true newBus=true"
	if got != want {
		t.Fatalf("Sound.fadeOut did not fade the one-shots sounding, or the next one-shot was faded too.\n got: %s\nwant: %s", got, want)
	}
}
