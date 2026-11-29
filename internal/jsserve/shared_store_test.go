package jsserve

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mar/internal/parity"
)

// Page models die on forward navigation (ADR 0009). A shared store is the one
// thing that does not, and these tests drive the real runtime to prove it:
// same fake browser as nav_lifecycle_test.go, same reason: the only honest
// assertion is what the screen SHOWS, because that is the only thing a stale
// or frozen model can lie about.
//
// Two pages and two counters, deliberately side by side in one line of text:
//
//	A local=<page model>  shared=<store>
//
// so a single reading catches both failure modes at once. A store that reset
// would show shared=0 after a navigation; a page whose builder was applied only
// at mount would show a shared count that stopped moving.
const sharedStoreSrc = `module Main exposing (main)


import UI exposing (vstack, text, button, navigationStack, navigationTitle)


type alias Store =
    { hits : Int }


type StoreMsg
    = Hit


storeInit : (Store, Cmd StoreMsg)
storeInit = ( { hits = 0 }, Cmd.none )


storeUpdate : StoreMsg -> Store -> (Store, Cmd StoreMsg)
storeUpdate msg model =
    case msg of
        Hit -> ( { model | hits = model.hits + 1 }, Cmd.none )


store : App.Shared Store StoreMsg
store =
    App.shared
        { init = storeInit
        , update = storeUpdate
        , subscriptions = \_ -> Sub.none
        }


type alias Model =
    { local : Int }


type Msg
    = Local
    | Share


init : (Model, Cmd Msg)
init = ( { local = 0 }, Cmd.none )


update : Msg -> Model -> (Model, Cmd Msg)
update msg model =
    case msg of
        Local ->
            ( { local = model.local + 1 }, Cmd.none )

        Share ->
            ( model, Cmd.toShared store Hit )


viewA : Store -> Model -> View Msg
viewA g model =
    navigationStack [ navigationTitle "A" ]
        [ vstack []
            [ text [] ("A local=" ++ String.fromInt model.local ++ " shared=" ++ String.fromInt g.hits)
            , button [] Local "local"
            , button [] Share "share"
            ]
        ]


pageA : Page
pageA =
    Page.withShared store
        (\g ->
            Page.create
                { path = "/a"
                , title = "A"
                , init = init
                , update = update
                , view = viewA g
                , subscriptions = always Sub.none
                }
        )


viewB : Store -> Model -> View Msg
viewB g model =
    navigationStack [ navigationTitle "B" ]
        [ vstack []
            [ text [] ("B local=" ++ String.fromInt model.local ++ " shared=" ++ String.fromInt g.hits)
            , button [] Share "share"
            ]
        ]


pageB : Page
pageB =
    Page.withShared store
        (\g ->
            Page.create
                { path = "/b"
                , title = "B"
                , init = init
                , update = update
                , view = viewB g
                , subscriptions = always Sub.none
                }
        )


main : Cmd ()
main =
    App.frontend [ pageA, pageB ]
`

// The header every driver needs: load the runtime, boot the program, and give
// the test a way to press a button by its label.
const sharedDriverPrelude = `
const fs = require('fs');
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
window.marRun(program);

function press(label, node) {
  node = node || marRoot;
  if (node.textContent === label && node._on && node._on.click) { node.click(); return true; }
  for (const c of (node.children || [])) if (press(label, c)) return true;
  return false;
}
const shown = () => (screenText().match(/[AB] local=\d+ shared=\d+/) || ['?'])[0];
`

// The whole point of the feature, in one trip: bump BOTH counters, walk away,
// walk back. The page counter starts over (that is ADR 0009 working); the
// shared one keeps counting (that is this feature working).
//
// The second half matters as much as the first. A runtime that simply never
// reset anything would pass a test that only checked the store, so the page
// counter is read at every step as the control.
func TestSharedStoreSurvivesNavigationAndPageModelDoesNot(t *testing.T) {
	got := runSharedDriver(t, sharedDriverPrelude+`
const seen = [];
const note = (label) => seen.push(label + '[' + shown() + ']');

note('mount');
press('local'); press('local');
press('share'); press('share'); press('share');
note('bumped');

globalThis.__marNav.push('/b');
note('on-b');

globalThis.__marNav.push('/a');
note('back-on-a');

process.stdout.write(seen.join(' '));
`)
	want := "mount[A local=0 shared=0] bumped[A local=2 shared=3] on-b[B local=0 shared=3] back-on-a[A local=0 shared=3]"
	if got != want {
		t.Fatalf("shared state did not survive navigation the way page state does not.\n got: %s\nwant: %s\n\n"+
			"on-b[... shared=0]       → the store was rebuilt per page instead of shared between them.\n"+
			"back-on-a[A local=2 ...] → the PAGE model survived a forward push, which is the ADR-0009 bug.",
			got, want)
	}
}

