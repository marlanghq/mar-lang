package jsserve

import (
	"testing"
)

// Escape and the browser's Back close a UI.sheet. One document keydown
// listener and one window popstate listener do it for every sheet, finding the
// open sheet on screen when the key or Back arrives:
//
//   - only the sheet on top closes: the inner one of a sheet over a sheet,
//     nothing when a UI.confirm or a presented route is over it;
//   - a sheet whose page is not on screen (left by a navigation) is never
//     dispatched to;
//   - listeners do not pile up per visit, each holding a page that is gone.

const sheetDismissSrc = `module Main exposing (main)


import UI exposing (vstack, text, button, sheet, confirm)


type Msg
    = OpenOuter
    | OuterDismissed
    | OpenInner
    | InnerDismissed
    | CloseInner
    | Ask
    | Cancelled
    | Confirmed
    | GoB
    | GoS
    | CloseAndGoB


type alias Model =
    { outer : Bool
    , inner : Bool
    , asking : Bool
    , log : String
    }


init : ( Model, Cmd Msg )
init =
    ( { outer = False, inner = False, asking = False, log = "" }, Cmd.none )


update : Msg -> Model -> ( Model, Cmd Msg )
update msg m =
    case msg of
        OpenOuter ->
            ( { m | outer = True }, Cmd.none )

        OuterDismissed ->
            ( { m | outer = False, log = m.log ++ "outer;" }, Cmd.none )

        OpenInner ->
            ( { m | inner = True }, Cmd.none )

        InnerDismissed ->
            ( { m | inner = False, log = m.log ++ "inner;" }, Cmd.none )

        CloseInner ->
            ( { m | inner = False }, Cmd.none )

        Ask ->
            ( { m | asking = True }, Cmd.none )

        Cancelled ->
            ( { m | asking = False, log = m.log ++ "cancel;" }, Cmd.none )

        Confirmed ->
            ( { m | asking = False }, Cmd.none )

        GoB ->
            ( m, Nav.push "/b" )

        GoS ->
            ( m, Nav.push "/s" )

        CloseAndGoB ->
            ( { m | outer = False }, Nav.push "/b" )


flag : Bool -> String
flag b =
    if b then
        "1"

    else
        "0"


viewA : Model -> View Msg
viewA m =
    vstack []
        [ text [] ("A outer=" ++ flag m.outer ++ " inner=" ++ flag m.inner ++ " log=" ++ m.log)
        , button [] OpenOuter "open-outer"
        , button [] GoS "go-s"
        , sheet { open = m.outer, onDismiss = OuterDismissed, outlet = "outer" }
            [ vstack []
                [ button [] OpenInner "open-inner"
                , button [] GoB "go-b"
                , button [] CloseAndGoB "close-go-b"
                , sheet { open = m.inner, onDismiss = InnerDismissed, outlet = "inner" }
                    [ vstack []
                        [ button [] CloseInner "close-inner"
                        , button [] Ask "ask"
                        , button [] GoB "inner-go-b"
                        , if m.asking then
                            confirm { title = "Sure?", confirmLabel = "Yes", destructive = False, onConfirm = Confirmed, onCancel = Cancelled }

                          else
                            UI.empty
                        ]
                    ]
                ]
            ]
        ]


pageA : Page
pageA =
    Page.create
        { path = "/a"
        , title = "A"
        , init = init
        , update = update
        , view = viewA
        , subscriptions = always Sub.none
        }


-- B counts every message it gets, so one meant for A shows up here.
pageB : Page
pageB =
    Page.create
        { path = "/b"
        , title = "B"
        , init = ( 0, Cmd.none )
        , update = \_ n -> ( n + 1, Cmd.none )
        , view = \n -> vstack [] [ text [] ("B n=" ++ String.fromInt n) ]
        , subscriptions = always Sub.none
        }


-- A presented route with a UI.sheet of its own.
pageS : Page
pageS =
    Page.sheet
        (Page.create
            { path = "/s"
            , title = "S"
            , init = init
            , update = update
            , view =
                \m ->
                    vstack []
                        [ text [] ("S inner=" ++ flag m.inner ++ " log=" ++ m.log)
                        , button [] OpenInner "open-s-inner"
                        , sheet { open = m.inner, onDismiss = InnerDismissed, outlet = "s-inner" }
                            [ text [] "s inner sheet" ]
                        ]
            , subscriptions = always Sub.none
            }
        )


main : Cmd ()
main =
    App.frontend [ pageA, pageB, pageS ]
`

