package jsserve

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mar/internal/parity"
)

// parity.CodeSource, the same string as TestAReloadRunsOnEveryPageOnIOS: a
// program loaded over three pages on the stack runs on all three. The sheet on
// top and the page under it changed the shape of their model, so they start
// over from the new init and run its Cmd, the sheet at once and the page under
// it when the sheet closes; the page that kept its shape keeps its model under
// the new view and update.
func TestAReloadRunsOnEveryPage(t *testing.T) {
	program, err := parity.Compile(parity.CodeSource, SerializeModule)
	if err != nil {
		t.Fatalf("compiling the fixture: %v", err)
	}
	reloaded, err := parity.Compile(parity.CodeSourceReloaded, SerializeModule)
	if err != nil {
		t.Fatalf("compiling the reloaded fixture: %v", err)
	}
	path := filepath.Join(t.TempDir(), "reloaded.json")
	if err := os.WriteFile(path, reloaded, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := parity.RunWeb(runtimeJS, program, `
const fs = require('fs');
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
const reloaded = JSON.parse(fs.readFileSync(`+"`"+path+"`"+`, 'utf8'));
history.replaceState({ marDepth: 0, prevTitle: '' }, '', '/');
window.marRun(program);
const flush = async () => { for (let i = 0; i < 4; i++) await new Promise((r) => setTimeout(r, 0)); };
const press = (text, node) => { if (!node) return false; if (node.textContent === text && node._on && node._on.click) { node.click(); return true; } return (node.children || []).some((c) => press(text, c)); };
// The runtime says on the console which page started over; the driver's
// answer is stdout.
console.info = () => {};
const seen = [];
const sheetHost = () => (document.body.children || []).filter((c) => c.classList && c.classList.contains('mar-page-sheet') && c.classList.contains('mar-sheet-open')).pop();
const top = () => sheetHost() || marRoot;
const note = (l) => seen.push(l + ':' + ((sheetText() || screenText()).match(/[ABCKPT]=\d+/) || ['-'])[0]);
(async () => {
await flush(); press('bump', top()); await flush(); press('bump', top()); await flush(); note('mount');
globalThis.__marNav.push('/b'); await flush(); press('bump', top()); await flush(); note('b');
globalThis.__marNav.push('/c'); await flush(); press('bump', top()); await flush(); note('c');
global.fetch = () => Promise.resolve({ ok: true, json: () => Promise.resolve(reloaded) });
await window.marReload(); await flush(); note('reloaded');
history.back(); await flush(); note('back-b');
press('bump', top()); await flush(); note('bump-b');
history.back(); await flush(); note('back-a');
press('bump', top()); await flush(); note('bump-a');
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
	want := "mount:A=2 b:B=1 c:C=1 reloaded:P=1200 back-b:T=1100 bump-b:T=1101 back-a:K=2 bump-a:K=12"
	if got != want {
		t.Fatalf("a reload did not run on the pages on the stack.\n got: %s\nwant: %s", got, want)
	}
}
