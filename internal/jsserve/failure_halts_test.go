package jsserve

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mar/internal/parity"
)

// ADR 0028: a failure whose site is `view` or `init` halts the program while
// that page is on screen, every subscription torn down, every further dispatch
// to it refused. A failure in `update` does not, because the model it would
// have produced was never installed and the next message may take a different
// branch.
//
// The regression this pins is not subtle and cost eleven hours of battery: a
// game left in a hidden window divided by a zero width, `view` threw, and the
// runtime kept ticking sixty times a second behind the failure message for the
// rest of the night: 2.4 million dispatches nobody would ever see.
//
// Source-level, like TestFailureScreensInstallTheStylesheetThemselves above.
// What it proves is that the halt is still wired into the one funnel every
// `page` failure goes through, on BOTH runtimes, which is where a refactor
// would drop it; TestAPageThatFailedToDrawStopsTheProgram below runs it.
func TestAViewFailureHaltsTheProgram(t *testing.T) {
	src, err := os.ReadFile("runtime.js")
	if err != nil {
		t.Fatalf("read runtime.js: %v", err)
	}
	js := string(src)

	body, ok := functionBody(js, "function presentPageFailure(")
	if !ok {
		t.Fatal("presentPageFailure is gone — if it was renamed, this test has to follow it")
	}
	if !strings.Contains(body, "halt(err)") {
		t.Error("presentPageFailure must call halt(err) (ADR 0028): a view that threw\n" +
			"will throw again for the same model, so the program has to stop rather\n" +
			"than run forever behind a dead screen")
	}
	halt, ok := functionBody(js, "function halt(err)")
	if !ok {
		t.Fatal("halt is gone — if it was renamed, this test has to follow it")
	}
	if !strings.Contains(halt, "stopAllSubs()") {
		t.Error("halt must stop every subscription (ADR 0028)")
	}
	if strings.Contains(halt, "teardownAllSubs()") {
		t.Error("halt must stop the sources without forgetting what each subscriber was " +
			"handed: going back to the page underneath hands it only what changed")
	}

	// The teardown alone is not enough: an effect that resolves after the
	// failure, or a handler still attached to the DOM being replaced, would
	// otherwise advance the model past the state being reported about.
	dispatch, ok := functionBody(js, "currentDispatch = (msg) => {")
	if !ok {
		t.Fatal("currentDispatch is gone — if it was renamed, this test has to follow it")
	}
	if !strings.Contains(dispatch, "if (isHalted()) return;") {
		t.Error("currentDispatch must refuse messages to the page that failed to draw (ADR 0028): " +
			"tearing down the subscriptions does not catch what was already in flight")
	}

	// Parity. The standing rule is that the two runtimes behave the same; a
	// halt that only exists in the browser is exactly the kind of drift the
	// examples would not reveal, because a failed screen looks identical on
	// both until you measure the battery.
	swiftPath := filepath.Join("..", "iosbundle", "template", "Sources", "MarPageRuntime.swift")
	swiftSrc, err := os.ReadFile(swiftPath)
	if err != nil {
		t.Fatalf("read %s: %v", swiftPath, err)
	}
	swift := string(swiftSrc)
	for _, want := range []string{"halted = true", "MarSubscriptions.shared.refresh()", "if halted { return }"} {
		if !strings.Contains(swift, want) {
			t.Errorf("MarPageRuntime.swift must contain %q: ADR 0028 is a runtime "+
				"policy, and a policy one platform keeps is a drift", want)
		}
	}
	// The halted page's refresh is what quiets the program: the app's
	// subscriptions run nothing while a page that failed to draw is on top.
	subsPath := filepath.Join("..", "iosbundle", "template", "Sources", "MarSubscriptions.swift")
	subsSrc, err := os.ReadFile(subsPath)
	if err != nil {
		t.Fatalf("read %s: %v", subsPath, err)
	}
	quiet, ok := functionBody(string(subsSrc), "if let onTop, onTop.halted {")
	if !ok || !strings.Contains(quiet, "reconcileSubs([])") {
		t.Error("MarSubscriptions.refresh must run nothing while a halted page is on top (ADR 0028)")
	}
	// ...and only for the case that cannot recover. If the Swift side ever
	// halts on a `dispatch` failure too, an app whose screen is still correct
	// would die on a transient error in one branch of update.
	if !strings.Contains(swift, "if where_ == .page {") {
		t.Error("the Swift halt must be gated on FailureSite.page: a dispatch failure " +
			"leaves a consistent screen and the next message may succeed")
	}
}

