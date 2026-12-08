package jsserve

import (
	"errors"
	"strings"
	"testing"

	"mar/internal/parity"
)

// A patched node shows the view of THIS render, all of it.
//
// The renderer wires listeners once and keeps nodes across renders, which is
// what lets a focused field keep its caret and a click land on a page that
// re-renders every frame. The price is that everything a listener or an
// attribute takes from the view has to be refreshed on every patch: a node
// kept with the view of its first render looks right and acts on a model
// that no longer exists. These tests type, reorder or toggle first, so that
// the current view and the first one disagree, and then read what the page
// does.

// currentViewPrelude boots the fixture and gives the drivers a way to find
// nodes by what they are, not by the renderer's element shape.
const currentViewPrelude = `
const fs = require('fs');
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
history.replaceState({ marDepth: 0, prevTitle: '' }, '', '/');
window.marRun(program);

function findAll(pred, n, out) {
  out = out || [];
  n = n || marRoot;
  if (pred(n)) out.push(n);
  for (const c of (n.children || [])) findAll(pred, c, out);
  return out;
}
const first = (pred) => findAll(pred)[0] || null;
const hasClass = (cls) => (n) => !!(n.classList && n.classList.contains(cls));
const buttonLabeled = (label) => first((n) => n.tagName === 'BUTTON' && n.textContent === label);
const typeInto = (input, text) => { input.value = text; input.dispatch('input', {}); };
const shown = (re) => (screenText().match(re) || ['?'])[0];
`

func runCurrentViewFixture(t *testing.T, runtime, src, driver string) string {
	t.Helper()
	program, err := parity.Compile(src, SerializeModule)
	if err != nil {
		t.Fatalf("compiling the fixture: %v", err)
	}
	out, err := parity.RunWeb(runtime, program, currentViewPrelude+driver)
	if errors.Is(err, parity.ErrNoNode) {
		t.Skip("node not installed")
	}
	if err != nil {
		t.Fatalf("node run: %v", err)
	}
	return out
}

// The toolbar buttons send a message built from the model: the draft as typed
// so far. Their labels never change, so the bar looks identical before and
// after typing, which is exactly when the mounted buttons are kept.
const toolbarDraftSrc = `module Main exposing (main)


import UI exposing (navigationStack, navigationTitle, topBarLeading, topBarTrailing, section, textField, text, button)


type Msg
    = Changed String
    | Save String
    | Stamp String


type alias Model =
    { draft : String
    , saved : String
    , stamped : String
    }


init : (Model, Cmd Msg)
init =
    ({ draft = "", saved = "", stamped = "" }, Cmd.none)


update : Msg -> Model -> (Model, Cmd Msg)
update msg model =
    case msg of
        Changed s ->
            ({ model | draft = s }, Cmd.none)

        Save s ->
            ({ model | saved = s }, Cmd.none)

        Stamp s ->
            ({ model | stamped = s }, Cmd.none)


view : Model -> View Msg
view model =
    navigationStack
        [ navigationTitle "Edit"
        , topBarLeading (button [] (Stamp model.draft) "Stamp")
        , topBarTrailing (button [] (Save model.draft) "Save")
        ]
        [ section []
            [ textField [] "Name" model.draft Changed
            , text [] ("SAVED[" ++ model.saved ++ "]")
            , text [] ("STAMPED[" ++ model.stamped ++ "]")
            ]
        ]


page : Page
page =
    Page.create
        { path = "/"
        , title = "Edit"
        , init = init
        , update = update
        , view = view
        , subscriptions = always Sub.none
        }


main : Cmd ()
main =
    App.frontend [ page ]
`

// The toolbar is where the bar's own nodes are kept across renders (a real
// click whose mousedown and mouseup straddle a replaced node fires nothing),
// so this checks both halves: the button is the SAME node after typing, and it
// sends what was typed.
func TestToolbarButtonsSendTheMessageOfTheCurrentRender(t *testing.T) {
	out := runCurrentViewFixture(t, runtimeJS, toolbarDraftSrc, `
const saveBefore = buttonLabeled('Save');
const stampBefore = buttonLabeled('Stamp');
typeInto(first((n) => n.tagName === 'INPUT'), 'abc');
const save = buttonLabeled('Save');
const stamp = buttonLabeled('Stamp');
save.click();
stamp.click();
process.stdout.write([
  shown(/SAVED\[[^\]]*\]/), shown(/STAMPED\[[^\]]*\]/),
  'kept=' + (save === saveBefore && stamp === stampBefore),
].join(' '));
`)
	for _, want := range []string{"SAVED[abc]", "STAMPED[abc]", "kept=true"} {
		if !strings.Contains(out, want) {
			t.Errorf("got %q, want it to contain %q", out, want)
		}
	}
}

