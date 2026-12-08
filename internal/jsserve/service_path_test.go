package jsserve

import (
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mar/internal/parityfixture"
	"mar/internal/parser"
	"mar/internal/typecheck"
)

// The browser's half of parityfixture.ServicePathCases: the real Service.call
// of each case's Cmd, with fetch stubbed only to record what it is asked for.
// A value that cannot fill its segment sends nothing and answers with the
// table's sentence; every other value asks the page's own server for the
// table's path. internal/iosbundle holds the phone to the same table.
func TestABrowserServiceCallStaysOnItsServer(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	mod, err := parser.Parse(parityfixture.ServicePathProgram())
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := typecheck.CheckModule(mod); err != nil {
		t.Fatalf("check: %v", err)
	}
	pj, err := json.Marshal(map[string]any{"modules": []any{SerializeModule(mod)}})
	if err != nil {
		t.Fatal(err)
	}
	rt, err := os.ReadFile("runtime.js")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for i := range parityfixture.ServicePathCases {
		names = append(names, "Main."+parityfixture.ServicePathCall(i))
	}
	plan, _ := json.Marshal(names)
	const driver = `
const fs = require('fs');
globalThis.window = globalThis; globalThis.document = undefined;
let fetched = [];
globalThis.fetch = (u) => {
  fetched.push(String(u));
  return Promise.resolve({ ok: true, status: 200, headers: { get: () => null },
                           text: () => Promise.resolve('"ok"') });
};
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
const names = JSON.parse(fs.readFileSync(process.argv[4], 'utf8'));
(async () => {
  const out = {};
  for (const n of names) {
    fetched = [];
    const msg = await globalThis.__marTestRunCmd(program, n, true);
    const said = msg && msg.args && msg.args[0] && msg.args[0].s;
    out[n] = { fetched, said: said === undefined ? String(msg) : said };
  }
  process.stdout.write(JSON.stringify(out));
})();
`
	dir := t.TempDir()
	for name, b := range map[string][]byte{
		"runtime.js": rt, "program.json": pj, "plan.json": plan, "driver.js": []byte(driver),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(node, filepath.Join(dir, "driver.js"), filepath.Join(dir, "runtime.js"),
		filepath.Join(dir, "program.json"), filepath.Join(dir, "plan.json"))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, stderr.String())
	}
	var out map[string]struct {
		Fetched []string `json:"fetched"`
		Said    string   `json:"said"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("driver output: %v\n%s", err, raw)
	}

	page, _ := url.Parse("https://app.example/notes")
	for i, c := range parityfixture.ServicePathCases {
		got := out["Main."+parityfixture.ServicePathCall(i)]
		t.Run(c.Why, func(t *testing.T) {
			if c.Refused != "" {
				if len(got.Fetched) != 0 {
					t.Errorf("owner %q: the browser asked for %q; it should have sent nothing", c.Owner, got.Fetched)
				}
				if want := "ServerError " + c.Refused; got.Said != want {
					t.Errorf("owner %q answered %q, want %q", c.Owner, got.Said, want)
				}
				return
			}
			if len(got.Fetched) != 1 {
				t.Fatalf("owner %q: the browser asked for %q, want one request", c.Owner, got.Fetched)
			}
			ref, err := url.Parse(got.Fetched[0])
			if err != nil {
				t.Fatal(err)
			}
			if abs := page.ResolveReference(ref); abs.Host != page.Host {
				t.Errorf("owner %q: the request went to %s, not the page's server", c.Owner, abs)
			}
			if got.Fetched[0] != c.Path {
				t.Errorf("owner %q asked for %q, want %q", c.Owner, got.Fetched[0], c.Path)
			}
			if got.Said != "Ok ok" {
				t.Errorf("owner %q answered %q, want %q", c.Owner, got.Said, "Ok ok")
			}
		})
	}
}
