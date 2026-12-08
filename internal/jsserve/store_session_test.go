package jsserve

import (
	"errors"
	"testing"

	"mar/internal/parity"
)

// A store holds what its init and its messages fetched for the person signed
// in, so it belongs to that session (ADR 0053): a sign-in, a sign-out or a
// 401 starts every store over, and a reply to a request the store made in the
// session before is dropped. A whoami answer only says which session the
// stores were made in.
//
// The store below asks the server for the signed-in person's name, and counts
// marks the page sends it. The fake server answers /name with the name of
// whoever is signed in, or 401.
const storeSessionSource = `module Main exposing (main)


import UI exposing (vstack, text, button)


type alias User =
    { id : Int, email : String }


type alias Store =
    { who : String, marks : Int }


type StoreMsg
    = Loaded (Result String String)
    | Mark


storeUpdate : StoreMsg -> Store -> ( Store, Cmd StoreMsg )
storeUpdate msg store =
    case msg of
        Loaded (Ok name) ->
            ( { store | who = name }, Cmd.none )

        Loaded (Err _) ->
            ( { store | who = "nobody" }, Cmd.none )

        Mark ->
            ( { store | marks = store.marks + 1 }, Cmd.none )


profile : App.Shared Store StoreMsg
profile =
    App.shared
        { init = ( { who = "-", marks = 0 }, Http.get "/name" Loaded )
        , update = storeUpdate
        , subscriptions = \_ -> Sub.none
        }


type alias Model =
    { n : Int }


type Msg
    = SignIn String
    | SignedIn (Result Service.Error (Auth.VerifyOutcome User))
    | SignOut
    | SignedOut (Result String ())
    | Ask
    | Answered (Result String (Maybe User))
    | MarkIt


update : Msg -> Model -> ( Model, Cmd Msg )
update msg model =
    case msg of
        SignIn code ->
            ( model, Auth.verifyCode { email = "someone@example.com", code = code } SignedIn )

        SignedIn _ ->
            ( model, Cmd.none )

        SignOut ->
            ( model, Auth.logout SignedOut )

        SignedOut _ ->
            ( model, Cmd.none )

        Ask ->
            ( model, Auth.me Answered )

        Answered _ ->
            ( model, Cmd.none )

        MarkIt ->
            ( model, Cmd.toShared profile Mark )


home : Store -> Page
home store =
    Page.create
        { path = "/"
        , title = "Home"
        , init = ( { n = 0 }, Cmd.none )
        , update = update
        , view =
            \_ ->
                vstack []
                    [ text [] ("who=" ++ store.who ++ " marks=" ++ String.fromInt store.marks)
                    , button [] (SignIn "1") "in-1"
                    , button [] (SignIn "2") "in-2"
                    , button [] SignOut "out"
                    , button [] Ask "me"
                    , button [] MarkIt "mark"
                    ]
        , subscriptions = always Sub.none
        }


main : Cmd ()
main =
    App.frontend [ Page.withShared profile home ]
`

func TestAStoreBelongsToTheSessionItWasMadeIn(t *testing.T) {
	program, err := parity.Compile(storeSessionSource, SerializeModule)
	if err != nil {
		t.Fatalf("compiling the fixture: %v", err)
	}
	got, err := parity.RunWeb(runtimeJS, program, `
const fs = require('fs');
const users = { '1': { id: 1, email: 'ana@example.com', name: 'Ana' }, '2': { id: 2, email: 'bia@example.com', name: 'Bia' } };
let current = users['1'];
let nameDelay = 0;
const answer = (status, body, delay) => new Promise((res) => setTimeout(() => res({
  ok: status >= 200 && status < 300, status, headers: { get: () => null },
  text: () => Promise.resolve(body),
  json: () => Promise.resolve(JSON.parse(body)),
}), delay || 0));
global.fetch = (url, init) => {
  const path = String(url);
  if (path === '/name') {
    const who = current;
    return who ? answer(200, who.name, nameDelay) : answer(401, '{"error":"unauthorized"}', 0);
  }
  if (path === '/_auth/verify-code') {
    const body = JSON.parse(init.body);
    current = users[body.code];
    const { name, ...user } = current;
    return answer(200, JSON.stringify(user));
  }
  if (path === '/_auth/logout') { current = null; return answer(200, '{}'); }
  if (path === '/_auth/whoami') {
    if (!current) return answer(200, 'null');
    const { name, ...user } = current;
    return answer(200, JSON.stringify(user));
  }
  return answer(404, '{}');
};
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
history.replaceState({ marDepth: 0, prevTitle: '' }, '', '/');
window.marRun(program);
const flush = async () => { for (let i = 0; i < 8; i++) await new Promise((r) => setTimeout(r, 0)); };
const wait = (ms) => new Promise((r) => setTimeout(r, ms));
const press = (label, node) => {
  node = node || marRoot;
  if (node.tagName === 'BUTTON' && node.textContent === label && node._on && node._on.click) { node.click(); return true; }
  return (node.children || []).some((c) => press(label, c));
};
const shown = () => (screenText().match(/who=\S+ marks=\d+/) || ['-'])[0];
const seen = [];
const note = (step) => seen.push(step + ':' + shown());
(async () => {
await flush(); note('load');
press('mark'); await flush(); note('mark');
press('me'); await flush(); note('me');
press('out'); await flush(); note('out');
press('mark'); await flush(); note('mark');
press('in-2'); await flush(); note('in-2');
press('mark'); await flush();
press('in-2'); await flush(); note('in-2-again');
nameDelay = 40;
press('in-1'); await flush();
nameDelay = 0;
press('out'); await wait(80); await flush(); note('out-while-loading');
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
	want := "load:who=Ana marks=0 mark:who=Ana marks=1 me:who=Ana marks=1" +
		" out:who=nobody marks=0 mark:who=nobody marks=1 in-2:who=Bia marks=0" +
		" in-2-again:who=Bia marks=1 out-while-loading:who=nobody marks=0"
	if got != want {
		t.Fatalf("a store outlived the session it was made in.\n got: %s\nwant: %s\n\n"+
			"marks that survive `out` or `in-2`: the stores did not start over; "+
			"who=Ana at the end: a reply from the session before reached the store.", got, want)
	}
}
