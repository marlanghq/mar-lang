package jsserve

import (
	"strconv"
	"testing"
)

// A keyed list keeps each row's DOM node across renders, and moves as few of
// them as it can. A node that moves goes out of the document and back in, and
// the browser drops its focus on the way (and the scroll offset of anything
// scrollable inside it), so a row that did not change place must not move.
//
// The assertions read the row order, which node each row is, and how many
// rows were moved: insertBefore on a node that is already in the list.

const keyedChildrenSrc = `module Main exposing (main)


import UI exposing (vstack, hstack, text, button, keyedList, keyed)


type Msg
    = RemoveFirst
    | Reverse
    | FirstToEnd
    | LastToFirst
    | InsertFront
    | Duplicates
    | Relabel


type alias Item =
    { key : String
    , label : String
    }


init : ( List Item, Cmd Msg )
init =
    ( List.map (\k -> { key = k, label = k }) [ "a", "b", "c", "d", "e", "f" ], Cmd.none )


update : Msg -> List Item -> ( List Item, Cmd Msg )
update msg items =
    case msg of
        RemoveFirst ->
            ( List.drop 1 items, Cmd.none )

        Reverse ->
            ( List.reverse items, Cmd.none )

        FirstToEnd ->
            ( List.drop 1 items ++ List.take 1 items, Cmd.none )

        LastToFirst ->
            ( List.drop (List.length items - 1) items ++ List.take (List.length items - 1) items, Cmd.none )

        InsertFront ->
            ( { key = "new", label = "new" } :: items, Cmd.none )

        Duplicates ->
            ( [ { key = "x", label = "1" }, { key = "x", label = "2" } ], Cmd.none )

        Relabel ->
            ( List.map (\it -> { it | label = it.label ++ "+" }) items, Cmd.none )


row : Item -> KeyedView Msg
row it =
    keyed it.key (hstack [] [ text [] ("row:" ++ it.label) ])


view : List Item -> View Msg
view items =
    vstack []
        [ hstack []
            [ button [] RemoveFirst "remove-first"
            , button [] Reverse "reverse"
            , button [] FirstToEnd "first-to-end"
            , button [] LastToFirst "last-to-first"
            , button [] InsertFront "insert-front"
            , button [] Duplicates "duplicates"
            , button [] Relabel "relabel"
            ]
        , keyedList [] (List.map row items)
        ]


page : Page
page =
    Page.create
        { path = "/"
        , title = "Keyed"
        , init = init
        , update = update
        , view = view
        , subscriptions = always Sub.none
        }


main : Cmd ()
main =
    App.frontend [ page ]
`

// keyedDriver boots the fixture and defines the helpers the cases use:
// press(label), rows() (the row nodes in DOM order), label(rowNode), and a
// move counter on the list's body.
func keyedDriver(steps string) string {
	return `
const fs = require('fs');
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
history.replaceState({ marDepth: 0, prevTitle: '' }, '', '/');
window.marRun(program);
const press = (label, node) => { node = node || marRoot; if (node.textContent === label && node._on && node._on.click) { node.click(); return true; } return (node.children || []).some((c) => press(label, c)); };
const find = (pred, node) => { node = node || marRoot; if (pred(node)) return node; for (const c of node.children || []) { const f = find(pred, c); if (f) return f; } return null; };
const body = find((n) => n.classList && n.classList.contains('mar-section-body'));
const rows = () => body.children.slice();
const label = (r) => { const t = find((n) => typeof n.textContent === 'string' && n.textContent.startsWith('row:'), r); return t ? t.textContent.slice(4) : '?'; };
const order = () => rows().map(label).join(',');
let moves = 0;
const movedNodes = [];
const insertBefore = body.insertBefore;
body.insertBefore = function (c, ref) {
  if (c.parentNode === this) { moves++; movedNodes.push(c); }
  return insertBefore.call(this, c, ref);
};
const out = [];
` + steps + `
process.stdout.write(out.join(' '));
`
}

func TestKeyedListRemovingTheFirstRowMovesNoOtherRow(t *testing.T) {
	got := runRouting(t, keyedChildrenSrc, keyedDriver(`
const before = rows();
press('remove-first');
const after = rows();
out.push('order=' + order());
out.push('moves=' + moves);
out.push('same-nodes=' + after.every((r, i) => r === before[i + 1]));
`))
	want := "order=b,c,d,e,f moves=0 same-nodes=true"
	if got != want {
		t.Fatalf("deleting the first keyed row moved the rows after it.\n got: %s\nwant: %s", got, want)
	}
}

// Moving one row moves one node, whichever end it comes from: the first row
// sent to the end, or the last brought to the front.
func TestKeyedListMovingOneRowMovesOneNode(t *testing.T) {
	for _, tc := range []struct{ press, order string }{
		{"first-to-end", "b,c,d,e,f,a"},
		{"last-to-first", "f,a,b,c,d,e"},
	} {
		t.Run(tc.press, func(t *testing.T) {
			got := runRouting(t, keyedChildrenSrc, keyedDriver(`
const byLabel = new Map(rows().map((r) => [label(r), r]));
press('`+tc.press+`');
out.push('order=' + order());
out.push('moves=' + moves);
out.push('same-nodes=' + rows().every((r) => byLabel.get(label(r)) === r));
`))
			want := "order=" + tc.order + " moves=1 same-nodes=true"
			if got != want {
				t.Fatalf("moving one keyed row moved more than that row.\n got: %s\nwant: %s", got, want)
			}
		})
	}
}

