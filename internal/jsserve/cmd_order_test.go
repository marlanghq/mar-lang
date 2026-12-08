package jsserve

import (
	"strconv"
	"strings"
	"testing"

	"mar/internal/parityfixture"
)

// The browser's half of parityfixture.CmdOrderCases, through the real page
// runtime: each case's button is pressed and the log is read once the click
// has been handled. Everything in these batches resolves without waiting on
// the network, so the whole order is settled when the click returns.
func TestTheBrowserDeliversCmdMessagesInOrder(t *testing.T) {
	var presses strings.Builder
	for _, c := range parityfixture.CmdOrderCases {
		presses.WriteString("press(" + strconv.Quote(c.Button) + "); seen.push((screenText().match(/LOG\\[[^\\]]*\\]/) || ['?'])[0]);\n")
	}
	got := runRouting(t, parityfixture.CmdOrderSource, `
const fs = require('fs');
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
const seen = [];
const press = (label, node) => { node = node || marRoot; if (node.textContent === label && node._on && node._on.click) { node.click(); return true; } return (node.children || []).some((c) => press(label, c)); };
history.replaceState({ marDepth: 0, prevTitle: '' }, '', '/');
window.marRun(program);
`+presses.String()+`
process.stdout.write(seen.join(' '));
`)
	answers := strings.Fields(got)
	if len(answers) != len(parityfixture.CmdOrderCases) {
		t.Fatalf("the page answered %d cases of %d: %s", len(answers), len(parityfixture.CmdOrderCases), got)
	}
	for i, c := range parityfixture.CmdOrderCases {
		if want := "LOG[" + c.Log + "]"; answers[i] != want {
			t.Errorf("%s (%s)\n  browser: %s\n  want:    %s", c.Msg, c.Why, answers[i], want)
		}
	}
}

// A page asks for a value and navigates in one batch. The value comes first,
// to the page while it is still on screen, so the push its update asks for is
// allowed, and it lands after the batch's own push: A, then B, then C on top.
// The phone queues all three on the main actor in that order (Cmd.perform and
// Nav.push in MarBuiltins.swift).
func TestAValueAskedForBeforeANavigationArrivesFirst(t *testing.T) {
	src := `module Main exposing (main)


import UI exposing (vstack, text, button)


type Msg
    = Go
    | Stamp Int


pageA : Page
pageA =
    Page.create
        { path = "/a", title = "A"
        , init = ( "fresh", Cmd.none )
        , update = \msg m ->
            case msg of
                Go -> ( "going", Cmd.batch [ Cmd.perform Stamp (Task.succeed 5), Nav.push "/b" ] )
                Stamp n -> ( "stamped " ++ String.fromInt n, Nav.push "/c" )
        , view = \m -> vstack [] [ text [] ("A " ++ m), button [] Go "bump" ]
        , subscriptions = always Sub.none
        }


type OtherMsg
    = Other


pageB : Page
pageB =
    Page.create
        { path = "/b", title = "B"
        , init = ( 0, Cmd.none )
        , update = \_ m -> ( m + 1, Cmd.none )
        , view = \m -> vstack [] [ text [] ("B " ++ String.fromInt m) ]
        , subscriptions = always Sub.none
        }


pageC : Page
pageC =
    Page.create
        { path = "/c", title = "C"
        , init = ( 0, Cmd.none )
        , update = \_ m -> ( m + 1, Cmd.none )
        , view = \m -> vstack [] [ text [] ("C " ++ String.fromInt m) ]
        , subscriptions = always Sub.none
        }


main : Cmd ()
main =
    App.frontend [ pageA, pageB, pageC ]
`
	got := runRouting(t, src, routingPrelude+`
program.devMode = true;
window.marRun(program);
(async () => {
await flush(); note('mount');
bump(); await flush(); note('after-go');
seen.push('navRefused=' + warns.filter((w) => w.includes('ignored Nav.push')).length);
history.back(); await flush(); note('back');
history.back(); await flush(); note('back-twice');
done();
})().catch((e) => process.stdout.write('THREW ' + e.stack));
`)
	want := "mount[A fresh bump] after-go[C 0] navRefused=0 back[B 0] back-twice[A stamped 5 bump]"
	if got != want {
		t.Fatalf("the value and the navigation did not land in the order the batch asked for them.\n got: %s\nwant: %s", got, want)
	}
}