// sheetDriver boots the fixture on /a with helpers: press(label) clicks a
// button anywhere on screen (the sheets included), escape() presses Escape,
// shown() is what #mar-root says, flush() lets the deferred history clean-up
// run.
func sheetDriver(steps string) string {
	return `
const fs = require('fs');
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
history.replaceState({ marDepth: 0, prevTitle: '' }, '', '/a');
const flush = async () => { for (let i = 0; i < 4; i++) await new Promise((r) => setTimeout(r, 0)); };
const clickIn = (label, node) => { if (node.textContent === label && node._on && node._on.click) { node.click(); return true; } return (node.children || []).some((c) => clickIn(label, c)); };
const press = async (label) => { if (!clickIn(label, marRoot) && !clickIn(label, document.body)) throw new Error('no button ' + label); await flush(); };
const escape = async () => { fireDocument('keydown', { key: 'Escape', preventDefault() {} }); await flush(); };
const back = async () => { history.back(); await flush(); };
const shown = () => (screenText().match(/[AB] [a-z]+=[^ ]*( [a-z]+=[^ ]*)*/) || ['?'])[0];
const seen = [];
window.marRun(program);
(async () => {
` + steps + `
process.stdout.write(seen.join(' | '));
})().catch((e) => process.stdout.write('THREW ' + e.stack));
`
}

// Ten visits to a page holding two sheets leave the document and the window
// with the listeners they had after the first.
func TestSheetListenersDoNotPileUpPerVisit(t *testing.T) {
	got := runRouting(t, sheetDismissSrc, sheetDriver(`
const count = () => 'keydown=' + (docOn.keydown || []).length + ',popstate=' + (winOn.popstate || []).length;
const first = count();
for (let i = 0; i < 10; i++) {
  globalThis.__marNav.push('/b'); await flush();
  await back();
}
seen.push(shown());
seen.push('same=' + (count() === first));
`))
	want := "A outer=0 inner=0 log= | same=true"
	if got != want {
		t.Fatalf("sheet listeners piled up across visits.\n got: %s\nwant: %s", got, want)
	}
}

// A sheet over a sheet: Escape closes the one on top, then the one under it.
func TestEscapeClosesOnlyTheSheetOnTop(t *testing.T) {
	got := runRouting(t, sheetDismissSrc, sheetDriver(`
await press('open-outer'); await press('open-inner');
seen.push(shown());
await escape(); seen.push(shown());
await escape(); seen.push(shown());
seen.push('url-sheet=' + (history.state.__marSheet || '-'));
`))
	want := "A outer=1 inner=1 log= | A outer=1 inner=0 log=inner; | A outer=0 inner=0 log=inner;outer; | url-sheet=-"
	if got != want {
		t.Fatalf("Escape closed the wrong sheets.\n got: %s\nwant: %s", got, want)
	}
}

// Back leaves one history entry, the one the sheet opened last pushed, so it
// closes that sheet alone.
func TestBackClosesOnlyTheSheetOnTop(t *testing.T) {
	got := runRouting(t, sheetDismissSrc, sheetDriver(`
await press('open-outer'); await press('open-inner');
await back(); seen.push(shown() + ' url-sheet=' + (history.state.__marSheet || '-'));
await back(); seen.push(shown() + ' url-sheet=' + (history.state.__marSheet || '-'));
`))
	want := "A outer=1 inner=0 log=inner; url-sheet=outer | A outer=0 inner=0 log=inner;outer; url-sheet=-"
	if got != want {
		t.Fatalf("Back closed the wrong sheets.\n got: %s\nwant: %s", got, want)
	}
}

// The program closing the inner sheet drops that sheet's history entry with a
// history.back() of the runtime's own, which must not close the outer one.
func TestClosingTheInnerSheetLeavesTheOuterOneOpen(t *testing.T) {
	got := runRouting(t, sheetDismissSrc, sheetDriver(`
await press('open-outer'); await press('open-inner');
await press('close-inner');
seen.push(shown() + ' url-sheet=' + (history.state.__marSheet || '-'));
`))
	want := "A outer=1 inner=0 log= url-sheet=outer"
	if got != want {
		t.Fatalf("closing the inner sheet closed the outer one too.\n got: %s\nwant: %s", got, want)
	}
}

// A UI.confirm is drawn over every sheet, so Escape cancels it and leaves the
// sheets alone.
func TestEscapeGoesToTheConfirmOverASheet(t *testing.T) {
	got := runRouting(t, sheetDismissSrc, sheetDriver(`
await press('open-outer'); await press('open-inner'); await press('ask');
await escape(); seen.push(shown());
`))
	want := "A outer=1 inner=1 log=cancel;"
	if got != want {
		t.Fatalf("Escape reached a sheet under a confirm dialog.\n got: %s\nwant: %s", got, want)
	}
}

