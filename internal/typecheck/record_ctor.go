package typecheck

import (
	"fmt"

	"mar/internal/ast"
)

// declaresRecordCtor reports whether a type alias introduces a constructor:
// its body is a closed record type written out, `{ x : Int, y : Int }`. The
// rule is Elm's. An alias of another alias (`type alias Spot = Point`) or of
// an open row (`{ r | x : Int }`) builds nothing.
func declaresRecordCtor(a *ast.TypeAliasDecl) bool {
	rec, ok := a.Body.(*ast.TypeRecord)
	return ok && rec.Extends == ""
}

// recordCtorResult reports whether t, the type a constructor name was given,
// is the type of a record alias's constructor, and returns the record it
// builds. A custom type's constructor gives its type, which is never a
// record, so the record at the end of the arrows is what sets the two apart.
// The record's Order is the alias's field order, which is the order of the
// constructor's parameters (see CheckModuleWith, Pass 1).
func recordCtorResult(t Type) (TRecord, bool) {
	rec, ok := appliedResult(t).(TRecord)
	return rec, ok && rec.Tail == nil
}

// desugarRecordCtors rewrites every constructor reference in e that the
// checker resolved to a record alias's constructor into the lambda that
// builds the record, `\$0 $1 -> { x = $0, y = $1 }`, and returns the
// rewritten expression. types holds the type the checker gave each node.
//
// The decision is the checker's: a bare `Point` means whatever the module's
// scope bound it to, its own declaration first, then the last import that
// exposes the name. Reading it from the node's type leaves the runtimes no
// name to resolve by rules of their own. It runs at the end of elaboration, so
// every message about the constructor names it as written, and the
// evaluators and the serialized program see only the lambda.
func desugarRecordCtors(e ast.Expr, types map[ast.Expr]Type) ast.Expr {
	if e == nil {
		return nil
	}
	if c, ok := e.(*ast.ECtor); ok {
		if rec, ok := recordCtorResult(types[c]); ok {
			return recordCtorLambda(c.Pos, rec.Order)
		}
		return c
	}
	return ast.MapChildren(e, func(x ast.Expr) ast.Expr { return desugarRecordCtors(x, types) })
}

// recordCtorLambda builds `\$0 $1 .. -> { f0 = $0, f1 = $1, ... }`. A Mar
// identifier cannot begin with `$`, so the parameters cannot collide with
// anything the program names. A zero-field alias is the empty record value.
func recordCtorLambda(pos ast.Pos, fields []string) ast.Expr {
	if len(fields) == 0 {
		return &ast.ERecord{Pos: pos}
	}
	params := make([]ast.Pattern, len(fields))
	recFields := make([]ast.RecField, len(fields))
	for i, f := range fields {
		name := fmt.Sprintf("$%d", i)
		params[i] = &ast.PVar{Pos: pos, Name: name}
		recFields[i] = ast.RecField{Pos: pos, Name: f, Value: &ast.EVar{Pos: pos, Name: name}}
	}
	return &ast.ELambda{Pos: pos, Params: params, Body: &ast.ERecord{Pos: pos, Fields: recFields}}
}
