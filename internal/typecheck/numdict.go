package typecheck

import (
	"sort"
	"strconv"

	"mar/internal/ast"
)

// Carrying a `number` instantiation to the runtime (ADR 0045).
//
// An integer literal is `number` (ADR 0013), and the runtimes need to know
// which member it is: VInt 2 and the Decimal 2 are different values. When the
// context fixes the type, elaborate marks the literal. When it does not,
// because the literal sits in a definition that is itself polymorphic over
// `number`, the answer is different at every use of that definition:
//
//	double : number -> number
//	double x = x * 2
//
// `double 3` needs an Int 2 and `double 1.5` a Decimal 2. So the definition
// takes the answer as a hidden argument, one per such variable: a
// dictionary, which at run time is the function that turns an integer into
// the member (the identity for Int, Decimal.fromInt for Decimal). The literal
// applies it; every reference to the definition passes it, either as a
// constant, where the checker resolved the type at that reference, or by
// handing on a dictionary of its own, where the reference sits in another
// polymorphic definition.
//
// Which definitions take one is a fixpoint: a literal makes the definition
// that is polymorphic over its variable need a dictionary, and a reference
// that has to pass a variable along makes the definition around the
// reference need one too. A top-level definition takes every dictionary it
// needs, because its uses can be in any module. A `let` binding's uses are
// all in front of the checker, so it takes one only when a use puts the
// variable at Decimal, or hands on a dictionary of the definition around it;
// used at Int throughout, it is exactly what it would be without dictionaries.
//
// A top-level definition stays bound at Int under its own name (see
// ast.ValueDecl.Dicts), so a reference whose dictionaries are all Int reads
// that and passes nothing; only the others call the polymorphic form.
//
// Everything is written onto the tree (ast.EInt.Dict, ast.EVar.Dicts and
// Impl, ast.EQualified.Dicts and Impl, ast.ValueDecl.Dicts,
// ast.LetBinding.Dicts), and the schemes a module exports carry TForall.Dicts
// and TForall.Poly so that importing modules pass them. List.sum and
// List.product are builtins whose schemes carry the same two fields: an
// empty list has no element to show the member, so they take the dictionary
// too, and a reference to them is handled like any other.

// dictParamName is the name of the hidden parameter that carries the
// dictionary for variable id. `$` cannot begin a Mar identifier, so no name a
// program writes can capture it or be captured by it.
func dictParamName(id int) string {
	return "$number" + strconv.Itoa(id)
}

type dictElab struct {
	s      *Subst
	typeOf func(ast.Expr) Type

	// schemeOwner maps a variable a scheme in the environment quantifies to
	// the binder that scheme belongs to: a let binding, or a top-level
	// declaration with an annotation.
	schemeOwner map[int]any
	// placeholder maps the variable an unannotated top-level declaration is
	// known by inside its own module to that declaration.
	placeholder map[int]*ast.ValueDecl

	// The variables each binder is polymorphic over, as they stand in the
	// final substitution. An annotation's variable can have been unified with
	// another variable since the annotation was read; what it resolves to is
	// what a literal's type resolves to, so that is what is compared.
	annotated map[*ast.ValueDecl]map[int]bool
	free      map[*ast.ValueDecl]map[int]bool
	lets      map[*ast.LetBinding]map[int]bool
	// origOf maps an annotated declaration's resolved variable back to the
	// one its scheme quantifies, which is what a reference's instantiation
	// is keyed by.
	origOf map[*ast.ValueDecl]map[int]int

	// need is the set of variables each binder's body needs a dictionary
	// for, and demand, for a `let` binding, the ones some use of it puts at
	// a member other than Int. What a binder takes is in takes.
	need    map[any]map[int]bool
	demand  map[*ast.LetBinding]map[int]bool
	changed bool
}

func newDictElab(s *Subst, typeOf func(ast.Expr) Type) *dictElab {
	e := &dictElab{
		s:           s,
		typeOf:      typeOf,
		schemeOwner: map[int]any{},
		placeholder: map[int]*ast.ValueDecl{},
		annotated:   map[*ast.ValueDecl]map[int]bool{},
		free:        map[*ast.ValueDecl]map[int]bool{},
		lets:        map[*ast.LetBinding]map[int]bool{},
		origOf:      map[*ast.ValueDecl]map[int]int{},
		need:        map[any]map[int]bool{},
		demand:      map[*ast.LetBinding]map[int]bool{},
	}
	for b, vars := range s.lets {
		set := make(map[int]bool, len(vars))
		for _, v := range vars {
			set[v] = true
			e.schemeOwner[v] = b
		}
		e.lets[b] = set
	}
	return e
}

// addAnnotated registers an annotated top-level declaration and the
// variables its annotation quantifies.
func (e *dictElab) addAnnotated(d *ast.ValueDecl, vars []int) {
	set := make(map[int]bool, len(vars))
	orig := make(map[int]int, len(vars))
	for _, id := range vars {
		e.schemeOwner[id] = d
		if rv, ok := e.s.Apply(TVar{ID: id}).(TVar); ok {
			set[rv.ID] = true
			orig[rv.ID] = id
		}
	}
	e.annotated[d] = set
	e.origOf[d] = orig
}

