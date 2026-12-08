package typecheck

import (
	"strings"

	"mar/internal/ast"
)

// A store is an App.shared def, and the def is a top-level definition of its
// own (ADR 0026): it is evaluated once, so every page that reads the store and
// every page that writes to it holds the same def, and each client keeps one
// store for it from the first screen for as long as the app runs.
//
// `App.shared` anywhere else type-checks just as well and means something no
// client can keep: inside a function, or a Page.withShared builder, it builds a
// new def every time it runs, so each run would be a store of its own, made
// after the app's stores were, with no init Cmd and no subscriptions the app
// knows to run. So it is refused here: `App.shared` is the whole body of a
// top-level definition with no parameters, and appears nowhere else.
func checkSharedDefs(mod *ast.Module) error {
	local := map[string]bool{}
	for _, d := range mod.Decls {
		if v, ok := d.(*ast.ValueDecl); ok {
			local[v.Name] = true
		}
	}
	// Whether `shared` is App's when written bare. Written qualified it is
	// always `App.shared`: an import alias of App has already been replaced
	// with App by the time this runs (import_alias.go).
	bare := false
	for _, imp := range mod.Imports {
		if strings.Join(imp.Module, ".") != "App" {
			continue
		}
		if imp.Exposing.All {
			bare = true
		}
		for _, item := range imp.Exposing.Items {
			if item.Name == "shared" {
				bare = true
			}
		}
	}
	isShared := func(e ast.Expr, bound scope) bool {
		switch n := e.(type) {
		case *ast.EQualified:
			return n.Name == "shared" && strings.Join(n.Module, ".") == "App"
		case *ast.EVar:
			// A parameter, a local binding or a definition of this module
			// named `shared` is not App's.
			return n.Name == "shared" && bare && bound[n.Name] == 0 && !local[n.Name]
		}
		return false
	}

	for _, d := range mod.Decls {
		v, ok := d.(*ast.ValueDecl)
		if !ok {
			continue
		}
		// The one place it belongs: applied to its record, as the whole body
		// of a definition with no parameters. The record itself is walked
		// like any other expression.
		body := v.Body
		if len(v.Params) == 0 {
			if arg, ok := sharedApplied(body, func(e ast.Expr) bool { return isShared(e, scope{}) }); ok {
				body = arg
			}
		}
		var err error
		walkScoped(body, scopeOf(v.Params), func(x ast.Expr, bound scope) {
			if err == nil && isShared(x, bound) {
				err = sharedDefError(x, v)
			}
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// sharedApplied is the argument App.shared is applied to, when e is that
// application: `App.shared r`, `App.shared <| r` or `r |> App.shared`.
func sharedApplied(e ast.Expr, isShared func(ast.Expr) bool) (ast.Expr, bool) {
	switch n := e.(type) {
	case *ast.EApp:
		if isShared(n.Fn) {
			return n.Arg, true
		}
	case *ast.EBinop:
		if n.Op == "<|" && isShared(n.Left) {
			return n.Right, true
		}
		if n.Op == "|>" && isShared(n.Right) {
			return n.Left, true
		}
	}
	return nil, false
}

func sharedDefError(at ast.Expr, in *ast.ValueDecl) *InferError {
	where := "inside the definition of `" + in.Name + "`"
	if len(in.Params) > 0 {
		where = "inside the function `" + in.Name + "`"
	}
	return errorfExpr(at,
		"`App.shared` makes a store, and a store is a top-level definition of its own.\n"+
			"  Here it is %s, where it would make a new store every time it runs,\n"+
			"  and none of them would be the store the rest of the app holds.\n"+
			"  Give it a definition of its own and use that name here:\n\n"+
			"      cart : App.Shared Cart CartMsg\n"+
			"      cart =\n"+
			"          App.shared { init = ..., update = ..., subscriptions = ... }",
		where)
}
