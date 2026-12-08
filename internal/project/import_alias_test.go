package project

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mar/internal/runtime"
	"mar/internal/typecheck"
)

// writeProject lays out one .mar file per module under a fresh directory and
// returns the directory.
func writeProject(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mar.json"), []byte(`{ "name": "al", "locale": "en" }`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// aliasedModule exposes one of each kind of name a qualifier can reach: an
// unannotated value, one whose type is a server-only builtin (`Column Int`),
// a function, a custom type with its constructors, and a record alias, whose
// name is both a type and a constructor.
const aliasedModule = `module A exposing (..)

x =
    1

k =
    Entity.serial

double n =
    n * 2

type Color
    = Red
    | Blue

type alias Point =
    { x : Int, y : Int }
`

// `import A as B` makes B a second name for A: `B.k` reaches exactly what
// `A.k` does, for values, constructors in expressions and patterns, and types
// in annotations.
func TestImportAliasReachesEveryExport(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"A.mar": aliasedModule,
		"Main.mar": `module Main exposing (main)

import A as B

y =
    B.k

z =
    B.x

paint : B.Color -> Int
paint c =
    case c of
        B.Red ->
            B.double 1

        B.Blue ->
            0

origin : B.Point
origin =
    B.Point 0 0

main : Cmd ()
main =
    Cmd.none
`,
	})

	proj, err := Load(dir)
	if err != nil {
		t.Fatalf("mar check refused names reached through an alias: %v", err)
	}
	a, main := proj.Modules["A"].ValueTypes, proj.Modules["Main"].ValueTypes
	for _, c := range []struct{ viaAlias, original string }{
		{"y", "k"},
		{"z", "x"},
	} {
		got, want := typecheck.Pretty(main[c.viaAlias]), typecheck.Pretty(a[c.original])
		if got != want {
			t.Errorf("Main.%s = B.%s has type %s; A.%s has %s", c.viaAlias, c.original, got, c.original, want)
		}
	}
}

// The reference is resolved for the runtimes too: they evaluate what the
// alias names, not a module called B.
func TestImportAliasEvaluates(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"A.mar": aliasedModule,
		"Main.mar": `module Main exposing (main)

import A as B

z : Int
z =
    B.x

paint : B.Color -> Int
paint c =
    case c of
        B.Red ->
            B.double 1

        B.Blue ->
            0

painted : Int
painted =
    paint B.Red

built : Int
built =
    (B.Point 3 4).y

main : Cmd ()
main =
    Cmd.none
`,
	})

	rEnv, _, err := LoadIntoEnvForRuntime(filepath.Join(dir, "Main.mar"), nil)
	if err != nil {
		t.Fatalf("load+eval failed: %v", err)
	}
	for name, want := range map[string]int64{
		"Main.z":       1,
		"Main.painted": 2,
		"Main.built":   4,
	} {
		v, ok := rEnv.Lookup(name)
		if !ok {
			t.Fatalf("%s not found in env", name)
		}
		got, ok := v.(runtime.VInt)
		if !ok {
			t.Fatalf("%s: expected VInt, got %T (%v)", name, v, v)
		}
		if got.V != want {
			t.Errorf("%s = %d, want %d", name, got.V, want)
		}
	}
}

// One qualifier can stand for several modules, as in Elm: two imports may
// share an alias, and an alias may also be the name of a builtin module. Each
// reference goes to the one module that has the name.
func TestImportAliasSharedByModules(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"A.mar": aliasedModule,
		"C.mar": `module C exposing (..)

w =
    "w"
`,
		"Main.mar": `module Main exposing (main)

import A as List
import C as List

fromA : Int
fromA =
    List.x

fromC : String
fromC =
    List.w

builtin : List Int
builtin =
    List.map List.double [ 1, 2 ]

main : Cmd ()
main =
    Cmd.none
`,
	})

	if _, err := Load(dir); err != nil {
		t.Fatalf("a qualifier shared by several modules should reach each one's names: %v", err)
	}
}

// When more than one of the modules behind a qualifier has the name, the
// reference is ambiguous, and the error names every candidate.
func TestImportAliasAmbiguousName(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"A.mar": aliasedModule,
		"C.mar": `module C exposing (..)

x =
    2
`,
		"Main.mar": `module Main exposing (main)

import A as B
import C as B

y =
    B.x

main : Cmd ()
main =
    Cmd.none
`,
	})

	_, err := Load(dir)
	if err == nil {
		t.Fatal("B.x is both A.x and C.x, and was accepted")
	}
	for _, want := range []string{"ambiguous", "`A.x`", "`C.x`"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %s:\n%v", want, err)
		}
	}
}

// A name the module does not have is reported as written.
func TestImportAliasUnknownName(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"A.mar": aliasedModule,
		"Main.mar": `module Main exposing (main)

import A as B

y =
    B.nope

main : Cmd ()
main =
    Cmd.none
`,
	})

	_, err := Load(dir)
	if err == nil || !strings.Contains(err.Error(), "unknown qualified name: B.nope") {
		t.Fatalf("want an error naming B.nope, got %v", err)
	}
}
