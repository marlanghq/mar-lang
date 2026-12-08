package typecheck

import (
	"strings"
	"testing"

	"mar/internal/ast"
	"mar/internal/parser"
	"mar/internal/stdnames"
)

// List.sum is one name over two element types, and the checker is the only
// party that can tell them apart in the case that matters: an empty list. It
// records the answer on the reference node (ast.EQualified.Impl), so these
// tests are about what ends up written there, not just what typechecks.

func checkSrc(t *testing.T, src string) *CheckResult {
	t.Helper()
	mod, err := parser.Parse(src)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	res, err := CheckModule(mod)
	if err != nil {
		t.Fatalf("typecheck: %v", err)
	}
	return res
}

func TestPolymorphicSumSignature(t *testing.T) {
	env := BaseEnv()
	for _, name := range []string{"List.sum", "List.product"} {
		scheme, ok := env.Lookup(name)
		if !ok {
			t.Fatalf("%s missing from BaseEnv", name)
		}
		// The published signature feeds the LSP and the /reference site, so
		// an erased constraint here would advertise a type the compiler
		// rejects: you cannot sum strings.
		if got, want := Pretty(Instantiate(scheme)), "List number -> number"; got != want {
			t.Errorf("%s : %s, want %s", name, got, want)
		}
	}
}

func TestPolymorphicSumAcceptsBothElementTypes(t *testing.T) {
	checkSrc(t, `module M exposing (..)

ints : Int
ints =
    List.sum [ 1, 2, 3 ]


money : Decimal
money =
    List.sum [ 1.50, 2.25 ]


times : Decimal
times =
    List.product [ 1.5, 2.0 ]
`)
}

func TestPolymorphicSumRejectsNonNumbers(t *testing.T) {
	mod, err := parser.Parse(`module M exposing (..)

bad : String
bad =
    List.sum [ "a", "b" ]
`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	_, err = CheckModule(mod)
	if err == nil {
		t.Fatal("summing strings should not typecheck")
	}
	if !strings.Contains(err.Error(), "number") {
		t.Errorf("error should name the number constraint, got: %v", err)
	}
}

// The load-bearing one. An empty list has no element to inspect, so the zero
// the runtime hands back can only come from the checker having written down
// which member this occurrence resolved to: at Int the plain List.sum, at
// Decimal the native that takes a dictionary, handed the Decimal one.
func TestEmptyListElaboratesToDecimalImplementation(t *testing.T) {
	mod, err := parser.Parse(`module M exposing (..)

nothingYet : List Decimal
nothingYet =
    []


total : Decimal
total =
    List.sum nothingYet


count : Int
count =
    List.sum []
`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := CheckModule(mod); err != nil {
		t.Fatalf("typecheck: %v", err)
	}

	var refs []*ast.EQualified
	var walk func(e ast.Expr)
	walk = func(e ast.Expr) {
		switch n := e.(type) {
		case *ast.EQualified:
			if n.Name == "sum" {
				refs = append(refs, n)
			}
		case *ast.EApp:
			walk(n.Fn)
			walk(n.Arg)
		}
	}
	for _, d := range mod.Decls {
		if vd, ok := d.(*ast.ValueDecl); ok {
			walk(vd.Body)
		}
	}

	if len(refs) != 2 {
		t.Fatalf("expected 2 List.sum references, found %d", len(refs))
	}
	// Source order: the Decimal one, then the Int one.
	dec := refs[0]
	if dec.Impl != stdnames.ListSumWithDict || len(dec.Dicts) != 1 || !dec.Dicts[0].Decimal {
		t.Errorf("Decimal call site: Impl = %q, Dicts = %+v; want %s with the Decimal dictionary", dec.Impl, dec.Dicts, stdnames.ListSumWithDict)
	}
	if refs[1].Impl != "" || refs[1].Dicts != nil {
		t.Errorf("Int call site: Impl = %q, Dicts = %+v; want neither (the plain List.sum)", refs[1].Impl, refs[1].Dicts)
	}
}

// The natives behind List.sum and List.product are registered in the
// runtimes but deliberately absent from the typecheck env, which is what
// keeps the language at one name.
func TestDecimalImplementationsAreNotWritable(t *testing.T) {
	env := BaseEnv()
	for _, name := range []string{stdnames.ListSumWithDict, stdnames.ListProductWithDict, "Decimal.sum"} {
		if _, ok := env.Lookup(name); ok {
			t.Errorf("%s is reachable from Mar source; it must stay internal", name)
		}
	}
}

// Absent from the env is not enough: the runtimes look a reference's Impl up
// in the environment around it, where a definition of the program hides a
// builtin of the same name. So the names cannot be ones a program can define,
// and a program's own listSumWith and listProductWith are ordinary functions
// that no reference to List.sum or List.product reads.
func TestDictionaryNativesHaveNamesNoProgramCanDefine(t *testing.T) {
	for _, name := range []string{stdnames.ListSumWithDict, stdnames.ListProductWithDict} {
		src := "module Main exposing (..)\n\n\n" + name + " : Int -> Int\n" + name + " n =\n    n\n"
		if _, err := parser.Parse(src); err == nil {
			t.Errorf("a program can define %s, so its definition would hide the native", name)
		}
	}

	mod, err := parser.Parse(`module Main exposing (..)


listSumWith : Int -> Int
listSumWith n =
    n * 100


listProductWith : Int -> Int
listProductWith n =
    n * 1000


total : Decimal
total =
    List.sum [ 1.5 ] + List.product [ 2.5 ] + Decimal.fromInt (listSumWith 1 + listProductWith 1)
`)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := CheckModule(mod); err != nil {
		t.Fatalf("typecheck: %v", err)
	}
	var impls []string
	var walk func(e ast.Expr)
	walk = func(e ast.Expr) {
		switch n := e.(type) {
		case *ast.EQualified:
			impls = append(impls, n.Name+"="+n.Impl)
		case *ast.EVar:
			impls = append(impls, n.Name+"="+n.Impl)
		}
		ast.EachChild(e, walk)
	}
	for _, d := range mod.Decls {
		if vd, ok := d.(*ast.ValueDecl); ok && vd.Name == "total" {
			walk(vd.Body)
		}
	}
	got := strings.Join(impls, " ")
	want := "sum=" + stdnames.ListSumWithDict + " product=" + stdnames.ListProductWithDict +
		" fromInt= listSumWith= listProductWith="
	if got != want {
		t.Errorf("references in total read %q, want %q", got, want)
	}
}