// A shared change has to repaint the page that is up, even though that page's
// own model never moved and its update never ran. That is what makes
// Page.withShared a live read rather than a snapshot taken at mount: the
// builder is re-applied with the new model before the view is rebuilt.
//
// Pressing `share` from page B is the sharper version of the same check: B's
// button sends to the store, and B's text is only correct if B was rebuilt.
func TestSharedChangeRepaintsTheCurrentPage(t *testing.T) {
	got := runSharedDriver(t, sharedDriverPrelude+`
globalThis.__marNav.push('/b');
const before = shown();
press('share');
const afterOne = shown();
press('share');
process.stdout.write([before, afterOne, shown()].join(' | '));
`)
	want := "B local=0 shared=0 | B local=0 shared=1 | B local=0 shared=2"
	if got != want {
		t.Fatalf("a shared change did not repaint the page on screen.\n got: %s\nwant: %s\n\n"+
			"a frozen `shared=0` means the withShared builder ran once at mount and was never re-applied.",
			got, want)
	}
}

func runSharedDriver(t *testing.T, driver string) string {
	t.Helper()
	program, err := parity.Compile(sharedStoreSrc, SerializeModule)
	if err != nil {
		t.Fatalf("compiling the fixture: %v", err)
	}
	out, err := parity.RunWeb(runtimeJS, program, driver)
	if errors.Is(err, parity.ErrNoNode) {
		t.Skip("node not installed")
	}
	if err != nil {
		t.Fatalf("node run: %v", err)
	}
	return out
}

// parity.SharedWrapSource, the same string as TestSharedWrappersOnIOS: every
// way to nest Page.sheet and Page.withShared presents the page, and a page
// that reads two stores is drawn and follows both. P's own hit-a moves store
// A, which every later page reads.
func TestSheetAndSharedWrappersCompose(t *testing.T) {
	program, err := parity.Compile(parity.SharedWrapSource, SerializeModule)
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
const label = /[APLKT]=\d+/;
const root  = () => (screenText().match(label) || ['-'])[0];
const sheet = () => (sheetText().match(label) || ['-'])[0];
const note = (l) => seen.push(l + ':root=' + root() + ',sheet=' + sheet());
const sheetHost = () => (document.body.children || []).filter((c) => c.classList && c.classList.contains('mar-page-sheet') && c.classList.contains('mar-sheet-open')).pop();
const press = (text, node) => { if (!node) return false; if (node.textContent === text && node._on && node._on.click) { node.click(); return true; } return (node.children || []).some((c) => press(text, c)); };
(async () => {
await flush(); note('start');
globalThis.__marNav.push('/p'); await flush(); note('p');
press('hit-a', sheetHost()); await flush(); note('p-hit');
history.back(); await flush();
globalThis.__marNav.push('/l'); await flush(); note('l');
history.back(); await flush();
globalThis.__marNav.push('/k'); await flush(); note('k');
history.back(); await flush();
globalThis.__marNav.push('/t'); await flush(); note('t');
press('hit-a', marRoot); await flush(); note('hit-a');
press('hit-b', marRoot); await flush(); note('hit-b');
process.stdout.write(seen.join(' '));
})().catch((e) => process.stdout.write('THREW ' + e.stack));
`)
	if errors.Is(err, parity.ErrNoNode) {
		t.Skip("node not installed")
	}
	if err != nil {
		t.Fatalf("node run: %v", err)
	}
	want := "start:root=A=0,sheet=- p:root=A=0,sheet=P=7 p-hit:root=A=0,sheet=P=8 " +
		"l:root=A=0,sheet=L=8 k:root=A=0,sheet=K=809 " +
		"t:root=T=809,sheet=- hit-a:root=T=909,sheet=- hit-b:root=T=910,sheet=-"
	if got != want {
		t.Fatalf("Page.sheet and Page.withShared do not compose.\n got: %s\nwant: %s\n\n"+
			"p:root=P=7,sheet=- → Page.sheet around a Page.withShared was pushed, not presented.\n"+
			"t:root=A=0          → the page that reads two stores was never drawn.", got, want)
	}
}

// parity.SharedWrapSource's R, the same string as TestSharedWrappersOnIOS's
// second run: both stores hand Device.watch the very same tagger, and R reads
// store A twice. Each store is handed the device once.
func TestStoresThatShareATaggerEachGetTheirOwn(t *testing.T) {
	program, err := parity.Compile(parity.SharedWrapSource, SerializeModule)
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
const note = (l) => seen.push(l + ':root=' + ((screenText().match(/[AR]=\d+/) || ['-'])[0]));
(async () => {
await flush();
globalThis.__marNav.push('/r'); await flush(); note('r');
process.stdout.write(seen.join(' '));
})().catch((e) => process.stdout.write('THREW ' + e.stack));
`)
	if errors.Is(err, parity.ErrNoNode) {
		t.Skip("node not installed")
	}
	if err != nil {
		t.Fatalf("node run: %v", err)
	}
	if want := "r:root=R=101"; got != want {
		t.Fatalf("a store was handed the device a number of times other than once.\n got: %s\nwant: %s\n\n"+
			"R=2   → store A's messages went to store B.\n"+
			"R=201 → store A, read twice, got each message twice.", got, want)
	}
}

