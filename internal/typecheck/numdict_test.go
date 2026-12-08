package typecheck

import (
	"testing"

	"mar/internal/ast"
	"mar/internal/parser"
	"mar/internal/stdnames"
)

// What the dictionary pass (numdict.go, ADR 0045) writes onto the tree. The
// runtimes do exactly what these fields say, so these pin the decisions; the
// values the runtimes get from them are pinned by the conformance program
// (internal/conformance/numdict.go).

const numDictModule = `module M exposing (..)

double : number -> number
double x =
    x * 2


useInt : Int
useInt =
    double 3


useDec : Decimal
useDec =
    double 1.5


addTwice : number -> number
addTwice v =
    let
        add1 =
            \y -> y + 1
    in
    add1 (add1 v)


fixed : Int -> Int
fixed n =
    n + 1


localAtInt : Int
localAtInt =
    let
        top =
            16

        grow =
            \y -> y * 2
    in
    grow top + top


localAtDecimal : Decimal
localAtDecimal =
    let
        grow =
            \y -> y * 2
    in
    grow 1.5


total : List number -> number
total xs =
    List.sum xs


bump v =
    v + 1


one =
    1
`

func numDictDecls(t *testing.T) (map[string]*ast.ValueDecl, *CheckResult) {
	t.Helper()
	return checkedDecls(t, numDictModule)
}

func checkedDecls(t *testing.T, src string) (map[string]*ast.ValueDecl, *CheckResult) {
	t.Helper()
	resetVarIDsForTesting()
	mod, err := parser.Parse(src)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	res, err := CheckModule(mod)
	if err != nil {
		t.Fatalf("typecheck: %v", err)
	}
	decls := map[string]*ast.ValueDecl{}
	for _, d := range mod.Decls {
		if v, ok := d.(*ast.ValueDecl); ok {
			decls[v.Name] = v
		}
	}
	return decls, res
}

// collect returns every node of type T in e, in source order.
func collect[T ast.Expr](e ast.Expr) []T {
	var out []T
	var walk func(ast.Expr)
	walk = func(x ast.Expr) {
		if n, ok := x.(T); ok {
			out = append(out, n)
		}
		ast.EachChild(x, walk)
	}
	walk(e)
	return out
}

func varsNamed(e ast.Expr, name string) []*ast.EVar {
	var out []*ast.EVar
	for _, v := range collect[*ast.EVar](e) {
		if v.Name == name {
			out = append(out, v)
		}
	}
	return out
}

func TestNumDictLiteralUsesTheDefinitionsDictionary(t *testing.T) {
	decls, _ := numDictDecls(t)
	double := decls["double"]
	if len(double.Dicts) != 1 {
		t.Fatalf("double takes %v, want one dictionary", double.Dicts)
	}
	lits := collect[*ast.EInt](double.Body)
	if len(lits) != 1 || lits[0].Dict != double.Dicts[0] {
		t.Fatalf("the literal in double reads %q, want double's own %q", lits[0].Dict, double.Dicts[0])
	}
}

func TestNumDictReferencesPassTheirInstantiation(t *testing.T) {
	decls, _ := numDictDecls(t)

	// At Int a reference reads the plain binding and passes nothing.
	for _, ref := range varsNamed(decls["useInt"].Body, "double") {
		if ref.Impl != "" || ref.Dicts != nil {
			t.Errorf("double at Int: Impl %q, Dicts %v; want the plain name and no dictionaries", ref.Impl, ref.Dicts)
		}
	}

	// At Decimal it reads the polymorphic form and passes Decimal.
	refs := varsNamed(decls["useDec"].Body, "double")
	if len(refs) != 1 {
		t.Fatalf("found %d references to double in useDec", len(refs))
	}
	if refs[0].Impl != ast.PolyName("double") {
		t.Errorf("double at Decimal reads %q, want %q", refs[0].Impl, ast.PolyName("double"))
	}
	if len(refs[0].Dicts) != 1 || !refs[0].Dicts[0].Decimal || refs[0].Dicts[0].Param != "" {
		t.Errorf("double at Decimal passes %+v, want the Decimal dictionary", refs[0].Dicts)
	}
}

func TestNumDictLetPolymorphismHandsTheDictionaryOn(t *testing.T) {
	decls, _ := numDictDecls(t)
	addTwice := decls["addTwice"]
	if len(addTwice.Dicts) != 1 {
		t.Fatalf("addTwice takes %v, want one dictionary", addTwice.Dicts)
	}
	lets := collect[*ast.ELet](addTwice.Body)
	if len(lets) != 1 || len(lets[0].Bindings) != 1 {
		t.Fatalf("expected one let with one binding in addTwice")
	}
	add1 := lets[0].Bindings[0]
	if len(add1.Dicts) != 1 {
		t.Fatalf("add1 takes %v, want one dictionary", add1.Dicts)
	}
	if lit := collect[*ast.EInt](add1.Body); len(lit) != 1 || lit[0].Dict != add1.Dicts[0] {
		t.Errorf("the literal in add1 should read add1's own dictionary %q", add1.Dicts[0])
	}
	// add1 is used at addTwice's own variable, so each use hands on
	// addTwice's dictionary.
	for _, ref := range varsNamed(lets[0].Body, "add1") {
		if len(ref.Dicts) != 1 || ref.Dicts[0].Param != addTwice.Dicts[0] {
			t.Errorf("add1 is passed %+v, want addTwice's %q", ref.Dicts, addTwice.Dicts[0])
		}
	}
}

