package typecheck

import (
	"strings"
	"testing"

	"mar/internal/ast"
	"mar/internal/parser"
)

// A record type alias is also a positional constructor, the same as Elm:
// `type alias Point = { x : Int, y : Int }` introduces
// `Point : Int -> Int -> Point`. It resolves as an ordinary value, so it can
// be applied directly or passed bare to a higher-order function like
// Random.map2: the shape a faithful "Touch me When" port needs.
func TestRecordAliasConstructorResolves(t *testing.T) {
	src := `module M exposing (..)
type Shape = Circle | Square
type alias Shapes = { left : Shape, right : Shape }
type Msg = Got Shapes
shapeGen : Random.Generator Shape
shapeGen = Random.uniform Circle [ Square ]
shapesGen : Random.Generator Shapes
shapesGen = Random.map2 Shapes shapeGen shapeGen
cmd : Cmd Msg
cmd = Random.generate Got shapesGen
`
	if _, err := checkSource(t, src); err != nil {
		t.Fatalf("record alias as constructor should typecheck; got: %v", err)
	}
}

// Because the constructor is a named value (not a desugared anonymous
// lambda), a misapplication is reported against the alias name with the
// offending argument pointed at: the same diagnostic quality as any named
// function, instead of a generic "cannot unify" anchored at the binding.
// This is the whole reason for registering it in the typechecker rather than
// desugaring before inference.
func TestRecordAliasConstructorNamesErrors(t *testing.T) {
	src := `module M exposing (..)
type Color = Pink | Blue
type alias ColoredShape = { color : Color, big : Bool }
type alias Shapes = { left : ColoredShape, right : ColoredShape }
bad : Shapes
bad = Shapes (ColoredShape Pink True) Pink
`
	_, err := checkSource(t, src)
	if err == nil {
		t.Fatal("expected a type error for the misapplied constructor")
	}
	msg := err.Error()
	if !strings.Contains(msg, "Shapes") || !strings.Contains(msg, "argument") {
		t.Errorf("error should name `Shapes` and point at the argument; got: %s", msg)
	}
}

// Only closed record aliases become constructors. A non-record alias like
// `type alias Id = Int` is transparent and introduces no value, so using it
// in expression position stays an unknown-identifier error.
func TestNonRecordAliasIsNotAConstructor(t *testing.T) {
	src := `module M exposing (..)
type alias Id = Int
bad : Id
bad = Id 5
`
	if _, err := checkSource(t, src); err == nil {
		t.Fatal("expected an error: a non-record alias is not a constructor")
	}
}

// A record alias's name builds the record, and a record carries no tag for a
// pattern to match, so `Pair l r` as a pattern could never match: the branch
// would be dead on every runtime. Elm refuses it; so does Mar, wherever a
// pattern can name it.
func TestRecordAliasConstructorIsNotAPattern(t *testing.T) {
	for name, body := range map[string]string{
		"case": `sumP p =
    case p of
        Pair l r ->
            l + r

        _ ->
            -1`,
		"let": `sumP p =
    let
        (Pair l r) =
            p
    in
    l + r`,
		"nested": `sumP m =
    case m of
        Just (Pair l r) ->
            l + r

        _ ->
            -1`,
	} {
		src := "module M exposing (..)\n\n\ntype alias Pair =\n    { left : Int, right : Int }\n\n\n" + body + "\n"
		_, err := checkSource(t, src)
		if err == nil {
			t.Errorf("%s: a record alias in a pattern checked clean", name)
			continue
		}
		msg := err.Error()
		if !strings.Contains(msg, "`Pair` builds a record") || !strings.Contains(msg, "{ left, right }") {
			t.Errorf("%s: expected the message to name `Pair` and suggest its fields, got: %v", name, msg)
		}
	}
}

// The same refusal for an alias another module declares, reached qualified.
func TestImportedRecordAliasConstructorIsNotAPattern(t *testing.T) {
	env := BaseEnv()
	env.Define("Geo.Point", TArrow{From: TInt, To: TArrow{From: TInt, To: TRecord{
		Fields: map[string]Type{"x": TInt, "y": TInt}, Order: []string{"x", "y"}}}})
	src := `module M exposing (..)


f p =
    case p of
        Geo.Point a b ->
            a + b
`
	_, err := checkSourceIn(t, env, src)
	if err == nil || !strings.Contains(err.Error(), "`Geo.Point` builds a record") {
		t.Fatalf("expected Geo.Point in a pattern to be refused, got: %v", err)
	}
}

