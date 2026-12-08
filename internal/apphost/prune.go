package apphost

import (
	"mar/internal/ast"
	"mar/internal/typecheck"
)

// The client gets the declarations its pages actually use, and not the module
// they happen to live next to.
//
// Reachability used to be per-module: if a page imported a module, the whole
// module shipped. That is how a schema written the way the examples write it:
//
//	module Backend.Notes exposing (Note, notes)
//	notes = Entity.define { name = "notes", columns = { ... } }
//
//: ended up in the browser in full, table name and columns and constraints,
// because the page imported that module for the `Note` TYPE ALIAS. The alias
// erases; the `notes` value shipped anyway, and `Entity.define` then had to
// evaluate client-side, which is the only reason the JS runtime carries stubs
// for `Entity.*` at all. Forgetting one of those stubs is what made
// `Entity.enum` typecheck and then die in the browser with "unbound name".
//
// The same walk removes service implementations. A page references a service
// CONTRACT (`Service.declare`, which carries the verb and path it fetches);
// the implementation, and every `Repo` call inside it, is reachable only from
// the backend's service list. Pruning to what pages use leaves the handlers on
// the server where they belong.
//
// Over-approximating is safe here and under-approximating is not: a dropped
// declaration is an "unbound name" at runtime. So a bare name that could
// resolve to more than one module keeps all the candidates.

// pruneToPageReachable returns mods with each module's value declarations
// narrowed to those reachable from roots. Type declarations stay: they cost
// nothing at runtime and constructors are reachable through patterns, which
// this walk does not track.
func pruneToPageReachable(mods []*ast.Module, roots []ast.Expr) []*ast.Module {
	idx := newDeclIndex(mods)
	for _, r := range roots {
		if q, ok := r.(*ast.EQualified); ok {
			idx.reach(joinModuleName(q.Module), q.Name)
		}
	}

	out := make([]*ast.Module, 0, len(mods))
	for _, m := range mods {
		name := joinModuleName(m.Name)
		kept := make([]ast.Decl, 0, len(m.Decls))
		for _, d := range m.Decls {
			vd, isValue := d.(*ast.ValueDecl)
			if !isValue || idx.reached[declKey{name, vd.Name}] {
				kept = append(kept, d)
			}
		}
		// A module reduced to nothing but type declarations still has to be
		// present: its constructors are registered from those declarations.
		pruned := *m
		pruned.Decls = kept
		out = append(out, &pruned)
	}
	return out
}

type declKey struct {
	module string
	name   string
}

type declIndex struct {
	byKey   map[declKey]*ast.ValueDecl
	inMod   map[string]*ast.Module
	reached map[declKey]bool
}

func newDeclIndex(mods []*ast.Module) *declIndex {
	idx := &declIndex{
		byKey:   map[declKey]*ast.ValueDecl{},
		inMod:   map[string]*ast.Module{},
		reached: map[declKey]bool{},
	}
	for _, m := range mods {
		name := joinModuleName(m.Name)
		idx.inMod[name] = m
		for _, d := range m.Decls {
			if vd, ok := d.(*ast.ValueDecl); ok {
				idx.byKey[declKey{name, vd.Name}] = vd
			}
		}
	}
	return idx
}

// reach marks one declaration and everything it refers to.
func (idx *declIndex) reach(module, name string) {
	key := declKey{module, name}
	if idx.reached[key] {
		return
	}
	vd, ok := idx.byKey[key]
	if !ok {
		return // builtin, stdlib, or a name from a module we were not given
	}
	idx.reached[key] = true
	bound := locals{}
	bound.with(patternsBinding(vd.Params), func() { idx.walk(module, vd.Body, bound) })
}

// candidates resolves a bare name as written inside module `from`: the
// module's own declaration, plus any import that could have exposed it. All of
// them are marked, because picking wrong would drop a declaration the client
// needs and turn a build into a runtime "unbound name".
func (idx *declIndex) candidates(from, name string) []string {
	var out []string
	if _, ok := idx.byKey[declKey{from, name}]; ok {
		out = append(out, from)
	}
	mod, ok := idx.inMod[from]
	if !ok {
		return out
	}
	for _, imp := range mod.Imports {
		impName := joinModuleName(imp.Module)
		if _, exists := idx.byKey[declKey{impName, name}]; !exists {
			continue
		}
		if imp.Exposing.All {
			out = append(out, impName)
			continue
		}
		for _, item := range imp.Exposing.Items {
			if item.Name == name {
				out = append(out, impName)
				break
			}
		}
	}
	return out
}