// Page.sheet changes where a page is drawn and nothing else: wrapped around
// Page.adminProtected, the admin gate still sends a visitor with no admin
// session to the admin sign-in.
func TestASheetKeepsTheAdminGate(t *testing.T) {
	src := `module Main exposing (main)


import UI exposing (text)


home : Page
home =
    Page.create
        { path = "/", title = "Home", init = ( 0, Cmd.none )
        , update = \_ m -> ( m, Cmd.none ), view = \_ -> text [] "home"
        , subscriptions = always Sub.none }


ops : Page
ops =
    Page.sheet
        (Page.adminProtected
            { path = "/ops", title = "Ops", init = \_ -> ( 0, Cmd.none )
            , update = \_ _ m -> ( m, Cmd.none ), view = \_ _ -> text [] "ops"
            , subscriptions = \_ _ -> Sub.none })


main : Cmd ()
main =
    App.frontend [ home, ops ]
`
	program, err := parity.Compile(src, SerializeModule)
	if err != nil {
		t.Fatalf("compiling the fixture: %v", err)
	}
	got, err := parity.RunWeb(runtimeJS, program, `
const fs = require('fs');
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
let assigned = '-';
window.location.assign = (u) => { assigned = u; };
global.fetch = () => Promise.resolve({ ok: false, status: 401, json: () => Promise.resolve({}) });
history.replaceState({ marDepth: 0, prevTitle: '' }, '', '/ops');
window.marRun(program);
const flush = async () => { for (let i = 0; i < 6; i++) await new Promise((r) => setTimeout(r, 0)); };
(async () => {
await flush();
process.stdout.write('assigned=' + assigned + ' shows-ops=' + /ops/.test(screenText() + ' ' + sheetText()));
})().catch((e) => process.stdout.write('THREW ' + e.stack));
`)
	if errors.Is(err, parity.ErrNoNode) {
		t.Skip("node not installed")
	}
	if err != nil {
		t.Fatalf("node run: %v", err)
	}
	if want := "assigned=/_mar/admin/login shows-ops=false"; got != want {
		t.Fatalf("Page.sheet dropped the admin gate.\n got: %s\nwant: %s", got, want)
	}
}