// Reverse, insert and an in-place update keep every row on its own node, in
// the new order. Reversing six rows has to move five of them.
func TestKeyedListKeepsEachRowOnItsNode(t *testing.T) {
	got := runRouting(t, keyedChildrenSrc, keyedDriver(`
const byLabel = new Map(rows().map((r) => [label(r), r]));
const same = () => rows().every((r) => byLabel.get(label(r).replace(/\+$/, '')) === r);
press('reverse');
out.push('reverse=' + order() + '/' + moves + '/' + same());
moves = 0;
press('insert-front');
out.push('insert=' + order() + '/' + moves + '/' + rows().slice(1).every((r) => byLabel.get(label(r)) === r));
press('remove-first');
moves = 0;
press('relabel');
out.push('relabel=' + order() + '/' + moves + '/' + same());
`))
	want := "reverse=f,e,d,c,b,a/5/true insert=new,f,e,d,c,b,a/0/true relabel=f+,e+,d+,c+,b+,a+/0/true"
	if got != want {
		t.Fatalf("keyed reconciliation lost a row's node or its order.\n got: %s\nwant: %s", got, want)
	}
}

// The row that holds focus stays where it is in the DOM even when the
// shortest set of moves would move it: moving it would blur it. Moving the
// first row to the end then moves the five others around it.
func TestKeyedListDoesNotMoveTheFocusedRow(t *testing.T) {
	got := runRouting(t, keyedChildrenSrc, keyedDriver(`
const first = rows()[0];
document.activeElement = first.children[0];
press('first-to-end');
out.push('order=' + order());
out.push('focused-moved=' + movedNodes.includes(first));
out.push('moves=' + moves);
`))
	want := "order=b,c,d,e,f,a focused-moved=false moves=5"
	if got != want {
		t.Fatalf("the focused keyed row was moved.\n got: %s\nwant: %s", got, want)
	}
}

// Two rows with the same key are matched by occurrence, each to its own
// node, so both show their new content.
func TestKeyedListWithARepeatedKeyShowsEveryRow(t *testing.T) {
	got := runRouting(t, keyedChildrenSrc, keyedDriver(`
press('duplicates');
const before = rows();
press('relabel');
out.push('order=' + order());
out.push('same-nodes=' + rows().every((r, i) => r === before[i]));
`))
	want := "order=1+,2+ same-nodes=true"
	if got != want {
		t.Fatalf("a repeated key showed stale content.\n got: %s\nwant: %s", got, want)
	}
}

// keyedReorderSrc is a list in edit mode: Space grabs a row, the arrow keys
// move it, Space drops it and sends onMove.
const keyedReorderSrc = `module Main exposing (main)


import UI exposing (vstack, hstack, text, keyedList, keyed, onMove)


type Msg
    = Moved Int Int


moveItem : Int -> Int -> List String -> List String
moveItem from to items =
    let
        item =
            List.take 1 (List.drop from items)

        rest =
            List.take from items ++ List.drop (from + 1) items
    in
    List.take to rest ++ item ++ List.drop to rest


page : Page
page =
    Page.create
        { path = "/"
        , title = "Reorder"
        , init = ( [ "a", "b", "c", "d", "e" ], Cmd.none )
        , update =
            \msg items ->
                case msg of
                    Moved from to ->
                        ( moveItem from to items, Cmd.none )
        , view =
            \items ->
                vstack []
                    [ keyedList [ onMove True Moved ] (List.map (\k -> keyed k (hstack [] [ text [] ("row:" ++ k) ])) items)
                    ]
        , subscriptions = always Sub.none
        }


main : Cmd ()
main =
    App.frontend [ page ]
`

// The keyboard moves the grabbed row in the DOM while the arrow keys are
// pressed, before the program has the new order. The render that follows the
// drop finds every row on its own node already: it moves nothing, and the
// grabbed row, which keeps the focus, still shows its own content.
func TestAKeyboardReorderKeepsEachRowOnItsNode(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start int
		keys  string
		order string
	}{
		{"first-down-two", 0, "ArrowDown,ArrowDown", "b,c,a,d,e"},
		{"last-up-three", 4, "ArrowUp,ArrowUp,ArrowUp", "a,e,b,c,d"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := runRouting(t, keyedReorderSrc, keyedDriver(`
const byLabel = new Map(rows().map((r) => [label(r), r]));
const grabbed = rows()[`+strconv.Itoa(tc.start)+`];
const key = (k) => grabbed.dispatch('keydown', { key: k, preventDefault() {} });
document.activeElement = grabbed;
key(' ');
'`+tc.keys+`'.split(',').forEach(key);
moves = 0;
key(' ');
out.push('order=' + order());
out.push('same-nodes=' + rows().every((r) => byLabel.get(label(r)) === r));
out.push('grabbed-shows=' + label(grabbed));
out.push('moves=' + moves);
`))
			want := "order=" + tc.order + " same-nodes=true grabbed-shows=" + string("abcde"[tc.start]) + " moves=0"
			if got != want {
				t.Fatalf("the render after a keyboard reorder put rows on other rows' nodes.\n got: %s\nwant: %s", got, want)
			}
		})
	}
}