// walk marks the declarations e refers to. A name bound around it (a
// parameter, a lambda's, a `let`'s or a case branch's) is a local and refers
// to no declaration, whatever top-level value shares its name: a page's
// `Got (Ok questions) -> ...` must not ship a server-only `questions`.
//
// The scopes are the type checker's (walkScoped in internal/typecheck): a
// `let` binding sees the bindings before it and not itself, and the body sees
// them all. Where a runtime binds more than that, the walk only keeps more.
func (idx *declIndex) walk(from string, e ast.Expr, bound locals) {
	switch x := e.(type) {
	case nil:
		return
	case *ast.EVar:
		if bound[x.Name] > 0 {
			return
		}
		for _, m := range idx.candidates(from, x.Name) {
			idx.reach(m, x.Name)
		}
		return
	case *ast.EQualified:
		// The checker has already replaced an import alias with the module it
		// stands for, so the qualifier is a module name. An unknown module
		// here simply finds nothing.
		idx.reach(joinModuleName(x.Module), x.Name)
		return
	case *ast.ELambda:
		bound.with(patternsBinding(x.Params), func() { idx.walk(from, x.Body, bound) })
		return
	case *ast.ELet:
		var names []string
		for _, b := range x.Bindings {
			bound.with(names, func() { idx.walk(from, b.Body, bound) })
			names = ast.PatternNames(b.Pattern, names)
		}
		bound.with(names, func() { idx.walk(from, x.Body, bound) })
		return
	case *ast.ECase:
		idx.walk(from, x.Subject, bound)
		for _, b := range x.Branches {
			bound.with(ast.PatternNames(b.Pattern, nil), func() { idx.walk(from, b.Body, bound) })
		}
		return
	}
	// Every other kind binds nothing and reaches a declaration only through
	// its children, if it has any (literals, EUnit, ECtor and EFieldAccessor
	// have none).
	ast.EachChild(e, func(child ast.Expr) { idx.walk(from, child, bound) })
}

// locals counts, for each name, the binders around the current node that
// introduce it.
type locals map[string]int

func (l locals) with(names []string, f func()) {
	for _, n := range names {
		l[n]++
	}
	f()
	for _, n := range names {
		if l[n]--; l[n] == 0 {
			delete(l, n)
		}
	}
}

func patternsBinding(ps []ast.Pattern) []string {
	var out []string
	for _, p := range ps {
		out = ast.PatternNames(p, out)
	}
	return out
}

// backendOnlyLeak reports a declaration that survived pruning and still calls
// a builtin that exists only on the server.
//
// This is the backstop that makes the client stubs redundant rather than
// load-bearing. Before pruning, `Entity.*` and `Repo.*` reached the browser
// routinely and the JS runtime defused them one name at a time; the name
// nobody remembered, `Entity.enum`, was a crash in production. After
// pruning, a server-only builtin in client-reachable code means the author
// actually wrote one there, which is a mistake worth a compile error naming
// the file rather than a stub that quietly does nothing.
type backendOnlyLeak struct {
	Module  string
	Decl    string
	Builtin string
	Pos     ast.Pos
}

func findBackendOnlyLeaks(mods []*ast.Module) []backendOnlyLeak {
	var out []backendOnlyLeak
	for _, m := range mods {
		name := joinModuleName(m.Name)
		for _, d := range m.Decls {
			vd, ok := d.(*ast.ValueDecl)
			if !ok {
				continue
			}
			out = append(out, scanBackendOnly(name, vd.Name, vd.Body)...)
		}
	}
	return out
}

func scanBackendOnly(module, decl string, e ast.Expr) []backendOnlyLeak {
	var found []backendOnlyLeak
	var walk func(ast.Expr)
	walk = func(e ast.Expr) {
		if e == nil {
			return
		}
		if x, ok := e.(*ast.EQualified); ok {
			qualified := joinModuleName(x.Module) + "." + x.Name
			if typecheck.IsBackendOnlyBuiltin(qualified) {
				found = append(found, backendOnlyLeak{module, decl, qualified, x.Pos})
			}
		}
		ast.EachChild(e, walk)
	}
	walk(e)
	return found
}