// addUnannotated registers an unannotated top-level declaration by the
// placeholder variable it was pre-bound to.
func (e *dictElab) addUnannotated(d *ast.ValueDecl, placeholder int) {
	e.placeholder[placeholder] = d
	e.free[d] = e.s.FreeVars(TVar{ID: placeholder})
}

// owns reports whether variable v varies with each use of binder b, which
// makes b the one to take its dictionary.
func (e *dictElab) owns(b any, v int) bool {
	switch b := b.(type) {
	case *ast.LetBinding:
		return e.lets[b][v]
	case *ast.ValueDecl:
		if vars, ok := e.annotated[b]; ok {
			return vars[v]
		}
		return e.free[b][v]
	}
	return false
}

// takes is the set of variables binder b takes a dictionary for: all it
// needs for a top-level definition, and for a `let` binding the ones that
// are also in demand.
func (e *dictElab) takes(b any) map[int]bool {
	let, ok := b.(*ast.LetBinding)
	if !ok {
		return e.need[b]
	}
	out := map[int]bool{}
	for v := range e.need[let] {
		if e.demand[let][v] {
			out[v] = true
		}
	}
	return out
}

// add puts v in set[b], and records that the fixpoint has moved when it was
// not there already.
func add[K comparable](e *dictElab, set map[K]map[int]bool, b K, v int) {
	vars := set[b]
	if vars == nil {
		vars = map[int]bool{}
		set[b] = vars
	}
	if !vars[v] {
		vars[v] = true
		e.changed = true
	}
}

// resolve finds the dictionary for variable v at a point inside the binders
// on stack: the parameter of the innermost one that owns v, when that one
// takes it. A `let` binding that owns v without taking it is used at Int
// throughout, and a variable no enclosing binder owns is one nothing outside
// can choose and nothing inside can tell apart: both are an Int.
func (e *dictElab) resolve(v int, stack []any) ast.NumDict {
	for i := len(stack) - 1; i >= 0; i-- {
		b := stack[i]
		if !e.owns(b, v) {
			continue
		}
		add(e, e.need, b, v)
		if e.takes(b)[v] {
			return ast.NumDict{Param: dictParamName(v)}
		}
		return ast.NumDict{}
	}
	return ast.NumDict{}
}

// dictFor is the dictionary for a `number` type as it stands at one point of
// the program.
func (e *dictElab) dictFor(t Type, stack []any) ast.NumDict {
	if v, ok := t.(TVar); ok {
		return e.resolve(v.ID, stack)
	}
	return ast.NumDict{Decimal: isDecimalType(t)}
}

// argsFor is what a reference passes to the hidden parameters of the
// definition it names, and the name to read instead of its own when that is
// the definition's polymorphic form. Both are empty when there is nothing to
// pass, which includes a top-level definition used at Int throughout. A
// reference to a `let` binding is also where the binding's demand comes
// from: what it passes for each variable the binding needs.
func (e *dictElab) argsFor(ref ast.Expr, stack []any) ([]ast.NumDict, string) {
	use, ok := e.s.refs[ref]
	if !ok {
		return nil, ""
	}
	var vars []int
	var takes map[int]bool
	var at func(int) Type
	var let *ast.LetBinding
	poly := ""
	switch raw := use.raw.(type) {
	case TVar:
		d, ok := e.placeholder[raw.ID]
		if !ok {
			return nil, ""
		}
		// Inside its own module an unannotated definition is one type, not
		// a scheme: its variables are the same ones here.
		vars, takes = sortedVars(e.need[d]), e.need[d]
		at = func(v int) Type { return e.s.Apply(TVar{ID: v}) }
		poly = ast.PolyName(d.Name)
	case TForall:
		if len(raw.Vars) == 0 {
			return nil, ""
		}
		switch b := e.schemeOwner[raw.Vars[0]].(type) {
		case *ast.LetBinding:
			let = b
			vars = sortedVars(e.need[b])
			at = func(v int) Type { return e.s.Apply(use.mapping[v]) }
		case *ast.ValueDecl:
			vars, takes = sortedVars(e.need[b]), e.need[b]
			orig := e.origOf[b]
			at = func(v int) Type { return e.s.Apply(use.mapping[orig[v]]) }
			poly = ast.PolyName(b.Name)
		default:
			// Imported, or a builtin such as List.sum: the scheme says what
			// it takes.
			vars = raw.Dicts
			takes = make(map[int]bool, len(vars))
			for _, v := range vars {
				takes[v] = true
			}
			at = func(v int) Type { return e.s.Apply(use.mapping[v]) }
			poly = raw.Poly
		}
	default:
		return nil, ""
	}
	if len(vars) == 0 {
		return nil, ""
	}
	dicts := make([]ast.NumDict, len(vars))
	for i, v := range vars {
		dicts[i] = e.dictFor(at(v), stack)
		if let != nil && (dicts[i].Param != "" || dicts[i].Decimal) {
			add(e, e.demand, let, v)
		}
	}
	if let != nil {
		takes = e.takes(let)
	}
	var out []ast.NumDict
	allInt := true
	for i, v := range vars {
		if !takes[v] {
			continue
		}
		out = append(out, dicts[i])
		if dicts[i].Param != "" || dicts[i].Decimal {
			allInt = false
		}
	}
	if len(out) == 0 || (allInt && poly != "") {
		return nil, ""
	}
	return out, poly
}

