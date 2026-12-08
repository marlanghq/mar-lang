package typecheck

import (
	"strings"
	"testing"

	"mar/internal/ast"
	"mar/internal/parser"
)

// `pattern <- task` in a `let` is Task.andThen (docs/mar.md 3.7): the right
// side is a Task, the pattern binds what it produces, and the rest of the
// block is the function that value is handed to. The runtimes run the
// program from internal/conformance/sugar.go; these pin what the checker
// accepts, refuses and writes onto the tree.

func TestTaskBindBindsWhatTheTaskProduces(t *testing.T) {
	// The shape docs/mar.md 3.7 teaches: `found` is the Maybe the Task
	// produces, not the Task.
	res, err := checkSource(t, `module M exposing (..)


toggle : Int -> Task Int
toggle id =
    let
        found <- Task.succeed (Just id)
    in
    case found of
        Just n ->
            Task.succeed (n + 1)

        Nothing ->
            Task.succeed 0


bump t =
    let
        n <- t

        doubled =
            n * 2
    in
    Task.succeed (doubled + 1)
`)
	if err != nil {
		t.Fatalf("a `<-` over a Task should check: %v", err)
	}
	if got := Pretty(res.ValueTypes["bump"]); got != "Task number -> Task number" {
		t.Errorf("bump : %s, want Task number -> Task number", got)
	}
}

// The one-line form ADR 0010 shows for drawing a seed on the backend.
func TestTaskBindDrawsASeed(t *testing.T) {
	res, err := checkSource(t, `module M exposing (..)


card : Random.Generator Int
card =
    Random.int 1 52


deal =
    let seed <- Random.seed in
    Task.succeed (Random.step (Random.list 40 card) seed)
`)
	if err != nil {
		t.Fatalf("ADR 0010's `let seed <- Random.seed in ...` should check: %v", err)
	}
	if got := Pretty(res.ValueTypes["deal"]); got != "Task (List Int, Random.Seed)" {
		t.Errorf("deal : %s, want Task (List Int, Random.Seed)", got)
	}
}

func TestTaskBindRefusesAValueThatIsNotATask(t *testing.T) {
	_, err := checkSource(t, `module M exposing (..)


weird : Int
weird =
    let
        m <- 7
    in
    m + 1
`)
	if err == nil {
		t.Fatal("`m <- 7` checked clean; 7 is not a Task")
	}
	msg := err.Error()
	if !strings.Contains(msg, "right side of `<-` has to be a Task") || !strings.Contains(msg, "`m = ...`") {
		t.Errorf("expected the message to name `<-` and offer `m = ...`, got: %v", msg)
	}
}

func TestTaskBindRefusesABlockThatDoesNotEndInATask(t *testing.T) {
	_, err := checkSource(t, `module M exposing (..)


plain =
    let
        n <- Task.succeed 41
    in
    n + 1
`)
	if err == nil {
		t.Fatal("a `<-` block that ends in an Int checked clean")
	}
	msg := err.Error()
	if !strings.Contains(msg, "binds with `<-` on line 6") || !strings.Contains(msg, "Task.succeed") {
		t.Errorf("expected the message to name the `<-` and suggest Task.succeed, got: %v", msg)
	}
}

func TestTaskBindPatternMustMatchEveryValue(t *testing.T) {
	_, err := checkSource(t, `module M exposing (..)


pick =
    let
        (Just n) <- Task.succeed (Just 1)
    in
    Task.succeed n
`)
	if err == nil || !strings.Contains(err.Error(), "can fail to match") {
		t.Fatalf("a refutable `<-` pattern should be refused like a `let` one, got: %v", err)
	}
}

func TestTaskBindValueIsNotGeneralized(t *testing.T) {
	// What the Task produces is one value of one type, as a lambda
	// parameter is: an empty list it produced cannot be a List Int here and
	// a List String there.
	_, err := checkSource(t, `module M exposing (..)


both =
    let
        xs <- Task.succeed []
    in
    Task.succeed ( List.sum (1 :: xs), String.join "," ("a" :: xs) )
`)
	if err == nil {
		t.Fatal("a value bound by `<-` was used at two types")
	}
	// The same use of a value bound with `=` is fine: that one is a scheme.
	if _, err := checkSource(t, `module M exposing (..)


both =
    let
        xs =
            []
    in
    Task.succeed ( List.sum (1 :: xs), String.join "," ("a" :: xs) )
`); err != nil {
		t.Fatalf("the `=` control should check: %v", err)
	}
}

// The tree the runtimes receive says Task.andThen: no binding is left marked
// as a `<-`, and each became an application of Task.andThen to a lambda.
func TestTaskBindIsWrittenAsTaskAndThen(t *testing.T) {
	mod, err := parser.Parse(`module M exposing (..)


run : Task String
run =
    let
        prefix =
            "n="

        n <- Task.succeed 1

        ( a, b ) <- Task.succeed ( n, 2 )
    in
    Task.succeed (prefix ++ String.fromInt (a + b))
`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := CheckModule(mod); err != nil {
		t.Fatalf("typecheck: %v", err)
	}
	var body ast.Expr
	for _, d := range mod.Decls {
		if v, ok := d.(*ast.ValueDecl); ok && v.Name == "run" {
			body = v.Body
		}
	}
	binds, andThens := 0, 0
	var walk func(e ast.Expr)
	walk = func(e ast.Expr) {
		switch n := e.(type) {
		case *ast.ELet:
			for _, b := range n.Bindings {
				if b.IsBind {
					binds++
				}
			}
		case *ast.EQualified:
			if strings.Join(n.Module, ".") == "Task" && n.Name == "andThen" {
				andThens++
			}
		}
		ast.EachChild(e, walk)
	}
	walk(body)
	if binds != 0 || andThens != 2 {
		t.Errorf("after checking: %d `<-` bindings and %d Task.andThen; want 0 and 2", binds, andThens)
	}
	let, ok := body.(*ast.ELet)
	if !ok || len(let.Bindings) != 1 {
		t.Fatalf("the binding before the first `<-` should stay a `let` around the chain, got %T", body)
	}
}

// A line checked on its own, as the REPL checks one, is rewritten the same
// way, including when the line is itself a `let` that starts with a `<-`.
func TestTaskBindInALoneExpression(t *testing.T) {
	mod, err := parser.Parse("module Repl exposing (..)\n__repl =\n    let\n        n <- Task.succeed 1\n    in\n    Task.succeed (n + 1)\n")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	vd := mod.Decls[0].(*ast.ValueDecl)
	s := NewSubst()
	s.EnableExprTracking()
	if _, err := Infer(vd.Body, BaseEnv(), s); err != nil {
		t.Fatalf("infer: %v", err)
	}
	out := ElaborateExpr(vd.Body, s, CtorsFromEnv(BaseEnv()))
	app, ok := out.(*ast.EApp)
	if !ok {
		t.Fatalf("the line should come back as an application of Task.andThen, got %T", out)
	}
	fn, ok := app.Fn.(*ast.EApp)
	if !ok {
		t.Fatalf("expected Task.andThen applied to the continuation, got %T", app.Fn)
	}
	if q, ok := fn.Fn.(*ast.EQualified); !ok || q.Name != "andThen" {
		t.Fatalf("expected Task.andThen at the head, got %T", fn.Fn)
	}
}
