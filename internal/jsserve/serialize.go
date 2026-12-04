// Package jsserve hosts the browser-side runtime: an embedded JS interpreter
// for Mar plus an HTTP handler that serves the page, the runtime, and the
// program AST as JSON.
package jsserve

import (
	"fmt"
	"strings"

	"mar/internal/ast"
)

// SerializeModule turns a checked module into the wire form the JS and Swift
// runtimes read. It panics on an unelaborated tree rather than shipping one:
// this is a build-time path with no error channel to a user, and a silently
// unelaborated bundle would put the disagreement in the browser, the hardest
// place to trace it back from.
func SerializeModule(m *ast.Module) map[string]any {
	if m != nil && !m.IsElaborated() {
		panic("serialize module " + strings.Join(m.Name, ".") +
			": the typechecker has not elaborated this tree")
	}
	decls := make([]any, 0, len(m.Decls))
	for _, d := range m.Decls {
		if s := serializeDecl(d); s != nil {
			decls = append(decls, s)
		}
	}
	// Imports' Exposing lists are needed at JS-runtime load time so
	// `import View exposing (column)` actually binds `column` in the
	// runtime env (not just at the type level).
	imports := make([]any, 0, len(m.Imports))
	for _, imp := range m.Imports {
		items := make([]any, 0, len(imp.Exposing.Items))
		for _, it := range imp.Exposing.Items {
			items = append(items, map[string]any{
				"name": it.Name,
				"open": it.Open,
			})
		}
		imports = append(imports, map[string]any{
			"module":   []string(imp.Module),
			"exposing": items,
			"all":      imp.Exposing.All,
		})
	}
	return map[string]any{
		"name":    m.Name,
		"decls":   decls,
		"imports": imports,
	}
}

func serializeDecl(d ast.Decl) any {
	switch n := d.(type) {
	case *ast.ValueDecl:
		return map[string]any{
			"kind":   "ValueDecl",
			"name":   n.Name,
			"params": serializePatterns(n.Params),
			"body":   serializeExpr(n.Body),
		}
	case *ast.CustomTypeDecl:
		ctors := make([]any, len(n.Constructors))
		for i, c := range n.Constructors {
			ctors[i] = map[string]any{
				"name":     c.Name,
				"argCount": len(c.Args),
			}
		}
		return map[string]any{
			"kind":         "CustomTypeDecl",
			"name":         n.Name,
			"constructors": ctors,
		}
	case *ast.TypeAliasDecl, *ast.AnnotationDecl, *ast.PortDecl:
		// Browser runtime doesn't need types; skip.
		return nil
	}
	return nil
}

// withImpl attaches the implementation the typechecker chose for a reference,
// and omits the key entirely when it had nothing to say, which is all but a
// handful of nodes, so the wire stays the size it was.
func withImpl(m map[string]any, impl string) map[string]any {
	if impl != "" {
		m["impl"] = impl
	}
	return m
}

// serializeWireShape carries the call site's expected shape to the two
// runtimes that read this tree. Nested, and omitted entirely when the checker
// had nothing to assert — which is every node but a JSON.decode whose result
// type somebody pinned — so the wire stays the size it was.
//
// Keys are absent rather than empty: a runtime that has not learned to read
// this yet sees an ordinary EQualified and behaves exactly as it did before,
// which is what keeps an older bundle from becoming a new outage.
func serializeWireShape(s ast.WireShape) map[string]any {
	m := map[string]any{"kind": string(s.Kind)}
	if s.Name != "" {
		// Carried for both Ctor and Ref: the first opens a cycle, the
		// second points back at it.
		m["name"] = s.Name
	}
	if s.Elem != nil {
		m["elem"] = serializeWireShape(*s.Elem)
	}
	if s.Open {
		m["open"] = true
	}
	if len(s.Fields) > 0 {
		fields := make([]any, 0, len(s.Fields))
		for _, f := range s.Fields {
			fields = append(fields, map[string]any{
				"name":  f.Name,
				"shape": serializeWireShape(f.Shape),
			})
		}
		m["fields"] = fields
	}
	if len(s.Members) > 0 {
		members := make([]any, 0, len(s.Members))
		for _, mem := range s.Members {
			members = append(members, serializeWireShape(mem))
		}
		m["members"] = members
	}
	if len(s.Tags) > 0 {
		tags := make([]any, 0, len(s.Tags))
		for _, t := range s.Tags {
			tags = append(tags, t)
		}
		m["tags"] = tags
		// One entry per tag, in the same order, so a constructor's
		// arguments are checkable rather than merely its name.
		args := make([]any, 0, len(s.Args))
		for _, per := range s.Args {
			shapes := make([]any, 0, len(per))
			for _, a := range per {
				shapes = append(shapes, serializeWireShape(a))
			}
			args = append(args, shapes)
		}
		m["args"] = args
	}
	return m
}

