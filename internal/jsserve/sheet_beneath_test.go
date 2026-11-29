package jsserve

import (
	"testing"

	"mar/internal/parity"
)

// ADR 0041: the page a presented route sits over keeps running behind the
// sheet. It plays its sound, but it does not navigate, it does not take the
// keyboard (the sheet does), and it does not open a UI.confirm or a UI.sheet
// over the route above it.

// parity.BeneathSource, the same program and string as the iOS check
// (internal/iosbundle/ios_sheet_beneath_test.go): A's value arrives while the
// sheet is over it and asks for a sound and a push. A draws the value behind
// the sheet, the sound plays, the push is refused, and closing the sheet
// finds A.
func TestAPageUnderASheetPlaysItsSoundButDoesNotNavigate(t *testing.T) {
	got := runRouting(t, parity.BeneathSource, beneathDriver(`
program.devMode = true;
window.marRun(program);
(async () => {
await flush(); note('start');
press('load'); await flush();
seen.push('beneath:root=' + shown(screenText()) + ',sheet=' + shown(sheetText()));
seen.push('sound-refused=' + warns.filter((w) => w.includes('ignored Sound.play')).length);
seen.push('nav-refused=' + warns.filter((w) => w.includes('ignored Nav.push')).length);
history.back(); await flush(); note('closed');
process.stdout.write(seen.join(' '));
})().catch((e) => process.stdout.write('THREW ' + e.stack));
`))
	want := "start:A=0 beneath:root=A=7,sheet=S=0 sound-refused=0 nav-refused=1 closed:A=7"
	if got != want {
		t.Fatalf("the page under a sheet did not play its sound, or navigated from under it.\n got: %s\nwant: %s", got, want)
	}
}

// parity.BeneathSource, the same string as on the phone: a key pressed while
// the sheet is up reaches the sheet only. The game under a name sheet would
// otherwise take every key typed into it.
func TestThePageUnderASheetDoesNotTakeTheKeyboard(t *testing.T) {
	got := runRouting(t, parity.BeneathSource, beneathDriver(`
window.marRun(program);
const keys = (s) => { const m = s.match(/keys=(\d+)/); return m ? Number(m[1]) : -1; };
(async () => {
await flush();
globalThis.__marNav.push('/s'); await flush();
const a0 = keys(screenText()), s0 = keys(sheetText());
fire('keydown', { code: 'KeyA', target: {}, preventDefault() {} }); await flush();
fire('keyup', { code: 'KeyA', target: {}, preventDefault() {} }); await flush();
const a1 = keys(screenText()), s1 = keys(sheetText());
seen.push('a-keys-moved=' + (a0 < 0 ? 'unread' : String(a1 !== a0)));
seen.push('s-keys-moved=' + (s0 < 0 ? 'unread' : String(s1 > s0)));
process.stdout.write(seen.join(' '));
})().catch((e) => process.stdout.write('THREW ' + e.stack));
`))
	if want := "a-keys-moved=false s-keys-moved=true"; got != want {
		t.Fatalf("a key went to the page under the sheet, or not to the sheet.\n got: %s\nwant: %s", got, want)
	}
}

// beneathDriver starts parity.BeneathSource at "/", where its A lives, with
// the helpers both BeneathSource tests read the screen with.
func beneathDriver(steps string) string {
	return `
const fs = require('fs');
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
const flush = async () => { for (let i = 0; i < 4; i++) await new Promise((r) => setTimeout(r, 0)); };
const warns = [];
console.warn = (...a) => warns.push(a.join(' '));
const seen = [];
const shown = (s) => (s.match(/[ABS]=\d+/) || ['-'])[0];
const note = (l) => seen.push(l + ':' + shown(screenText()));
const press = (label, node) => { node = node || marRoot; if (node.textContent === label && node._on && node._on.click) { node.click(); return true; } return (node.children || []).some((c) => press(label, c)); };
history.replaceState({ marDepth: 0, prevTitle: '' }, '', '/');
` + steps
}

// A's result asks it to show a UI.confirm while the sheet is over it. Drawing
// that would open a dialog over the sheet whose buttons send to the sheet, so
// A waits: it draws when the sheet closes, with the dialog.
func TestThePageUnderASheetDoesNotOpenADialogOverIt(t *testing.T) {
	got := runRouting(t, beneathConfirmSource, routingScript(`
await flush();
globalThis.__marNav.push('/s'); await flush();
release(0, 7); await flush();
seen.push('released[root=' + shown() + ' confirm=' + screenText().includes('Sure?') + ' sheet=' + (sheetText().match(/S \d+/) || ['-'])[0] + ']');
history.back(); await flush();
seen.push('dismissed[root=' + shown() + ' confirm=' + screenText().includes('Sure?') + ']');
`))
	want := "released[root=A loading confirm=false sheet=S 0] dismissed[root=A asking confirm=true]"
	if got != want {
		t.Fatalf("the page under a sheet opened a dialog over it, or lost it.\n got: %s\nwant: %s", got, want)
	}
}

const beneathConfirmSource = `module Main exposing (main)


import UI exposing (vstack, text)


loadIt : Service () Int
loadIt =
    Service.declare GET "/api/load"


type Msg
    = Got (Result Service.Error Int)
    | Yes
    | No


pageA : Page
pageA =
    Page.create
        { path = "/a", title = "A"
        , init = ( "loading", Service.call loadIt () Got )
        , update = \msg m ->
            case msg of
                Got _ -> ( "asking", Cmd.none )
                Yes -> ( "yes", Cmd.none )
                No -> ( "no", Cmd.none )
        , view =
            \m ->
                if m == "asking" then
                    vstack []
                        [ text [] ("A " ++ m)
                        , UI.confirm { title = "Sure?", confirmLabel = "Yes", destructive = False, onConfirm = Yes, onCancel = No }
                        ]

                else
                    vstack [] [ text [] ("A " ++ m) ]
        , subscriptions = always Sub.none
        }


pageS : Page
pageS =
    Page.sheet
        (Page.create
            { path = "/s", title = "S"
            , init = ( 0, Cmd.none )
            , update = \_ m -> ( m + 1, Cmd.none )
            , view = \m -> vstack [] [ text [] ("S " ++ String.fromInt m) ]
            , subscriptions = always Sub.none
            }
        )


main : Cmd ()
main =
    App.frontend [ pageA, pageS ]
`