// Only an alias whose body is a record type written out builds a value, as in
// Elm. An alias of a record alias names the same record type and is no
// constructor, applied or in a pattern.
func TestAnAliasOfARecordAliasIsNotAConstructor(t *testing.T) {
	for name, use := range map[string]string{
		"applied": `bad : Int
bad = (Spot 1 2).y`,
		"pattern": `bad : Spot -> Int
bad s =
    case s of
        Spot a b ->
            a + b`,
	} {
		src := "module M exposing (..)\ntype alias Point = { x : Int, y : Int }\ntype alias Spot = Point\n" + use + "\n"
		_, err := checkSource(t, src)
		if err == nil || !strings.Contains(err.Error(), "Spot") {
			t.Errorf("%s: expected `Spot` to be refused as a constructor, got: %v", name, err)
		}
	}
	// As a type it is the record type.
	ok := `module M exposing (..)
type alias Point = { x : Int, y : Int }
type alias Spot = Point
moved : Spot -> Spot
moved s = { s | x = s.x + 1 }
start : Spot
start = Point 1 2
`
	if _, err := checkSource(t, ok); err != nil {
		t.Fatalf("an alias of a record alias is still its record type: %v", err)
	}
}

// The checker writes the meaning it gave each constructor name into the tree:
// a name it resolved to a record alias's constructor becomes the lambda that
// builds the record, and any other constructor stays as written. Here the
// module's own Point (a Shape constructor) hides the Point that Geo's alias
// introduces, and Geo.Point, qualified, is the alias.
func TestTheCheckerRewritesTheRecordConstructorsItResolved(t *testing.T) {
	env := BaseEnv()
	env.Define("Geo.Point", TArrow{From: TInt, To: TArrow{From: TInt, To: TRecord{
		Fields: map[string]Type{"x": TInt, "y": TInt}, Order: []string{"x", "y"}}}})
	src := `module M exposing (..)


type Shape
    = Point Int
    | Circle Int


type alias Size =
    { w : Int, h : Int }


local : Shape
local =
    Point 7


qualified : Int
qualified =
    (Geo.Point 1 2).y


sized : Int
sized =
    (Size 3 4).h
`
	resetVarIDsForTesting()
	mod, err := parser.Parse(src)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := CheckModuleWith(mod, env, nil, nil); err != nil {
		t.Fatalf("check: %v", err)
	}
	bodies := map[string]ast.Expr{}
	for _, d := range mod.Decls {
		if v, ok := d.(*ast.ValueDecl); ok {
			bodies[v.Name] = v.Body
		}
	}
	// local = Point 7: the head stays the Shape constructor.
	if app, ok := bodies["local"].(*ast.EApp); !ok {
		t.Errorf("local: expected an application, got %T", bodies["local"])
	} else if c, ok := app.Fn.(*ast.ECtor); !ok || c.Name != "Point" {
		t.Errorf("local: the module's own Point was rewritten: %T", app.Fn)
	}
	// (Geo.Point 1 2).y and (Size 3 4).h: each head is the record lambda,
	// with the fields in declaration order.
	for name, fields := range map[string][]string{"qualified": {"x", "y"}, "sized": {"w", "h"}} {
		access, ok := bodies[name].(*ast.EFieldAccess)
		if !ok {
			t.Errorf("%s: expected a field access, got %T", name, bodies[name])
			continue
		}
		head := access.Record
		for {
			app, ok := head.(*ast.EApp)
			if !ok {
				break
			}
			head = app.Fn
		}
		lam, ok := head.(*ast.ELambda)
		if !ok {
			t.Errorf("%s: the record constructor reached the tree as %T, not as its lambda", name, head)
			continue
		}
		rec, ok := lam.Body.(*ast.ERecord)
		if !ok || len(rec.Fields) != len(fields) {
			t.Errorf("%s: the lambda does not build a %d-field record", name, len(fields))
			continue
		}
		for i, f := range fields {
			if rec.Fields[i].Name != f {
				t.Errorf("%s: field %d is %s, want %s", name, i, rec.Fields[i].Name, f)
			}
		}
	}
}