// parity.HaltSource, the same string as
// TestAPageThatFailedToDrawOnIOS/StopsTheProgram: while the page that failed to
// draw is on top nothing runs, even when a store's message draws the screen
// again; Back leaves it, and the program runs again from the page underneath,
// whose store is not handed the device record it already has.
func TestAPageThatFailedToDrawStopsTheProgram(t *testing.T) {
	program, err := parity.Compile(parity.HaltSource, SerializeModule)
	if err != nil {
		t.Fatalf("compiling the fixture: %v", err)
	}
	got, err := parity.RunWeb(runtimeJS, program, `
const fs = require('fs');
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
history.replaceState({ marDepth: 0, prevTitle: '' }, '', '/');
window.marRun(program);
const flush = async () => { for (let i = 0; i < 4; i++) await new Promise((r) => setTimeout(r, 0)); };
const wait = (ms) => new Promise((r) => setTimeout(r, ms));
const seen = [];
const top = () => (screenText().match(/[NH]=\d+/) || ['-'])[0];
const ticks = () => { const m = screenText().match(/T=(\d+)/); return m ? Number(m[1]) : -1; };
const note = (l) => seen.push(l + ':' + top());
function press(label, node) {
  node = node || marRoot;
  if (node.textContent === label && node._on && node._on.click) { node.click(); return true; }
  for (const c of (node.children || [])) if (press(label, c)) return true;
  return false;
}
(async () => {
await wait(250); note('n');
const before = ticks();
globalThis.__marNav.push('/h'); await wait(800); note('h');
history.back();
const after = ticks();
seen.push('behind-failure:' + (before >= 0 && after - before <= 1 ? 'quiet' : 'ticking'));
await flush(); note('back');
press('bump'); await flush(); note('bump');
process.stdout.write(seen.join(' '));
process.exit(0);
})().catch((e) => process.stdout.write('THREW ' + e.stack));
`)
	if errors.Is(err, parity.ErrNoNode) {
		t.Skip("node not installed")
	}
	if err != nil {
		t.Fatalf("node run: %v", err)
	}
	want := "n:N=100 h:- behind-failure:quiet back:N=100 bump:N=101"
	if got != want {
		t.Fatalf("a page that failed to draw stops the program differently than it should.\n got: %s\nwant: %s\n\n"+
			"behind-failure:ticking → the subscriptions came back behind the failure screen.\n"+
			"back:N=200             → leaving the page handed the store the device record it already had.\n"+
			"bump:N=100             → the page underneath took no messages after Back.", got, want)
	}
}

// parity.HaltSource's `broken` store, the same string as
// TestAPageThatFailedToDrawOnIOS/AStoreWhoseSubscriptionsFailStopsEveryScreen:
// once its subscriptions
// fail, the page on top cannot be shown, and neither can the one Back reaches.
func TestAStoreWhoseSubscriptionsFailStopsEveryScreen(t *testing.T) {
	program, err := parity.Compile(parity.HaltSource, SerializeModule)
	if err != nil {
		t.Fatalf("compiling the fixture: %v", err)
	}
	got, err := parity.RunWeb(runtimeJS, program, `
const fs = require('fs');
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
history.replaceState({ marDepth: 0, prevTitle: '' }, '', '/');
window.marRun(program);
const flush = async () => { for (let i = 0; i < 4; i++) await new Promise((r) => setTimeout(r, 0)); };
const seen = [];
const note = (l) => seen.push(l + ':' + (screenText().match(/[NHP]=\d+/) || ['-'])[0]);
function press(label, node) {
  node = node || marRoot;
  if (node.textContent === label && node._on && node._on.click) { node.click(); return true; }
  for (const c of (node.children || [])) if (press(label, c)) return true;
  return false;
}
(async () => {
await flush();
globalThis.__marNav.push('/p'); await flush(); note('p');
press('arm'); await flush(); note('armed');
history.back(); await flush(); note('back');
process.stdout.write(seen.join(' '));
process.exit(0);
})().catch((e) => process.stdout.write('THREW ' + e.stack));
`)
	if errors.Is(err, parity.ErrNoNode) {
		t.Skip("node not installed")
	}
	if err != nil {
		t.Fatalf("node run: %v", err)
	}
	want := "p:P=0 armed:- back:-"
	if got != want {
		t.Fatalf("a store whose subscriptions fail stops the screens differently than it should.\n got: %s\nwant: %s", got, want)
	}
}

// parity.HaltSource's K, the same string as
// TestAPageThatFailedToDrawOnIOS/APageWhoseSubscriptionsFailCannotBeShown: a
// page whose own subscriptions fail cannot be shown, and Back leaves it for a
// page that can.
func TestAPageWhoseSubscriptionsFailCannotBeShown(t *testing.T) {
	program, err := parity.Compile(parity.HaltSource, SerializeModule)
	if err != nil {
		t.Fatalf("compiling the fixture: %v", err)
	}
	got, err := parity.RunWeb(runtimeJS, program, `
const fs = require('fs');
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
history.replaceState({ marDepth: 0, prevTitle: '' }, '', '/');
window.marRun(program);
const flush = async () => { for (let i = 0; i < 4; i++) await new Promise((r) => setTimeout(r, 0)); };
const seen = [];
const note = (l) => seen.push(l + ':' + (screenText().match(/[NK]=\d+/) || ['-'])[0]);
function press(label, node) {
  node = node || marRoot;
  if (node.textContent === label && node._on && node._on.click) { node.click(); return true; }
  for (const c of (node.children || [])) if (press(label, c)) return true;
  return false;
}
(async () => {
await flush();
globalThis.__marNav.push('/k'); await flush(); note('k');
press('arm'); await flush(); note('armed');
history.back(); await flush(); note('back');
process.stdout.write(seen.join(' '));
process.exit(0);
})().catch((e) => process.stdout.write('THREW ' + e.stack));
`)
	if errors.Is(err, parity.ErrNoNode) {
		t.Skip("node not installed")
	}
	if err != nil {
		t.Fatalf("node run: %v", err)
	}
	want := "k:K=0 armed:- back:N=100"
	if got != want {
		t.Fatalf("a page whose subscriptions fail is shown differently than it should.\n got: %s\nwant: %s", got, want)
	}
}