// Auth.logout answers at once, without waiting for the server, and its answer
// waits its turn like any other: `Cmd.batch [ Auth.logout L, Cmd.perform B t ]`
// delivers L and then B, and what L's update returns comes after B, as the
// phone's Auth.logout does with its reply on the main actor.
func TestAuthLogoutAnswersInTurn(t *testing.T) {
	src := `module Main exposing (main)


import UI exposing (vstack, text, button)


type Msg
    = Go
    | L (Result String ())
    | B Int
    | C Int


page : Page
page =
    Page.create
        { path = "/", title = "Out"
        , init = ( "", Cmd.none )
        , update = \msg log ->
            case msg of
                Go -> ( "", Cmd.batch [ Auth.logout L, Cmd.perform B (Task.succeed 0) ] )
                L _ -> ( log ++ "L", Cmd.perform C (Task.succeed 0) )
                B _ -> ( log ++ "B", Cmd.none )
                C _ -> ( log ++ "C", Cmd.none )
        , view = \log -> vstack [] [ button [] Go "bump", text [] ("LOG[" ++ log ++ "]") ]
        , subscriptions = always Sub.none
        }


main : Cmd ()
main =
    App.frontend [ page ]
`
	got := runRouting(t, src, `
const fs = require('fs');
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
history.replaceState({ marDepth: 0, prevTitle: '' }, '', '/');
window.marRun(program);
bump();
process.stdout.write((screenText().match(/LOG\[[^\]]*\]/) || ['?'])[0]);
`)
	if want := "LOG[LBC]"; got != want {
		t.Fatalf("Auth.logout's answer did not wait its turn.\n got: %s\nwant: %s", got, want)
	}
}

// Auth.logout forgets who is signed in when its own answer is handed back,
// in turn, not when the batch starts: a message an earlier Cmd of the same
// batch hands back still reaches the protected page with its user. On the
// phone Auth.logout forgets the user in the task it queues for its reply,
// behind that message, and a page keeps the user it was mounted with.
func TestAuthLogoutForgetsTheUserInTurn(t *testing.T) {
	src := `module Main exposing (main)


import UI exposing (vstack, text, button)


type alias User =
    { id : Int }


type Msg
    = Go
    | B Int
    | L (Result String ())


pageP : Page
pageP =
    Page.protected
        { path = "/p", title = "P"
        , init = \_ -> ( "start", Cmd.none )
        , update = \user msg m ->
            case msg of
                Go -> ( m, Cmd.batch [ Cmd.perform B (Task.succeed 0), Auth.logout L ] )
                B _ -> ( m ++ " b" ++ String.fromInt user.id, Cmd.none )
                L _ -> ( m ++ " l", Cmd.none )
        , view = \_ m -> vstack [] [ text [] ("A " ++ m), button [] Go "bump" ]
        , subscriptions = \_ _ -> Sub.none
        }


pageQ : Page
pageQ =
    Page.create
        { path = "/q", title = "Q"
        , init = ( 0, Cmd.none )
        , update = \_ m -> ( m, Cmd.none )
        , view = \m -> vstack [] [ text [] ("B " ++ String.fromInt m) ]
        , subscriptions = always Sub.none
        }


main : Cmd ()
main =
    App.frontend [ pageP, pageQ ]
`
	got := runRouting(t, src, protectedPrelude+`
const failures = [];
console.error = (...a) => { const s = a.map(String).join(' '); if (s.includes('[mar]')) failures.push(s); };
(async () => {
await flush(); note('mount');
bump(); await flush(); note('after-go');
seen.push('failures=' + failures.length);
process.stdout.write(seen.join(' '));
})().catch((e) => process.stdout.write('THREW ' + e.stack));
`)
	want := "mount[A start bump] after-go[A start b1 l bump] failures=0"
	if got != want {
		t.Fatalf("the user was gone before the batch's earlier message reached the protected page.\n got: %s\nwant: %s", got, want)
	}
}