// parity.StoreLifeSource, the same string as TestAStoreLivesAsLongAsTheAppOnIOS:
// a store watching the device is handed it once whatever pages come and go, a
// store a page only writes to still runs its init Cmd after the first render,
// and the page a sheet is presented over keeps listening (ADR 0041).
func TestAStoreLivesAsLongAsTheApp(t *testing.T) {
	program, err := parity.Compile(parity.StoreLifeSource, SerializeModule)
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
const top = () => (screenText().match(/[NPCTBS]=\d+/) || ['-'])[0];
const note = (l) => seen.push(l + ':' + top());
const ticks = () => { const m = screenText().match(/T=(\d+)/); return m ? Number(m[1]) : -1; };
(async () => {
await flush();
globalThis.__marNav.push('/c'); await flush(); note('c');
globalThis.__marNav.push('/p'); await flush(); note('p');
history.back(); await flush(); note('back-c');
history.back(); await flush();
globalThis.__marNav.push('/c'); await flush(); note('c-again');
globalThis.__marNav.push('/b'); await flush(); note('b');
history.back(); await flush();
globalThis.__marNav.push('/t'); await wait(450);
const before = ticks();
globalThis.__marNav.push('/s'); await wait(800);
history.back(); await flush();
const after = ticks();
seen.push('t-under-sheet:' + (before >= 0 && after - before <= 1 ? 'frozen' : 'ticking'));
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
	want := "c:C=101 p:P=0 back-c:C=101 c-again:C=101 b:B=2 t-under-sheet:ticking"
	if got != want {
		t.Fatalf("a store or a covered page lives differently than it should.\n got: %s\nwant: %s\n\n"+
			"C=100 → the store a page only writes to never ran its init Cmd.", got, want)
	}
}

// reloadStoreSource is a store that ticks and asks a slow server for
// something, under a page that shows both. The {{SUBS}} and {{EXTRA}} holes
// make the program a hot reload brings in: the same store with other
// subscriptions, and another App.shared ahead of it.
const reloadStoreSource = `module Main exposing (main)


import UI exposing (vstack, text)


type alias Count =
    { ticks : Int, got : Int }


type CountMsg
    = Tick Time
    | Fetch
    | Got (Result String String)


counterUpdate : CountMsg -> Count -> ( Count, Cmd CountMsg )
counterUpdate msg count =
    case msg of
        Tick _ -> ( { count | ticks = count.ticks + 1 }, Cmd.none )
        Fetch -> ( count, Http.get "/slow" Got )
        Got _ -> ( { count | got = count.got + 1 }, Cmd.none )
{{EXTRA}}

counter : App.Shared Count CountMsg
counter =
    App.shared
        { init = ( { ticks = 0, got = 0 }, Cmd.none )
        , update = counterUpdate
        , subscriptions = {{SUBS}}
        }


type alias Model =
    { n : Int }


shows : Count -> String -> Page
shows count extraText =
    Page.create
        { path = "/"
        , title = "N"
        , init = ( { n = 0 }, Cmd.toShared counter Fetch )
        , update = \_ model -> ( model, Cmd.none )
        , view = \_ -> vstack [] [ text [] ("T=" ++ String.fromInt count.ticks ++ " G=" ++ String.fromInt count.got ++ extraText) ]
        , subscriptions = always Sub.none
        }


pageN : Page
pageN =
    {{PAGE}}


main : Cmd ()
main =
    App.frontend [ pageN ]
`

func reloadStoreProgram(t *testing.T, subs string, extra, reshaped bool) []byte {
	t.Helper()
	src := strings.Replace(reloadStoreSource, "{{SUBS}}", subs, 1)
	if reshaped {
		// The store's model takes a field more: a model of another shape.
		src = strings.Replace(src, "{ ticks : Int, got : Int }", "{ ticks : Int, got : Int, more : Int }", 1)
		src = strings.Replace(src, "{ ticks = 0, got = 0 }", "{ ticks = 0, got = 0, more = 0 }", 1)
	}
	if extra {
		src = strings.Replace(src, "{{EXTRA}}", `

extra : App.Shared Int ()
extra =
    App.shared
        { init = ( 7, Cmd.none )
        , update = \_ n -> ( n, Cmd.none )
        , subscriptions = always Sub.none
        }
`, 1)
		src = strings.Replace(src, "{{PAGE}}",
			`Page.withShared extra (\e -> Page.withShared counter (\count -> shows count (" E=" ++ String.fromInt e)))`, 1)
	} else {
		src = strings.Replace(src, "{{EXTRA}}", "", 1)
		src = strings.Replace(src, "{{PAGE}}", `Page.withShared counter (\count -> shows count "")`, 1)
	}
	program, err := parity.Compile(src, SerializeModule)
	if err != nil {
		t.Fatalf("compiling the fixture: %v", err)
	}
	return program
}

// A hot reload hands the new program's store the model the old one had, under
// the same key, and nothing of the old program lives on: a reply in flight
// across the reload reaches the store that holds its key now, a source the old
// program started never revives a store with the old subscriptions, a store
// keeps its model when an App.shared is added ahead of it (the key is the
// definition's name), and a store whose model changed shape starts afresh.
func TestAHotReloadHandsEachStoreItsOwnModel(t *testing.T) {
	ticking := reloadStoreProgram(t, `\_ -> Time.every (Time.millis 100) Tick`, false, false)
	quiet := reloadStoreProgram(t, `always Sub.none`, false, false)
	added := reloadStoreProgram(t, `always Sub.none`, true, false)
	reshaped := reloadStoreProgram(t, `always Sub.none`, true, true)
	dir := t.TempDir()
	for name, p := range map[string][]byte{"quiet.json": quiet, "added.json": added, "reshaped.json": reshaped} {
		if err := os.WriteFile(filepath.Join(dir, name), p, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := parity.RunWeb(runtimeJS, ticking, `
const fs = require('fs');
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
const quiet = JSON.parse(fs.readFileSync(`+"`"+dir+`/quiet.json`+"`"+`, 'utf8'));
const added = JSON.parse(fs.readFileSync(`+"`"+dir+`/added.json`+"`"+`, 'utf8'));
const reshaped = JSON.parse(fs.readFileSync(`+"`"+dir+`/reshaped.json`+"`"+`, 'utf8'));
let next = null;
global.fetch = (url) => {
  if (url === '/_mar/program.json') return new Promise((r) => setTimeout(() => r({ ok: true, json: () => Promise.resolve(next) }), 150));
  if (url === '/slow') return new Promise((r) => setTimeout(() => r({ ok: true, status: 200, text: () => Promise.resolve('x') }), 600));
  return Promise.reject(new Error('no network in this test'));
};
history.replaceState({ marDepth: 0, prevTitle: '' }, '', '/');
window.marRun(program);
const wait = (ms) => new Promise((r) => setTimeout(r, ms));
const shown = () => (screenText().match(/T=\d+ G=\d+( E=\d+)?/) || ['-'])[0];
const seen = [];
(async () => {
await wait(300);
next = quiet; await window.marReload();
await wait(450);
const reloaded = shown();
seen.push('reply:' + (reloaded.match(/G=\d+/) || ['-'])[0]);
await wait(500);
seen.push('old-subscriptions:' + (shown() === reloaded ? 'gone' : 'running'));
next = quiet; await window.marReload(); await wait(50);
seen.push('again:' + (shown() === reloaded ? 'same' : 'moved ' + reloaded + ' -> ' + shown()));
next = added; await window.marReload(); await wait(50);
seen.push('added:' + (shown() === reloaded + ' E=7' ? 'kept E=7' : shown()));
next = reshaped; await window.marReload(); await wait(50);
seen.push('reshaped:' + shown());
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
	want := "reply:G=1 old-subscriptions:gone again:same added:kept E=7 reshaped:T=0 G=0 E=7"
	if got != want {
		t.Fatalf("a hot reload handed a store something that was not its own.\n got: %s\nwant: %s\n\n"+
			"reply:G=0              → the reply in flight landed on a store of the old program.\n"+
			"again:moved            → a store of the old program wrote the model the next reload kept.\n"+
			"added:T=0 G=0 E=7      → the store added ahead moved the key of the one after it.\n"+
			"reshaped:T=1...        → a store kept a model of another shape.", got, want)
	}
}

// parity.NamesSource, the same string as TestAStoreIsKeptByItsNameOnIOS: a
// developer's reload that declares two stores of the same shape the other way
// round hands each its own model, on the page on screen and on a page built
// after the reload.
func TestAStoreIsKeptByItsName(t *testing.T) {
	program, err := parity.Compile(parity.NamesSource, SerializeModule)
	if err != nil {
		t.Fatalf("compiling the fixture: %v", err)
	}
	reordered, err := parity.Compile(parity.NamesSourceReordered, SerializeModule)
	if err != nil {
		t.Fatalf("compiling the reordered fixture: %v", err)
	}
	path := filepath.Join(t.TempDir(), "reordered.json")
	if err := os.WriteFile(path, reordered, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := parity.RunWeb(runtimeJS, program, `
const fs = require('fs');
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
const reordered = JSON.parse(fs.readFileSync(`+"`"+path+"`"+`, 'utf8'));
history.replaceState({ marDepth: 0, prevTitle: '' }, '', '/');
window.marRun(program);
const flush = async () => { for (let i = 0; i < 4; i++) await new Promise((r) => setTimeout(r, 0)); };
const shown = () => (screenText().match(/L=\d+/) || ['-'])[0] + ' ' + (screenText().match(/R=\d+/) || ['-'])[0];
const seen = [];
(async () => {
await flush(); seen.push('mount:' + shown());
global.fetch = () => Promise.resolve({ ok: true, json: () => Promise.resolve(reordered) });
await window.marReload(); await flush(); seen.push('reloaded:' + shown());
globalThis.__marNav.push('/b'); await flush(); seen.push('pushed:' + shown());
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
	want := "mount:L=11 R=21 reloaded:L=12 R=22 pushed:L=12 R=22"
	if got != want {
		t.Fatalf("a reload handed a store a model that was not its own.\n got: %s\nwant: %s\n\n"+
			"L=22 R=12 → the stores were kept by the order the program built them, not by name.", got, want)
	}
}

// parity.HeldSource, the same string as TestAHeldSoundOfTwoOwnersPlaysTheFirstOnIOS:
// a page and a store holding the same Sound.glide share one node, which plays
// the page's pitch, when it starts and after a render hands it both again.
func TestAHeldSoundOfTwoOwnersPlaysTheFirst(t *testing.T) {
	program, err := parity.Compile(parity.HeldSource, SerializeModule)
	if err != nil {
		t.Fatalf("compiling the fixture: %v", err)
	}
	got, err := parity.RunWeb(runtimeJS, program, `
const fs = require('fs');
// A WebAudio that remembers the pitch each oscillator was last sent to.
const oscs = [];
const param = (name) => ({ value: 0, setValueAtTime(v) { this.value = v; }, setTargetAtTime(v) { this.value = v; },
  cancelScheduledValues() {}, cancelAndHoldAtTime() {}, linearRampToValueAtTime() {}, exponentialRampToValueAtTime() {} });
const node = (extra) => Object.assign({ connect(d) { return d; }, disconnect() {}, start() {}, stop() { this.stopped = true; },
  setPeriodicWave() {} }, extra);
const ctx = {
  currentTime: 0, sampleRate: 44100, state: 'running', resume() {},
  destination: node({}),
  createGain: () => node({ gain: param('gain') }),
  createOscillator: () => { const o = node({ frequency: param('frequency'), detune: param('detune'), type: '' }); oscs.push(o); return o; },
  createBufferSource: () => node({ playbackRate: param('playbackRate'), buffer: null, loop: false }),
  createBiquadFilter: () => node({ frequency: param('frequency'), Q: param('Q'), type: '' }),
  createBuffer: (ch, len) => ({ getChannelData: () => new Float32Array(len) }),
  createPeriodicWave: () => ({}),
  createWaveShaper: () => node({ curve: null, oversample: '' }),
  createStereoPanner: () => node({ pan: param('pan') }),
};
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
window.AudioContext = function () { return ctx; };
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
history.replaceState({ marDepth: 0, prevTitle: '' }, '', '/');
window.marRun(program);
const flush = async () => { for (let i = 0; i < 4; i++) await new Promise((r) => setTimeout(r, 0)); };
const pitch = () => oscs.filter((o) => !o.stopped).map((o) => o.frequency.value).join(',');
function press(label, n) {
  n = n || marRoot;
  if (n.textContent === label && n._on && n._on.click) { n.click(); return true; }
  for (const c of (n.children || [])) if (press(label, c)) return true;
  return false;
}
const seen = [];
(async () => {
await flush(); seen.push('held:' + pitch());
press('bump'); await flush(); seen.push('bumped:' + pitch());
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
	want := "held:220 bumped:220"
	if got != want {
		t.Fatalf("a held sound of two owners plays another pitch than it should.\n got: %s\nwant: %s", got, want)
	}
}

// parity.OrderSource, the same string as TestAStoreInitRunsAfterTheFirstScreenOnIOS:
// the stores' init Cmds run after the first screen, and when the first page's
// init sends the app on, the first screen is the page it lands on.
func TestAStoreInitRunsAfterTheFirstScreen(t *testing.T) {
	program, err := parity.Compile(parity.OrderSource, SerializeModule)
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
(async () => {
await flush();
process.stdout.write((screenText().match(/order:[a-z-]*/) || ['-'])[0]);
process.exit(0);
})().catch((e) => process.stdout.write('THREW ' + e.stack));
`)
	if errors.Is(err, parity.ErrNoNode) {
		t.Skip("node not installed")
	}
	if err != nil {
		t.Fatalf("node run: %v", err)
	}
	want := "order:gate-b-store"
	if got != want {
		t.Fatalf("the stores' init Cmds ran at another point than they should.\n got: %s\nwant: %s", got, want)
	}
}
