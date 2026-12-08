package jsserve

import "testing"

// Keyboard.watch holds the keys that are down. A key that goes down in a text
// field is typing and is not recorded; a key that comes up is released
// wherever the focus is. A key held on the page and let go after a click or a
// Tab into a field stays in the set otherwise, and a game keeps moving the
// player while they type.
func TestAKeyReleasedInATextFieldIsReleased(t *testing.T) {
	src := `module Main exposing (main)


import UI exposing (vstack, text, textField)


type alias Model =
    { down : Int, chat : String }


type Msg
    = Keys { down : List Keyboard.Key }
    | Chat String


page : Page
page =
    Page.create
        { path = "/"
        , title = "Keys"
        , init = ( { down = 0, chat = "" }, Cmd.none )
        , update = \msg model ->
            case msg of
                Keys k -> ( { model | down = List.length k.down }, Cmd.none )
                Chat s -> ( { model | chat = s }, Cmd.none )
        , view = \model -> vstack [] [ text [] ("HELD[" ++ String.fromInt model.down ++ "]"), textField [] "chat" model.chat Chat ]
        , subscriptions = \_ -> Keyboard.watch Keys
        }


main : Cmd ()
main =
    App.frontend [ page ]
`
	got := runRouting(t, src, `
const fs = require('fs');
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
const flush = async () => { for (let i = 0; i < 4; i++) await new Promise((r) => setTimeout(r, 0)); };
const seen = [];
const held = () => (screenText().match(/HELD\[\d+\]/) || ['?'])[0];
const body = { tagName: 'BODY' };
const field = { tagName: 'INPUT' };
let prevented = 0;
const key = (type, code, target) => fireWindow(type, { code, target, preventDefault() { prevented++; } });
history.replaceState({ marDepth: 0, prevTitle: '' }, '', '/');
window.marRun(program);
(async () => {
await flush();
key('keydown', 'ArrowRight', body); await flush(); seen.push('down-on-page:' + held());
key('keyup', 'ArrowRight', field); await flush(); seen.push('up-in-field:' + held());
key('keydown', 'Tab', body); await flush(); seen.push('tab-down:' + held());
key('keyup', 'Tab', field); await flush(); seen.push('tab-up-in-field:' + held());
prevented = 0;
key('keydown', 'Space', field); await flush(); seen.push('typed-in-field:' + held());
key('keyup', 'Space', field); await flush(); seen.push('released-in-field:' + held());
seen.push('prevented-in-field=' + prevented);
process.stdout.write(seen.join(' '));
})().catch((e) => process.stdout.write('THREW ' + e.stack));
`)
	want := "down-on-page:HELD[1] up-in-field:HELD[0] tab-down:HELD[1] tab-up-in-field:HELD[0] " +
		"typed-in-field:HELD[0] released-in-field:HELD[0] prevented-in-field=0"
	if got != want {
		t.Fatalf("a key let go in a text field stayed held, or typing in it was taken as play.\n got: %s\nwant: %s", got, want)
	}
}
