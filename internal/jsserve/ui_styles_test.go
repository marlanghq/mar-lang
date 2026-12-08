package jsserve

import (
	"testing"
)

// The UI stylesheet goes into <head> once per runtime. Every container the
// renderer builds asks for it, and each new <style> element makes the browser
// recompute the style of the whole document, so asking again has to add
// nothing.

const uiStylesSrc = `module Main exposing (main)


import UI exposing (vstack, hstack, text, button, form, section, textField)


type Msg
    = Add
    | Typed String


type alias Model =
    { rows : Int
    , draft : String
    }


init : ( Model, Cmd Msg )
init =
    ( { rows = 3, draft = "" }, Cmd.none )


update : Msg -> Model -> ( Model, Cmd Msg )
update msg model =
    case msg of
        Add ->
            ( { model | rows = model.rows + 1 }, Cmd.none )

        Typed s ->
            ( { model | draft = s }, Cmd.none )


row : Int -> View Msg
row n =
    hstack [] [ text [] ("row " ++ String.fromInt n), text [] "detail", button [] Add "add" ]


view : Model -> View Msg
view model =
    vstack []
        [ form [ section [] [ textField [] "Name" model.draft Typed ] ]
        , vstack [] (List.map row (List.range 1 model.rows))
        ]


page : Page
page =
    Page.create
        { path = "/"
        , title = "Styles"
        , init = init
        , update = update
        , view = view
        , subscriptions = always Sub.none
        }


main : Cmd ()
main =
    App.frontend [ page ]
`

// uiStylesPrelude counts the <style> elements appended to <head>, and makes
// getElementById and remove() find and drop elements in <head>, as a browser
// does, so a runtime that looks for an existing sheet sees it.
const uiStylesPrelude = `
const fs = require('fs');
const runtimeSource = fs.readFileSync(process.argv[2], 'utf8');
(0, eval)(runtimeSource);
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
history.replaceState({ marDepth: 0, prevTitle: '' }, '', '/');
const head = document.head;
let styleAppends = 0;
const headAppend = head.appendChild;
head.appendChild = function (c) {
  if (c.tagName === 'STYLE') styleAppends++;
  c.remove = function () { if (this.parentNode) { this.parentNode.removeChild(this); this.parentNode = null; } };
  return headAppend.call(this, c);
};
const byId = document.getElementById;
document.getElementById = (id) => head.children.find((c) => c.id === id) || byId(id);
const uiSheets = () => head.children.filter((c) => c.id === 'mar-ui-style');
const press = (label, node) => { node = node || marRoot; if (node.textContent === label && node._on && node._on.click) { node.click(); return true; } return (node.children || []).some((c) => press(label, c)); };
const flush = async () => { for (let i = 0; i < 4; i++) await new Promise((r) => setTimeout(r, 0)); };
const out = [];
`

func TestUIStylesAreInjectedOncePerRuntime(t *testing.T) {
	got := runRouting(t, uiStylesSrc, uiStylesPrelude+`
window.marRun(program);
for (let i = 0; i < 5; i++) press('add');
const sheets = uiSheets();
out.push('appends=' + styleAppends);
out.push('sheets=' + sheets.length);
out.push('css=' + (sheets.length === 1 && sheets[0].textContent.includes('.mar-sheet-backdrop')));
process.stdout.write(out.join(' '));
`)
	want := "appends=1 sheets=1 css=true"
	if got != want {
		t.Fatalf("the UI stylesheet was injected more than once.\n got: %s\nwant: %s", got, want)
	}
}

// A soft hot reload (marReload) runs the new program on the same runtime, so
// the sheet that runtime injected stays, the only one in <head>, and the new
// program's containers do not inject it again.
func TestASoftReloadKeepsTheUIStylesheet(t *testing.T) {
	got := runRouting(t, uiStylesSrc, uiStylesPrelude+`
window.marRun(program);
const first = uiSheets()[0];
const appendsBefore = styleAppends;
globalThis.fetch = () => Promise.resolve({ ok: true, status: 200, json: () => Promise.resolve(program) });
(async () => {
  await window.marReload();
  await flush();
  press('add');
  const sheets = uiSheets();
  out.push('sheets=' + sheets.length);
  out.push('same=' + (sheets[0] === first));
  out.push('new-appends=' + (styleAppends - appendsBefore));
  out.push('rows=' + (screenText().match(/row \d+/g) || []).length);
  process.stdout.write(out.join(' '));
})().catch((e) => process.stdout.write('THREW ' + e.stack));
`)
	want := "sheets=1 same=true new-appends=0 rows=4"
	if got != want {
		t.Fatalf("a soft reload lost the UI stylesheet or added another.\n got: %s\nwant: %s", got, want)
	}
}

// A runtime loaded into a document that already holds a #mar-ui-style (one
// left by another runtime) replaces it with its own on its first render, so
// the CSS on the page is the CSS of the runtime drawing it.
func TestANewRuntimeReplacesTheUIStylesheet(t *testing.T) {
	got := runRouting(t, uiStylesSrc, uiStylesPrelude+`
window.marRun(program);
const first = uiSheets()[0];
first.textContent = 'stale';
(0, eval)(runtimeSource);
window.marRun(program);
const sheets = uiSheets();
out.push('sheets=' + sheets.length);
out.push('replaced=' + (sheets[0] !== first));
out.push('css=' + sheets[0].textContent.includes('.mar-sheet-backdrop'));
process.stdout.write(out.join(' '));
`)
	want := "sheets=1 replaced=true css=true"
	if got != want {
		t.Fatalf("a new runtime kept another runtime's UI stylesheet.\n got: %s\nwant: %s", got, want)
	}
}
