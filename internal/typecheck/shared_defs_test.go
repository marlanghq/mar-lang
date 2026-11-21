package typecheck

import (
	"strings"
	"testing"
)

// ADR 0026: a store is an App.shared def, a top-level definition of its own.
// Everywhere else `App.shared` would make a new store each time it runs, so
// the checker refuses it and says where it belongs.

const sharedDefsPrelude = `module M exposing (..)

type CountMsg
    = Add


countUpdate : CountMsg -> Int -> ( Int, Cmd CountMsg )
countUpdate _ n =
    ( n + 1, Cmd.none )


config =
    { init = ( 0, Cmd.none ), update = countUpdate, subscriptions = always Sub.none }
`

func TestAStoreIsATopLevelDefinitionOfItsOwn(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"applied", `
counter : App.Shared Int CountMsg
counter =
    App.shared config
`},
		{"piped in", `
counter =
    App.shared <| config
`},
		{"piped", `
counter =
    config |> App.shared
`},
		{"a record written out", `
counter =
    App.shared { init = ( 0, Cmd.none ), update = countUpdate, subscriptions = always Sub.none }
`},
		{"a name of its own that is not App's", `
shared : a -> a
shared x =
    x

counter =
    App.shared (shared config)

alsoFine =
    shared 3
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := checkSource(t, sharedDefsPrelude+tc.src); err != nil {
				t.Fatalf("a store defined at the top level was refused: %v", err)
			}
		})
	}
}

func TestAStoreAnywhereElseIsRefused(t *testing.T) {
	for _, tc := range []struct{ name, src, where string }{
		{"in a function", `
counterFor : Int -> App.Shared Int CountMsg
counterFor _ =
    App.shared config
`, "inside the function `counterFor`"},
		{"in a Page.withShared builder", `
outer =
    App.shared config

page =
    Page.withShared outer
        (\_ ->
            Page.withShared (App.shared config)
                (\n ->
                    Page.create
                        { path = "/"
                        , title = "N"
                        , init = ( n, Cmd.none )
                        , update = \_ m -> ( m, Cmd.none )
                        , view = \_ -> UI.text [] "N"
                        , subscriptions = always Sub.none
                        }
                )
        )
`, "inside the definition of `page`"},
		{"in a let", `
counter =
    let
        made = App.shared config
    in
    made
`, "inside the definition of `counter`"},
		{"handed around unapplied", `
make =
    App.shared
`, "inside the definition of `make`"},
		{"inside its own record", `
counter =
    App.shared { config | init = ( 0, Cmd.toShared (App.shared config) Add ) }
`, "inside the definition of `counter`"},
		{"written bare after exposing it", `
counterFor _ =
    shared config
`, "inside the function `counterFor`"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := sharedDefsPrelude + tc.src
			if tc.name == "written bare after exposing it" {
				src = strings.Replace(src, "module M exposing (..)\n", "module M exposing (..)\n\nimport App exposing (shared)\n", 1)
			}
			_, err := checkSource(t, src)
			if err == nil {
				t.Fatal("App.shared outside a top-level definition of its own type-checked")
			}
			msg := err.Error()
			if !strings.Contains(msg, "a store is a top-level definition of its own") || !strings.Contains(msg, tc.where) {
				t.Fatalf("the refusal does not say what and where.\nwant it to mention %q\ngot: %v", tc.where, msg)
			}
		})
	}
}