// walk writes the dictionaries into one body, and records which binders on
// the way take one. Repeated until nothing changes; the last run's writes are
// the final ones.
func (e *dictElab) walk(x ast.Expr, stack []any) {
	switch n := x.(type) {
	case *ast.EInt:
		n.Dict = ""
		if v, ok := e.typeOf(n).(TVar); ok {
			n.Dict = e.resolve(v.ID, stack).Param
		}
		return
	case *ast.EVar:
		dicts, poly := e.argsFor(n, stack)
		n.Dicts = dicts
		if poly != "" {
			n.Impl = poly
		}
		return
	case *ast.EQualified:
		dicts, poly := e.argsFor(n, stack)
		n.Dicts = dicts
		if poly != "" {
			n.Impl = poly
		}
		return
	case *ast.ELet:
		for i := range n.Bindings {
			b := &n.Bindings[i]
			if _, generalized := e.lets[b]; generalized {
				b.Dicts = dictParamNames(e.takes(b))
				e.walk(b.Body, append(stack[:len(stack):len(stack)], b))
			} else {
				b.Dicts = nil
				e.walk(b.Body, stack)
			}
		}
		e.walk(n.Body, stack)
		return
	}
	ast.EachChild(x, func(c ast.Expr) { e.walk(c, stack) })
}

// run iterates walk over the roots to the fixpoint.
func (e *dictElab) run(decls []*ast.ValueDecl, exprs []ast.Expr) {
	for {
		e.changed = false
		for _, d := range decls {
			d.Dicts = dictParamNames(e.takes(d))
			e.walk(d.Body, []any{d})
		}
		for _, x := range exprs {
			e.walk(x, nil)
		}
		if !e.changed {
			return
		}
	}
}

func sortedVars(set map[int]bool) []int {
	if len(set) == 0 {
		return nil
	}
	out := make([]int, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	sort.Ints(out)
	return out
}

func dictParamNames(set map[int]bool) []string {
	vars := sortedVars(set)
	if vars == nil {
		return nil
	}
	out := make([]string, len(vars))
	for i, v := range vars {
		out[i] = dictParamName(v)
	}
	return out
}

// elaborateModuleDicts runs the pass over a checked module. annotationVars
// are the variables each annotated declaration's annotation quantifies, and
// placeholders the variable each unannotated one was pre-bound to. The
// schemes in valueTypes, which quantify the resolved variables, gain the
// Dicts their definitions take and the qualified name of the polymorphic
// form.
func elaborateModuleDicts(mod *ast.Module, s *Subst, exprTypes map[ast.Expr]Type,
	annotationVars map[string][]int, placeholders map[string]int, valueTypes map[string]Type) {
	e := newDictElab(s, func(x ast.Expr) Type { return exprTypes[x] })
	var decls []*ast.ValueDecl
	for _, d := range mod.Decls {
		v, ok := d.(*ast.ValueDecl)
		if !ok {
			continue
		}
		decls = append(decls, v)
		if vars, ok := annotationVars[v.Name]; ok {
			e.addAnnotated(v, vars)
		} else if id, ok := placeholders[v.Name]; ok {
			e.addUnannotated(v, id)
		}
	}
	e.run(decls, nil)
	for _, v := range decls {
		f, ok := valueTypes[v.Name].(TForall)
		if !ok {
			continue
		}
		f.Dicts = sortedVars(e.takes(v))
		f.Poly = ""
		if len(f.Dicts) > 0 {
			f.Poly = joinName(mod.Name, ast.PolyName(v.Name))
		}
		valueTypes[v.Name] = f
	}
}

// ElaborateExpr elaborates one expression checked on its own, as the REPL
// checks a line: elaborate's per-node decisions, plus the dictionaries of
// any `let` inside it, its record-alias constructors written as the lambdas
// that build the records, and its `<-` bindings written as Task.andThen. It
// returns the expression to evaluate, which is not e when e itself is a
// constructor reference or a `let` that starts with a `<-`. s must have had
// expression tracking on while e was inferred.
func ElaborateExpr(e ast.Expr, s *Subst, tags CtorLookup) ast.Expr {
	exprTypes := s.ExtractExprTypes()
	elaborate(exprTypes, tags, exprWireSites(e, s, exprTypes))
	newDictElab(s, func(x ast.Expr) Type { return exprTypes[x] }).run(nil, []ast.Expr{e})
	return desugarTaskBinds(desugarRecordCtors(e, exprTypes))
}