// The delete and move handlers close over the list: `nameAt i model.items`
// names the row at i in the list as it is NOW, and the move handler carries
// the length. Reversing the list, then deleting, is the case where a handler
// from an earlier render names a different row.
const listEditSrc = `module Main exposing (main)


import UI exposing (vstack, text, button, keyedList, keyed, onDelete, onMove)


type Msg
    = Reverse
    | Delete String
    | Moved String Int Int


type alias Model =
    { items : List String
    , last : String
    }


init : (Model, Cmd Msg)
init =
    ({ items = [ "a", "b", "c", "d" ], last = "none" }, Cmd.none)


nameAt : Int -> List String -> String
nameAt i items =
    Maybe.withDefault "?" (List.head (List.drop i items))


update : Msg -> Model -> (Model, Cmd Msg)
update msg model =
    case msg of
        Reverse ->
            ({ model | items = List.reverse model.items }, Cmd.none)

        Delete s ->
            ({ model | items = List.filter (\x -> x /= s) model.items, last = "del:" ++ s }, Cmd.none)

        Moved n from to ->
            ({ model | last = "move:" ++ n ++ ":" ++ String.fromInt from ++ "->" ++ String.fromInt to }, Cmd.none)


row : String -> KeyedView Msg
row s =
    keyed s (text [] s)


view : Model -> View Msg
view model =
    vstack []
        [ text [] ("last=" ++ model.last)
        , button [] Reverse "reverse"
        , keyedList
            [ onDelete True (\i -> Delete (nameAt i model.items))
            , onMove True (Moved (String.fromInt (List.length model.items)))
            ]
            (List.map row model.items)
        ]


page : Page
page =
    Page.create
        { path = "/"
        , title = "List"
        , init = init
        , update = update
        , view = view
        , subscriptions = always Sub.none
        }


main : Cmd ()
main =
    App.frontend [ page ]
`

func TestListDeleteAndMoveActOnTheListOnScreen(t *testing.T) {
	out := runCurrentViewFixture(t, runtimeJS, listEditSrc, `
const said = [];
buttonLabeled('reverse').click();
// d c b a on screen: the first row's delete is d's.
first(hasClass('mar-row-delete')).click();
said.push(shown(/last=[^ ]*/));
// c b a: the first row is now c.
first(hasClass('mar-row-delete')).click();
said.push(shown(/last=[^ ]*/));
// b a: grab the first row, move it down one. The handler says how long the
// list was when it was built.
const handle = first(hasClass('mar-drag-handle'));
for (const k of [' ', 'ArrowDown', ' ']) {
  handle.dispatch('keydown', { key: k, target: handle, preventDefault() {}, stopPropagation() {} });
}
said.push(shown(/last=[^ ]*/));
process.stdout.write(said.join(' '));
`)
	if want := "last=del:d last=del:c last=move:2:0->1"; out != want {
		t.Errorf("got %q, want %q", out, want)
	}
}

// One toggle changes every attribute a text input takes from its view: the
// password field's kind, a placeholder, a width, a textArea's height and
// placeholder.
const inputAttrsSrc = `module Main exposing (main)


import UI exposing (vstack, button, textField, textArea, password, width, chars, height, lines)


type Msg
    = Toggle
    | PwChanged String
    | QueryChanged String
    | NoteChanged String


type alias Model =
    { show : Bool
    , pw : String
    , query : String
    , note : String
    }


init : (Model, Cmd Msg)
init =
    ({ show = False, pw = "hunter2", query = "", note = "" }, Cmd.none)


update : Msg -> Model -> (Model, Cmd Msg)
update msg model =
    case msg of
        Toggle ->
            ({ model | show = not model.show }, Cmd.none)

        PwChanged s ->
            ({ model | pw = s }, Cmd.none)

        QueryChanged s ->
            ({ model | query = s }, Cmd.none)

        NoteChanged s ->
            ({ model | note = s }, Cmd.none)


view : Model -> View Msg
view model =
    vstack []
        [ button [] Toggle "toggle"
        , textField (if model.show then [] else [ password ]) "Password" model.pw PwChanged
        , textField
            (if model.show then [] else [ width (chars 8) ])
            (if model.show then "Search posts" else "Search users")
            model.query
            QueryChanged
        , textArea
            (if model.show then [] else [ height (lines 5) ])
            (if model.show then "Posts note" else "Users note")
            model.note
            NoteChanged
        ]


page : Page
page =
    Page.create
        { path = "/"
        , title = "Inputs"
        , init = init
        , update = update
        , view = view
        , subscriptions = always Sub.none
        }


main : Cmd ()
main =
    App.frontend [ page ]
`

func TestTextInputsFollowTheirViewAfterTheFirstRender(t *testing.T) {
	out := runCurrentViewFixture(t, runtimeJS, inputAttrsSrc, `
const fields = () => findAll((n) => n.tagName === 'INPUT' || n.tagName === 'TEXTAREA');
const describe = () => {
  const [pw, query, note] = fields();
  return [
    'pw.type=' + pw.getAttribute('type'),
    'pw.autocomplete=' + pw.getAttribute('autocomplete'),
    'pw.value=' + pw.value,
    'query.placeholder=' + query.getAttribute('placeholder'),
    'query.maxWidth=' + (query.style.maxWidth || 'none'),
    'note.placeholder=' + note.getAttribute('placeholder'),
    'note.rows=' + note.getAttribute('rows'),
  ].join(' ');
};
const before = fields();
const lines = [describe()];
buttonLabeled('toggle').click();
lines.push(describe());
buttonLabeled('toggle').click();
lines.push(describe());
const kept = fields().every((n, i) => n === before[i]);
lines.push('kept=' + kept);
process.stdout.write(lines.join('\n'));
`)
	hidden := "pw.type=password pw.autocomplete=current-password pw.value=hunter2 " +
		"query.placeholder=Search users query.maxWidth=calc(8ch + 34px) " +
		"note.placeholder=Users note note.rows=5"
	shown := "pw.type=text pw.autocomplete=null pw.value=hunter2 " +
		"query.placeholder=Search posts query.maxWidth=none " +
		"note.placeholder=Posts note note.rows=3"
	want := strings.Join([]string{hidden, shown, hidden, "kept=true"}, "\n")
	if out != want {
		t.Errorf("got:\n%s\n\nwant:\n%s", out, want)
	}
}