func serializeExpr(e ast.Expr) any {
	switch n := e.(type) {
	case *ast.EInt:
		// An elaborated literal ships as the Decimal it became, so the JS
		// and Swift runtimes need no knowledge of the flag: they already
		// know how to read an EDecimal.
		if n.AsDecimal {
			return map[string]any{"kind": "EDecimal", "coef": fmt.Sprintf("%d", n.Value), "scale": 0}
		}
		return map[string]any{"kind": "EInt", "value": n.Value}
	case *ast.EDecimal:
		// Coefficient ships as a STRING: a 34-digit coefficient
		// overflows JSON number parsers (JS Number tops out at 2^53),
		// so both clients rebuild it textually (BigInt on the web, the
		// 128-bit pair on iOS).
		return map[string]any{"kind": "EDecimal", "coef": n.Coef, "scale": n.Scale}
	case *ast.EString:
		return map[string]any{"kind": "EString", "value": n.Value}
	case *ast.EChar:
		// Ship the integer scalar value: the JS runtime reconstructs a
		// VChar via VChar(value). Sending an int avoids any UTF-16
		// surrogate weirdness on the way through JSON.
		return map[string]any{"kind": "EChar", "value": int(n.Value)}
	case *ast.EUnit:
		return map[string]any{"kind": "EUnit"}
	case *ast.EVar:
		return withImpl(map[string]any{"kind": "EVar", "name": n.Name}, n.Impl)
	case *ast.ECtor:
		return map[string]any{"kind": "ECtor", "module": n.Module, "name": n.Name}
	case *ast.EQualified:
		m := withImpl(map[string]any{"kind": "EQualified", "module": n.Module, "name": n.Name}, n.Impl)
		if n.Wire != nil {
			m["wire"] = serializeWireShape(*n.Wire)
		}
		return m
	case *ast.ENegate:
		return map[string]any{"kind": "ENegate", "inner": serializeExpr(n.Inner)}
	case *ast.EApp:
		return map[string]any{
			"kind": "EApp",
			"fn":   serializeExpr(n.Fn),
			"arg":  serializeExpr(n.Arg),
		}
	case *ast.EBinop:
		return map[string]any{
			"kind":  "EBinop",
			"op":    n.Op,
			"left":  serializeExpr(n.Left),
			"right": serializeExpr(n.Right),
		}
	case *ast.ELambda:
		return map[string]any{
			"kind":   "ELambda",
			"params": serializePatterns(n.Params),
			"body":   serializeExpr(n.Body),
		}
	case *ast.EIf:
		return map[string]any{
			"kind": "EIf",
			"cond": serializeExpr(n.Cond),
			"then": serializeExpr(n.Then),
			"else": serializeExpr(n.Else),
		}
	case *ast.ELet:
		bs := make([]any, len(n.Bindings))
		for i, b := range n.Bindings {
			bs[i] = map[string]any{
				"pattern": serializePattern(b.Pattern),
				"body":    serializeExpr(b.Body),
				"isBind":  b.IsBind,
			}
		}
		return map[string]any{
			"kind":     "ELet",
			"bindings": bs,
			"body":     serializeExpr(n.Body),
		}
	case *ast.ETuple:
		mems := make([]any, len(n.Members))
		for i, m := range n.Members {
			mems[i] = serializeExpr(m)
		}
		return map[string]any{"kind": "ETuple", "members": mems}
	case *ast.EList:
		els := make([]any, len(n.Elements))
		for i, x := range n.Elements {
			els[i] = serializeExpr(x)
		}
		return map[string]any{"kind": "EList", "elements": els}
	case *ast.ERecord:
		fs := make([]any, len(n.Fields))
		for i, f := range n.Fields {
			fs[i] = map[string]any{"name": f.Name, "value": serializeExpr(f.Value)}
		}
		return map[string]any{"kind": "ERecord", "fields": fs}
	case *ast.ERecordUpdate:
		fs := make([]any, len(n.Fields))
		for i, f := range n.Fields {
			fs[i] = map[string]any{"name": f.Name, "value": serializeExpr(f.Value)}
		}
		return map[string]any{
			"kind":   "ERecordUpdate",
			"record": serializeExpr(n.Record),
			"fields": fs,
		}
	case *ast.EFieldAccess:
		return map[string]any{
			"kind":   "EFieldAccess",
			"record": serializeExpr(n.Record),
			"field":  n.Field,
		}
	case *ast.EFieldAccessor:
		return map[string]any{"kind": "EFieldAccessor", "field": n.Field}
	case *ast.ECase:
		brs := make([]any, len(n.Branches))
		for i, b := range n.Branches {
			brs[i] = map[string]any{
				"pattern": serializePattern(b.Pattern),
				"body":    serializeExpr(b.Body),
			}
		}
		return map[string]any{
			"kind":     "ECase",
			"subject":  serializeExpr(n.Subject),
			"branches": brs,
		}
	}
	return map[string]any{"kind": "Unknown", "msg": fmt.Sprintf("%T", e)}
}