func TestNumDictMonomorphicDefinitionsTakeNone(t *testing.T) {
	decls, _ := numDictDecls(t)
	for _, name := range []string{"fixed", "useInt", "useDec"} {
		if d := decls[name].Dicts; d != nil {
			t.Errorf("%s takes %v, want no dictionaries", name, d)
		}
		for _, lit := range collect[*ast.EInt](decls[name].Body) {
			if lit.Dict != "" {
				t.Errorf("a literal in %s reads %q, want a fixed member", name, lit.Dict)
			}
		}
	}
}

func TestNumDictExportedSchemesNameThePolymorphicForm(t *testing.T) {
	_, res := numDictDecls(t)
	for _, name := range []string{"bump", "one", "double"} {
		f, ok := res.ValueTypes[name].(TForall)
		if !ok {
			t.Fatalf("%s exports %s, want a scheme", name, Pretty(res.ValueTypes[name]))
		}
		if len(f.Dicts) != 1 {
			t.Errorf("%s exports Dicts %v, want one", name, f.Dicts)
		}
		if want := "M." + ast.PolyName(name); f.Poly != want {
			t.Errorf("%s exports Poly %q, want %q", name, f.Poly, want)
		}
	}
	f, ok := res.ValueTypes["fixed"].(TForall)
	if ok && (f.Dicts != nil || f.Poly != "") {
		t.Errorf("fixed exports Dicts %v, Poly %q; want none", f.Dicts, f.Poly)
	}
	// An unannotated literal is still `number` to every reader (ADR 0013):
	// the dictionary is how it gets there, not a change of type.
	if got := Pretty(res.ValueTypes["one"]); got != "number" {
		t.Errorf("one : %s, want number", got)
	}
}

// A `let` binding's uses are all in sight, so one used at Int throughout is
// what it would be with no dictionaries: nothing to take, nothing to pass, a
// plain literal. Most generalized bindings in real programs are this one.
func TestNumDictLetUsedAtIntTakesNone(t *testing.T) {
	decls, _ := numDictDecls(t)
	body := decls["localAtInt"].Body
	for _, l := range collect[*ast.ELet](body) {
		for _, b := range l.Bindings {
			if b.Dicts != nil {
				t.Errorf("a binding used at Int takes %v, want none", b.Dicts)
			}
		}
	}
	for _, lit := range collect[*ast.EInt](body) {
		if lit.Dict != "" {
			t.Errorf("literal %d reads %q, want a plain Int", lit.Value, lit.Dict)
		}
	}
	for _, name := range []string{"top", "grow"} {
		for _, ref := range varsNamed(body, name) {
			if ref.Dicts != nil || ref.Impl != "" {
				t.Errorf("%s passes %+v (Impl %q), want nothing", name, ref.Dicts, ref.Impl)
			}
		}
	}
}

func TestNumDictLetUsedAtDecimalTakesOne(t *testing.T) {
	decls, _ := numDictDecls(t)
	body := decls["localAtDecimal"].Body
	lets := collect[*ast.ELet](body)
	if len(lets) != 1 {
		t.Fatalf("expected one let in localAtDecimal")
	}
	grow := lets[0].Bindings[0]
	if len(grow.Dicts) != 1 {
		t.Fatalf("grow takes %v, want one dictionary", grow.Dicts)
	}
	refs := varsNamed(lets[0].Body, "grow")
	if len(refs) != 1 || len(refs[0].Dicts) != 1 || !refs[0].Dicts[0].Decimal {
		t.Errorf("grow at Decimal should pass the Decimal dictionary, got %+v", refs)
	}
}

// List.sum's empty-list answer is the member's zero, so inside a definition
// polymorphic over `number` it is handed that definition's dictionary, like
// any reference to a definition that takes one.
func TestNumDictListSumTakesTheEnclosingDictionary(t *testing.T) {
	decls, _ := numDictDecls(t)
	total := decls["total"]
	if len(total.Dicts) != 1 {
		t.Fatalf("total takes %v, want one dictionary", total.Dicts)
	}
	refs := collect[*ast.EQualified](total.Body)
	if len(refs) != 1 || refs[0].Name != "sum" {
		t.Fatalf("expected the one List.sum reference in total")
	}
	if refs[0].Impl != stdnames.ListSumWithDict || len(refs[0].Dicts) != 1 || refs[0].Dicts[0].Param != total.Dicts[0] {
		t.Errorf("List.sum in total: Impl %q, Dicts %+v; want %s with total's %q",
			refs[0].Impl, refs[0].Dicts, stdnames.ListSumWithDict, total.Dicts[0])
	}
}

// What a reference reads is decided by what it is bound to, never by its
// name: a program's own `listSum` is its own, at any member.
func TestNumDictUsersOwnListSumIsNeverTheBuiltin(t *testing.T) {
	decls, _ := checkedDecls(t, `module M exposing (..)

listSum : List Decimal -> Decimal
listSum xs =
    List.foldl (\x acc -> x + acc) 100.0 xs


t : Decimal
t =
    listSum [ 0.5 ]
`)
	for _, ref := range varsNamed(decls["t"].Body, "listSum") {
		if ref.Impl != "" || ref.Dicts != nil {
			t.Errorf("listSum at Decimal reads %q with %+v, want the program's own definition", ref.Impl, ref.Dicts)
		}
	}

	decls, _ = checkedDecls(t, `module M exposing (..)

listSum : List number -> number
listSum xs =
    List.foldl (\x acc -> x + acc) 100 xs


wrap : List number -> number
wrap xs =
    listSum xs


atDecimal : Decimal
atDecimal =
    listSum [ 0.5 ]
`)
	for _, name := range []string{"wrap", "atDecimal"} {
		for _, ref := range varsNamed(decls[name].Body, "listSum") {
			if ref.Impl != ast.PolyName("listSum") || len(ref.Dicts) != 1 {
				t.Errorf("listSum in %s reads %q with %+v, want the program's own polymorphic form", name, ref.Impl, ref.Dicts)
			}
		}
	}
}