// A navigation from an open sheet leaves the sheet's page. On the next page,
// Escape and Back have nothing to do with that sheet: Escape changes nothing,
// and Back returns to the page as it was left, sheet open, which Escape then
// closes. The backdrop still closes it too.
func TestASheetOnAPageUnderANavigation(t *testing.T) {
	got := runRouting(t, sheetDismissSrc, sheetDriver(`
await press('open-outer'); await press('go-b');
seen.push(shown());
await escape(); seen.push(shown());
await back(); seen.push(shown());
await escape(); seen.push(shown());
await press('open-outer');
const backdrop = (function find(n) { if (n.classList && n.classList.contains('mar-sheet-backdrop') && n.classList.contains('mar-sheet-open')) return n; for (const c of n.children || []) { const f = find(c); if (f) return f; } return null; })(marRoot);
backdrop.dispatch('click', { target: backdrop }); await flush();
seen.push(shown());
`))
	want := "B n=0 | B n=0 | A outer=1 inner=0 log= | A outer=0 inner=0 log=outer; | A outer=0 inner=0 log=outer;outer;"
	if got != want {
		t.Fatalf("a sheet left by a navigation answered Escape or Back.\n got: %s\nwant: %s", got, want)
	}
}

// A UI.sheet open inside a presented route is on top of the route: Escape
// closes the sheet first, then the route.
func TestEscapeClosesASheetInsideAPresentedRouteFirst(t *testing.T) {
	got := runRouting(t, sheetDismissSrc, sheetDriver(`
const route = () => (sheetText().match(/S inner=\d log=[^ ]*/) || ['-'])[0];
await press('go-s'); await press('open-s-inner');
seen.push(route());
await escape(); seen.push(route());
await escape(); seen.push(route() + ' ' + shown());
`))
	want := "S inner=1 log= | S inner=0 log=inner; | - A outer=0 inner=0 log="
	if got != want {
		t.Fatalf("Escape did not close the sheet inside the presented route first.\n got: %s\nwant: %s", got, want)
	}
}

// A button in an open sheet navigates and leaves the sheet open. The sheet's
// history entry stays under the destination: Back shows the page with its
// sheet open, Forward still goes to the destination, and once the sheet is on
// screen again the next Back closes it.
func TestASheetLeftOpenByANavigationKeepsItsEntry(t *testing.T) {
	got := runRouting(t, sheetDismissSrc, sheetDriver(histHelper+`
await press('open-outer'); await press('go-b'); note();
await back(); note();
history.forward(); await flush(); note();
await back(); note();
await back(); note();
`))
	want := "B n=0 /a,/a?sheet=outer,*/b | " +
		"A outer=1 inner=0 log= /a,*/a?sheet=outer,/b | " +
		"B n=0 /a,/a?sheet=outer,*/b | " +
		"A outer=1 inner=0 log= /a,*/a?sheet=outer,/b | " +
		"A outer=0 inner=0 log=outer; */a,/a?sheet=outer,/b"
	if got != want {
		t.Fatalf("a navigation from an open sheet lost the sheet's entry or the one ahead of it.\n got: %s\nwant: %s", got, want)
	}
}

// The same from the inner sheet of two: both entries stay under the
// destination, and Back closes the inner sheet, then the outer one.
func TestTwoSheetsLeftOpenByANavigationKeepTheirEntries(t *testing.T) {
	got := runRouting(t, sheetDismissSrc, sheetDriver(histHelper+`
await press('open-outer'); await press('open-inner'); await press('inner-go-b'); note();
await back(); note();
await back(); note();
await back(); note();
`))
	want := "B n=0 /a,/a?sheet=outer,/a?sheet=inner,*/b | " +
		"A outer=1 inner=1 log= /a,/a?sheet=outer,*/a?sheet=inner,/b | " +
		"A outer=1 inner=0 log=inner; /a,*/a?sheet=outer,/a?sheet=inner,/b | " +
		"A outer=0 inner=0 log=inner;outer; */a,/a?sheet=outer,/a?sheet=inner,/b"
	if got != want {
		t.Fatalf("a navigation from the inner of two open sheets lost their entries.\n got: %s\nwant: %s", got, want)
	}
}

// A dispatch that closes the sheet and navigates puts the destination in the
// sheet's entry: the sheet's own clean-up does not take the destination off
// the screen, and Back goes to the page, sheet closed.
func TestClosingASheetAndNavigatingReplacesItsEntry(t *testing.T) {
	got := runRouting(t, sheetDismissSrc, sheetDriver(histHelper+`
await press('open-outer'); await press('close-go-b'); note();
await back(); note();
`))
	want := "B n=0 /a,*/b | A outer=0 inner=0 log= */a,/b"
	if got != want {
		t.Fatalf("closing a sheet and navigating left a stale entry or bounced back.\n got: %s\nwant: %s", got, want)
	}
}

// histHelper adds note(), which records what is on screen and the history,
// the current entry starred.
const histHelper = `
const hist = () => entries.map((e, i) => (i === cursor ? '*' : '') + e.path + (e.search || '')).join(',');
const note = () => seen.push(shown() + ' ' + hist());
`