func serializePattern(p ast.Pattern) any {
	switch n := p.(type) {
	case *ast.PVar:
		return map[string]any{"kind": "PVar", "name": n.Name}
	case *ast.PWildcard:
		return map[string]any{"kind": "PWildcard"}
	case *ast.PInt:
		return map[string]any{"kind": "PInt", "value": n.Value}
	case *ast.PString:
		return map[string]any{"kind": "PString", "value": n.Value}
	case *ast.PChar:
		return map[string]any{"kind": "PChar", "value": int(n.Value)}
	case *ast.PUnit:
		return map[string]any{"kind": "PUnit"}
	case *ast.PCtor:
		args := make([]any, len(n.Args))
		for i, a := range n.Args {
			args[i] = serializePattern(a)
		}
		return map[string]any{
			"kind": "PCtor", "module": n.Module, "name": n.Name, "args": args,
		}
	case *ast.PTuple:
		mems := make([]any, len(n.Members))
		for i, m := range n.Members {
			mems[i] = serializePattern(m)
		}
		return map[string]any{"kind": "PTuple", "members": mems}
	case *ast.PList:
		els := make([]any, len(n.Elements))
		for i, e := range n.Elements {
			els[i] = serializePattern(e)
		}
		return map[string]any{"kind": "PList", "elements": els}
	case *ast.PCons:
		return map[string]any{
			"kind": "PCons",
			"head": serializePattern(n.Head),
			"tail": serializePattern(n.Tail),
		}
	case *ast.PRecord:
		// Record destructuring pattern: list of field names to bind.
		// The JS / iOS runtimes pull each field's value out of the
		// matched VRecord and bind it under the same name in the
		// branch's scope. Partial-match (Elm-style): extra fields on
		// the value are silently ignored.
		fields := make([]any, len(n.Fields))
		for i, f := range n.Fields {
			fields[i] = f
		}
		return map[string]any{"kind": "PRecord", "fields": fields}
	}
	return map[string]any{"kind": "Unknown"}
}

func serializePatterns(ps []ast.Pattern) []any {
	out := make([]any, len(ps))
	for i, p := range ps {
		out[i] = serializePattern(p)
	}
	return out
}
