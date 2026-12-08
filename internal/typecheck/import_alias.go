package typecheck

import (
	"strings"

	"mar/internal/ast"
)

// resolveImportAliases rewrites every qualifier in mod that names an import
// alias to the module that has the name: after `import A as B`, the node
// written `B.k` becomes `A.k`. So an alias reaches exactly what the module's
// own name reaches, values, constructors (in expressions and patterns) and
// types alike, and everything after this pass, the rest of the checker, the
// project-wide lints and the three runtimes, sees only real module names.
//
// The rule is Elm's. One qualifier can stand for several modules: two imports
// may share an alias, and an alias may also be the name of a module of its
// own (a builtin module is always reachable by its name). Each reference goes
// to the one of them that has the name. When more than one has it, the
// reference is ambiguous and refused. When none has it, it is left as written,
// so the error about it names what the author wrote.
//
// It runs once the imports are registered, since that is what says which
// names each module has, and before anything reads a qualifier.
func resolveImportAliases(mod *ast.Module, valueEnv *TypeEnv, tEnv *typeNameEnv) error {
	r := aliasResolver{
		modules: map[string][]string{},
		hasValue: func(full string) bool {
			_, ok := valueEnv.Lookup(full)
			return ok
		},
		hasType: func(full string) bool {
			return qualifiedBuiltinTypes[full] || tEnv.known(full)
		},
	}
	for _, imp := range mod.Imports {
		if imp.Alias == "" {
			continue
		}
		name := strings.Join(imp.Module, ".")
		if !contains(r.modules[imp.Alias], name) {
			r.modules[imp.Alias] = append(r.modules[imp.Alias], name)
		}
	}
	if len(r.modules) == 0 {
		return nil
	}
	for _, d := range mod.Decls {
		switch n := d.(type) {
		case *ast.ValueDecl:
			for _, p := range n.Params {
				r.pattern(p)
			}
			r.expr(n.Body)
		case *ast.AnnotationDecl:
			r.typeExpr(n.Type)
		case *ast.PortDecl:
			r.typeExpr(n.Type)
		case *ast.TypeAliasDecl:
			r.typeExpr(n.Body)
		case *ast.CustomTypeDecl:
			for _, c := range n.Constructors {
				for _, a := range c.Args {
					r.typeExpr(a)
				}
			}
		}
		if r.err != nil {
			return r.err
		}
	}
	return nil
}

type aliasResolver struct {
	// modules maps each alias to the modules imported under it.
	modules  map[string][]string
	hasValue func(full string) bool
	hasType  func(full string) bool
	// err is the first ambiguity found. The walk stops adding to it there.
	err error
}

// resolve returns the module the qualified name `module.name` refers to.
func (r *aliasResolver) resolve(module ast.ModuleName, name string, pos ast.Pos, has func(string) bool) ast.ModuleName {
	if r.err != nil || len(module) != 1 {
		return module
	}
	written := module[0]
	aliased, ok := r.modules[written]
	if !ok {
		return module
	}
	var found []string
	for _, m := range aliased {
		if has(m + "." + name) {
			found = append(found, m)
		}
	}
	if !contains(found, written) && has(written+"."+name) {
		found = append(found, written)
	}
	switch len(found) {
	case 0:
		return module
	case 1:
		return ast.ModuleName(strings.Split(found[0], "."))
	}
	candidates := make([]string, len(found))
	for i, m := range found {
		candidates[i] = m + "." + name
	}
	r.err = errorf(pos, "`%s.%s` is ambiguous here: it could be %s.\n"+
		"  Give the imports different aliases, or write the module's own name",
		written, name, humanList(candidates))
	return module
}

func (r *aliasResolver) expr(e ast.Expr) {
	switch n := e.(type) {
	case nil:
		return
	case *ast.EQualified:
		n.Module = r.resolve(n.Module, n.Name, n.Pos, r.hasValue)
	case *ast.ECtor:
		n.Module = r.resolve(n.Module, n.Name, n.Pos, r.hasValue)
	case *ast.ELambda:
		for _, p := range n.Params {
			r.pattern(p)
		}
	case *ast.ECase:
		for _, b := range n.Branches {
			r.pattern(b.Pattern)
		}
	case *ast.ELet:
		for _, b := range n.Bindings {
			r.pattern(b.Pattern)
			r.typeExpr(b.Annotation)
		}
	}
	ast.EachChild(e, r.expr)
}

func (r *aliasResolver) pattern(p ast.Pattern) {
	switch n := p.(type) {
	case *ast.PCtor:
		n.Module = r.resolve(n.Module, n.Name, n.Pos, r.hasValue)
		for _, a := range n.Args {
			r.pattern(a)
		}
	case *ast.PTuple:
		for _, m := range n.Members {
			r.pattern(m)
		}
	case *ast.PList:
		for _, el := range n.Elements {
			r.pattern(el)
		}
	case *ast.PCons:
		r.pattern(n.Head)
		r.pattern(n.Tail)
	}
}

func (r *aliasResolver) typeExpr(t ast.TypeExpr) {
	switch n := t.(type) {
	case *ast.TypeCon:
		n.Module = r.resolve(n.Module, n.Name, n.Pos, r.hasType)
		for _, a := range n.Args {
			r.typeExpr(a)
		}
	case *ast.TypeArrow:
		r.typeExpr(n.From)
		r.typeExpr(n.To)
	case *ast.TypeRecord:
		for _, f := range n.Fields {
			r.typeExpr(f.Type)
		}
	case *ast.TypeTuple:
		for _, m := range n.Members {
			r.typeExpr(m)
		}
	}
}
