package typecheck

import "mar/internal/ast"

// taskBindParam is the parameter a desugared `<-` takes its value under when
// its pattern is not a name or `_`. A Mar identifier cannot begin with `$`, so
// no program can read it or bind it over.
const taskBindParam = "$bind"

// desugarTaskBinds rewrites every `pattern <- task` binding in e into the
// Task.andThen it stands for, and returns the rewritten expression. The
// bindings after a `<-` and the body of its `let` become the function
// Task.andThen hands the produced value to:
//
//	let                                let
//	    a = 1                              a = 1
//	    x <- fetch a           ==>     in
//	    b = x + 1                      Task.andThen (\x -> let b = x + 1 in Task.succeed b) (fetch a)
//	in
//	Task.succeed b
//
// A lambda parameter is a name or `_`, so any other pattern takes the value
// under taskBindParam and is matched by a `let` inside the lambda:
// `\$bind -> let ( n, s ) = $bind in ...`. inferLetFrom has made sure such a
// pattern matches every value.
//
// This is the one place `<-` becomes Task.andThen. It runs at the end of
// elaboration, so the evaluators and the serialized program only see
// Task.andThen, while every message about a `<-` comes from inferLetFrom,
// which reads the binding as written. The formatter and the editor work on
// the parsed source and never see the rewrite.
func desugarTaskBinds(e ast.Expr) ast.Expr {
	if e == nil {
		return nil
	}
	ast.MapChildren(e, desugarTaskBinds)
	if let, ok := e.(*ast.ELet); ok {
		return splitTaskBinds(let)
	}
	return e
}

// splitTaskBinds rewrites the first `<-` binding of let, whose subexpressions
// are already desugared, and the bindings after it, which go into the
// continuation.
func splitTaskBinds(let *ast.ELet) ast.Expr {
	for i := range let.Bindings {
		if !let.Bindings[i].IsBind {
			continue
		}
		rest := let.Body
		if after := let.Bindings[i+1:]; len(after) > 0 {
			rest = splitTaskBinds(&ast.ELet{Pos: after[0].Pos, Bindings: after, Body: let.Body})
		}
		call := taskAndThen(let.Bindings[i], rest)
		if i == 0 {
			return call
		}
		let.Bindings = let.Bindings[:i]
		let.Body = call
		return let
	}
	return let
}

// taskAndThen builds `Task.andThen (\pattern -> rest) task` for the binding
// `pattern <- task`.
func taskAndThen(b ast.LetBinding, rest ast.Expr) ast.Expr {
	pos := b.Pos
	param := b.Pattern
	switch b.Pattern.(type) {
	case *ast.PVar, *ast.PWildcard:
	default:
		param = &ast.PVar{Pos: b.Pattern.Position(), Name: taskBindParam}
		rest = &ast.ELet{Pos: pos, Bindings: []ast.LetBinding{{
			Pos:     pos,
			Pattern: b.Pattern,
			Body:    &ast.EVar{Pos: b.Pattern.Position(), Name: taskBindParam},
		}}, Body: rest}
	}
	andThen := &ast.EQualified{Pos: pos, Module: ast.ModuleName{"Task"}, Name: "andThen"}
	continuation := &ast.ELambda{Pos: pos, Params: []ast.Pattern{param}, Body: rest}
	return &ast.EApp{Pos: pos, Fn: &ast.EApp{Pos: pos, Fn: andThen, Arg: continuation}, Arg: b.Body}
}
