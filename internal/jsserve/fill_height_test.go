package jsserve

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mar/internal/parity"
	"mar/internal/parityfixture"
)

// chromePath is where Chrome lives on a Mac. The check needs a real browser:
// what `height fill` takes is the browser's flex layout, which no fake DOM
// computes.
const chromePath = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"

// `height fill` takes the height its container gives (docs/adrs/0044), and
// Chrome is held to the rule here on the pages of parityfixture.FillSource,
// served the way `mar dev` serves an app: the page shell, runtime.js and the
// program. The phone is held to the same rule on the same pages by
// internal/iosbundle/ios_fill_height_test.go, so the two agree because each
// agrees with the rule.
//
// Chrome's own numbers on a 393x852 viewport are in the fixture too
// (FillCase.Chrome) and are checked here: the rule says how the room is
// shared, the numbers say this browser shares it that way.
func TestHeightFillTakesWhatTheContainerGivesInChrome(t *testing.T) {
	if testing.Short() {
		t.Skip("drives a headless Chrome")
	}
	if _, err := os.Stat(chromePath); err != nil {
		t.Skip("Chrome is not installed")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}

	program, err := parity.Compile(parityfixture.FillSource, SerializeModule)
	if err != nil {
		t.Fatalf("compiling the fixture: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/_mar/runtime.js":
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write([]byte(runtimeJS))
		case r.URL.Path == "/_mar/program.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(program)
		case strings.HasPrefix(r.URL.Path, "/_mar/"), strings.HasSuffix(r.URL.Path, ".png"):
			// The fixture's pictures do not exist: their frames keep the
			// box either way (ADR 0043).
			http.NotFound(w, r)
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = fmt.Fprintf(w, pageHTML, "en", "Fill", BootFailureHead(false))
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	driver := filepath.Join(dir, "driver.mjs")
	if err := os.WriteFile(driver, []byte(chromeBoxesDriver), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, driver, chromePath, srv.URL, filepath.Join(dir, "profile"),
		strings.Join(parityfixture.FillPages(), ","))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the Chrome driver failed: %v\n%s", err, stderr.String())
	}
	var boxes map[string]map[string][2]float64
	if err := json.Unmarshal(out, &boxes); err != nil {
		t.Fatalf("the Chrome driver's report: %v\n%s", err, out)
	}

	for _, m := range parityfixture.FillMismatches(boxes) {
		t.Error(m)
	}
	room := parityfixture.MeasureFillRoom(boxes)
	for _, c := range parityfixture.FillCases {
		box, ok := boxes[c.Page][c.Probe]
		if !ok {
			continue
		}
		got := box[1]
		if c.Top {
			got = box[0] - boxes[c.Page]["body"][0]
		}
		if math.Abs(got-c.Chrome) > 0.5 {
			t.Errorf("%s %s: Chrome gave %.1f, the fixture says it measured %.1f (room %+v)",
				c.Page, c.Probe, got, c.Chrome, room)
		}
	}
}

// chromeBoxesDriver starts a headless Chrome on a 393x852 viewport, opens
// each page, and prints the box of every Mar view on it as JSON:
// {page: {probe: [top, height]}}. Views are named the way
// parityfixture.FillCase names them; "body" is the page body, or #mar-root
// on a page with no navigation bar. Chrome is
// stopped on every way out, or it outlives the test holding its profile.
const chromeBoxesDriver = `
import { spawn } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';

const [chromePath, base, profile, pageList] = process.argv.slice(2);
const chrome = spawn(chromePath, ['--headless=new', '--remote-debugging-port=0',
  '--user-data-dir=' + profile, '--no-first-run', '--hide-scrollbars', 'about:blank'],
  { stdio: 'ignore' });
// Chrome writes its profile until it has exited, and the test removes the
// profile right after this script ends: wait for the exit.
const exited = new Promise((ok) => chrome.once('exit', ok));
const quit = async (code) => {
  chrome.kill('SIGTERM');
  await Promise.race([exited, new Promise((ok) => setTimeout(ok, 5000))]);
  chrome.kill('SIGKILL');
  process.exit(code);
};
const fail = (msg) => { console.error(msg); quit(1); };
setTimeout(() => fail('timed out'), 60000);

const portFile = path.join(profile, 'DevToolsActivePort');
let port;
for (let i = 0; i < 200 && !port; i++) {
  try { port = fs.readFileSync(portFile, 'utf8').split('\n')[0]; } catch { await new Promise(r => setTimeout(r, 50)); }
}
if (!port) fail('Chrome never opened its debugging port');
const version = await (await fetch('http://127.0.0.1:' + port + '/json/version')).json();
const ws = new WebSocket(version.webSocketDebuggerUrl);
await new Promise((ok, no) => { ws.onopen = ok; ws.onerror = no; });
let next = 0;
const waiting = new Map();
ws.onmessage = (ev) => {
  const m = JSON.parse(ev.data);
  if (m.id && waiting.has(m.id)) { waiting.get(m.id)(m); waiting.delete(m.id); }
};
const send = (method, params = {}, sessionId) => new Promise((ok) => {
  const id = ++next; waiting.set(id, ok);
  ws.send(JSON.stringify({ id, method, params, sessionId }));
});
const target = (await send('Target.createTarget', { url: 'about:blank' })).result.targetId;
const session = (await send('Target.attachToTarget', { targetId: target, flatten: true })).result.sessionId;
const page = (method, params) => send(method, params, session);
await page('Emulation.setDeviceMetricsOverride', { width: 393, height: 852, deviceScaleFactor: 1, mobile: false });

// The names parityfixture.FillCase uses: a text by its words, an image by
// its src, anything else by its tag and the first of those inside it.
const measure = '(' + function () {
  const leaf = (v) => ['text', 'title', 'subtitle', 'errorText'].includes(v.tag) ? v.text
    : v.tag === 'image' ? ((v.attrs || []).find(a => a.name === 'src') || { value: {} }).value.s
    : null;
  const first = (v) => {
    for (const c of (v.children || [])) {
      const n = leaf(c); if (n != null) return n;
      const deep = first(c); if (deep != null) return deep;
    }
    return null;
  };
  const name = (v) => {
    const n = leaf(v); if (n != null) return n;
    const f = first(v); return f == null ? v.tag : v.tag + ':' + f;
  };
  const out = {};
  const put = (key, el) => { const r = el.getBoundingClientRect(); out[key] = [r.top, r.height]; };
  for (const el of document.querySelectorAll('#mar-root *')) {
    if (el.__marView && el.__marView.tag !== 'navigationStack') put(name(el.__marView), el);
  }
  put('body', document.querySelector('#mar-root .mar-nav-body') || document.getElementById('mar-root'));
  return JSON.stringify(out);
} + ')()';

const report = {};
for (const name of pageList.split(',')) {
  await page('Page.navigate', { url: base + '/c/' + name });
  let boxes = null;
  for (let i = 0; i < 200 && !boxes; i++) {
    await new Promise(r => setTimeout(r, 25));
    const r = await page('Runtime.evaluate', {
      expression: "document.querySelector('#mar-root .mar-boot-loading') || !document.querySelector('#mar-root *') ? null : " + measure,
      returnByValue: true,
    });
    boxes = r.result && r.result.result && r.result.result.value;
  }
  if (!boxes) fail('page ' + name + ' never drew');
  report[name] = JSON.parse(boxes);
}
console.log(JSON.stringify(report));
await quit(0);
`
