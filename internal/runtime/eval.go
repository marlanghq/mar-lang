package runtime

import (
	"fmt"
	"math/big"
	"runtime/debug"
	"sort"
	"strings"

	"mar/internal/ast"
)

// EvalError carries position info for a runtime error.
type EvalError struct {
	Pos     ast.Pos
	Message string
}

func (e *EvalError) Error() string {
	if e.Pos == (ast.Pos{}) {
		return "runtime error: " + e.Message
	}
	return fmt.Sprintf("runtime error at %d:%d: %s", e.Pos.Line, e.Pos.Column, e.Message)
}

func errorf(pos ast.Pos, format string, args ...any) *EvalError {
	return &EvalError{Pos: pos, Message: fmt.Sprintf(format, args...)}
}

// internalErrorf reports a state the TYPE CHECKER already rules out: an `if`
// whose condition is not a Bool, a field read on something that is not a
// record, applying a value that is not a function.
//
// These are not mistakes a user can make in a program that compiles, so
// reporting them the same way as "no such file" sends the reader looking for a
// bug in their own code that is not there. Reaching one means the checker let
// something through, or an elaboration mark the evaluator depends on went
// missing (ADR 0016, ADR 0017): a compiler bug, and the message says so.
//
// Keeping them as errors rather than panics is deliberate: the server's
// request boundary turns an error into a 500 for one request, while a panic in
// a goroutine takes the process down. The guard is the invariant; the wording
// is what tells the two kinds of failure apart.
func internalErrorf(pos ast.Pos, format string, args ...any) *EvalError {
	return &EvalError{
		Pos: pos,
		Message: "internal error: " + fmt.Sprintf(format, args...) +
			" — a checked program cannot do this, so this is a bug in Mar rather than in your code. Please report it.",
	}
}

// Eval evaluates an AST expression against a runtime environment.
//
// This is the entry point from outside the evaluator, so it starts the call
// chain at depth zero; `evalAt` carries the depth from there.
func Eval(e ast.Expr, env *Env) (Value, error) {
	return evalAt(e, env, 0)
}

func evalAt(e ast.Expr, env *Env, depth int) (Value, error) {
	// Every evaluation nested inside another holds a Go frame until it
	// returns, a call or not: see MaxEvalDepth.
	if depth >= MaxEvalDepth {
		return nil, errTooMuchRecursion(e.Position())
	}
	depth++
	switch n := e.(type) {
	case *ast.EInt:
		// AsDecimal is the typechecker's elaboration: this literal sat in a
		// Decimal context, so it IS a Decimal. Scale 0: an integer literal
		// has no fractional digits, and `+` takes the larger scale, so
		// `1 + 1.50` lands on 2.50 without a rule of its own.
		if n.AsDecimal {
			return VDecimal{Coef: big.NewInt(n.Value), Scale: 0}, nil
		}
		// Dict: the literal sits in a definition that is polymorphic over
		// `number`, and the caller's dictionary says which member it is.
		if n.Dict != "" {
			dict, ok := env.Lookup(n.Dict)
			if !ok {
				return nil, internalErrorf(n.Pos, "unbound number dictionary: %s", n.Dict)
			}
			return applyAt(dict, VInt{V: n.Value}, depth)
		}
		return VInt{V: n.Value}, nil
	case *ast.EDecimal:
		coef, ok := new(big.Int).SetString(n.Coef, 10)
		if !ok {
			return nil, internalErrorf(n.Pos, "the parser accepted the decimal literal %q and the evaluator cannot read it", n.Coef)
		}
		return VDecimal{Coef: coef, Scale: n.Scale}, nil
	case *ast.EString:
		return VString{V: n.Value}, nil
	case *ast.EChar:
		return VChar{V: n.Value}, nil
	case *ast.EUnit:
		return VUnit{}, nil

	case *ast.EVar:
		if v, ok := lookupElaborated(n.Impl, env); ok {
			return passDicts(v, n.Dicts, env, n.Pos, depth)
		}
		v, ok := env.Lookup(n.Name)
		if !ok {
			return nil, internalErrorf(n.Pos, "unbound name: %s", n.Name)
		}
		return passDicts(v, n.Dicts, env, n.Pos, depth)

	case *ast.EQualified:
		if v, ok := lookupElaborated(n.Impl, env); ok {
			return passDicts(v, n.Dicts, env, n.Pos, depth)
		}
		if n.Wire != nil && len(n.Module) == 1 && n.Module[0] == "JSON" && n.Name == "decode" {
			// This occurrence of JSON.decode knows what it is decoding
			// INTO, because the checker wrote the call site's type onto the
			// node. Without it the decoder answered Ok for anything that
			// was valid JSON, and the mismatch surfaced later, somewhere
			// else, as a runtime error about a field.
			//
			// The name is checked, not just the mark: elaboration stamps a
			// shape on Service.call too, and reading that one as a decoder
			// would replace the call with a JSON parser.
			return decodeWithShape(*n.Wire), nil
		}
		if v, ok := env.lookupQualified(n.Module, n.Name); ok {
			return passDicts(v, n.Dicts, env, n.Pos, depth)
		}
		if v, ok := env.Lookup(n.Name); ok {
			return passDicts(v, n.Dicts, env, n.Pos, depth)
		}
		return nil, internalErrorf(n.Pos, "unbound qualified name: %s", joinName(n.Module, n.Name))

	case *ast.ECtor:
		// Constructors are looked up like values (registered at module
		// load). Qualified ones (Shared.Created, Service.Offline) resolve
		// through the dotted binding the loader registers per module
		// export; no bare fallback, mirroring the typechecker.
		v, ok := env.lookupQualified(n.Module, n.Name)
		if !ok {
			return nil, internalErrorf(n.Pos, "unbound constructor: %s", joinName(n.Module, n.Name))
		}
		return v, nil

	case *ast.EApp:
		return evalApp(n, env, depth, nil)

	case *ast.EBinop:
		return evalBinop(n, env, depth)

	case *ast.ENegate:
		v, err := evalAt(n.Inner, env, depth)
		if err != nil {
			return nil, err
		}
		switch v := v.(type) {
		case VInt:
			return VInt{V: -v.V}, nil
		case VDecimal:
			return VDecimal{Coef: new(big.Int).Neg(v.Coef), Scale: v.Scale}, nil
		}
		return nil, internalErrorf(n.Pos, "negate applied to something that is not a number")

	case *ast.ELambda:
		paramNames := make([]string, len(n.Params))
		for i, p := range n.Params {
			switch pv := p.(type) {
			case *ast.PVar:
				paramNames[i] = pv.Name
			case *ast.PWildcard:
				// Use a unique name that the body won't reference.
				paramNames[i] = fmt.Sprintf("__wild%d", i)
			default:
				return nil, internalErrorf(n.Pos, "a lambda parameter is not a name or `_` (got %T)", p)
			}
		}
		return VFn{
			Params: paramNames,
			Body:   n.Body,
			Env:    env,
			Arity:  len(paramNames),
		}, nil

	case *ast.EIf:
		branch, err := ifBranch(n, env, depth)
		if err != nil {
			return nil, err
		}
		return evalAt(branch, env, depth)

	case *ast.ELet:
		scope, err := letScope(n, env, depth)
		if err != nil {
			return nil, err
		}
		return evalAt(n.Body, scope, depth)

	case *ast.ETuple:
		members := make([]Value, len(n.Members))
		for i, m := range n.Members {
			v, err := evalAt(m, env, depth)
			if err != nil {
				return nil, err
			}
			members[i] = v
		}
		return VTuple{Members: members}, nil

	case *ast.EList:
		elems := make([]Value, len(n.Elements))
		for i, e := range n.Elements {
			v, err := evalAt(e, env, depth)
			if err != nil {
				return nil, err
			}
			elems[i] = v
		}
		return VList{Elements: elems}, nil

	case *ast.ERecord:
		fields := make(map[string]Value, len(n.Fields))
		order := make([]string, 0, len(n.Fields))
		for _, f := range n.Fields {
			v, err := evalAt(f.Value, env, depth)
			if err != nil {
				return nil, err
			}
			fields[f.Name] = v
			order = append(order, f.Name)
		}
		return VRecord{Fields: fields, Order: order}, nil

	case *ast.ERecordUpdate:
		base, err := evalAt(n.Record, env, depth)
		if err != nil {
			return nil, err
		}
		rec, ok := base.(VRecord)
		if !ok {
			return nil, internalErrorf(n.Pos, "a record update was applied to something that is not a record")
		}
		newFields := make(map[string]Value, len(rec.Fields))
		for k, v := range rec.Fields {
			newFields[k] = v
		}
		for _, f := range n.Fields {
			v, err := evalAt(f.Value, env, depth)
			if err != nil {
				return nil, err
			}
			newFields[f.Name] = v
		}
		return VRecord{Fields: newFields, Order: rec.Order}, nil

	case *ast.EFieldAccess:
		base, err := evalAt(n.Record, env, depth)
		if err != nil {
			return nil, err
		}
		rec, ok := base.(VRecord)
		if !ok {
			return nil, internalErrorf(n.Pos, "a field was read from something that is not a record (got %T)", base)
		}
		v, ok := rec.Fields[n.Field]
		if !ok {
			return nil, internalErrorf(n.Pos, "%s", missingFieldMessage(n.Field, rec))
		}
		return v, nil

	case *ast.EFieldAccessor:
		// .foo as a function: \r -> r.foo
		field := n.Field
		pos := n.Pos
		return VFn{
			Native: func(args []Value) (Value, error) {
				rec, ok := args[0].(VRecord)
				if !ok {
					return nil, internalErrorf(pos, "the field accessor `.%s` was applied to something that is not a record (got %T)", field, args[0])
				}
				v, ok := rec.Fields[field]
				if !ok {
					return nil, internalErrorf(pos, "%s", missingFieldMessage(field, rec))
				}
				return v, nil
			},
			Arity: 1,
		}, nil

	case *ast.ECase:
		body, scope, err := caseBranch(n, env, depth)
		if err != nil {
			return nil, err
		}
		return evalAt(body, scope, depth)

	default:
		return nil, internalErrorf(e.Position(), "the evaluator has no case for %T", e)
	}
}

// ifBranch evaluates an `if`'s condition and says which branch runs.
func ifBranch(n *ast.EIf, env *Env, depth int) (ast.Expr, error) {
	c, err := evalAt(n.Cond, env, depth)
	if err != nil {
		return nil, err
	}
	b, ok := c.(VBool)
	if !ok {
		return nil, internalErrorf(n.Cond.Position(), "the condition of an `if` evaluated to something that is not a Bool")
	}
	if b.V {
		return n.Then, nil
	}
	return n.Else, nil
}

// letScope evaluates a `let`'s bindings, in order, and returns the scope its
// body runs in.
func letScope(n *ast.ELet, env *Env, depth int) (*Env, error) {
	cur := env
	for i := range n.Bindings {
		b := &n.Bindings[i]
		val, err := evalAt(b.RuntimeBody(), cur, depth)
		if err != nil {
			return nil, err
		}
		// The type checker rejects refutable patterns in `let`, so a
		// failed match means the bound value has the wrong shape: leave
		// env unchanged rather than crash.
		if next, ok := matchInto(b.Pattern, val, cur); ok {
			cur = next
		}
	}
	return cur, nil
}

// caseBranch evaluates a `case`'s subject and returns the body of the first
// branch whose pattern matches it, with the scope that match made.
func caseBranch(n *ast.ECase, env *Env, depth int) (ast.Expr, *Env, error) {
	subject, err := evalAt(n.Subject, env, depth)
	if err != nil {
		return nil, nil, err
	}
	for _, branch := range n.Branches {
		if branchEnv, ok := matchInto(branch.Pattern, subject, env); ok {
			return branch.Body, branchEnv, nil
		}
	}
	return nil, nil, errorf(n.Pos, "no case branch matched")
}

// evalTail evaluates the body of the closure self, or a part of that body in
// tail position: the body itself, a branch of an `if` or a `case` there, the
// body of a `let` there. A call there that self makes to itself, with every
// argument it takes, does not run: it comes back as a tailCall, and
// callClosure binds the new arguments and evaluates the body again. So a
// function that recurses only in tail position runs in constant stack, as it
// does in Elm, which turns the same calls into a loop. Like Elm, only a call
// to the function itself: a tail call to another function is an ordinary call.
//
// Everything else evaluates as evalAt would, with the same depth accounting.
func evalTail(e ast.Expr, env *Env, depth int, self *VFn) (Value, error) {
	switch e.(type) {
	case *ast.EIf, *ast.ELet, *ast.ECase, *ast.EApp:
	default:
		return evalAt(e, env, depth)
	}
	if depth >= MaxEvalDepth {
		return nil, errTooMuchRecursion(e.Position())
	}
	depth++
	switch n := e.(type) {
	case *ast.EIf:
		branch, err := ifBranch(n, env, depth)
		if err != nil {
			return nil, err
		}
		return evalTail(branch, env, depth, self)
	case *ast.ELet:
		scope, err := letScope(n, env, depth)
		if err != nil {
			return nil, err
		}
		return evalTail(n.Body, scope, depth, self)
	case *ast.ECase:
		body, scope, err := caseBranch(n, env, depth)
		if err != nil {
			return nil, err
		}
		return evalTail(body, scope, depth, self)
	default:
		return evalApp(e.(*ast.EApp), env, depth, self)
	}
}

// tailCall is evalTail's answer for a call a closure makes to itself in tail
// position: every parameter's value for the next round, and where the call is
// written. It never leaves callClosure, which is the only caller that asks for
// one.
type tailCall struct {
	args []Value
	at   ast.Pos
}

// MaxTailRounds is how many times in a row a function may call itself in tail
// position. Those calls spend no stack, so the depth budget never sees them,
// and without a count a loop that never reaches its base case would run until
// the server is restarted, holding a CPU. Elm has no such count; a million
// rounds is far more than a request or a frame does on purpose, and few
// enough that a runaway loop stops in a fraction of a second. The browser
// and the phone stop at the same number.
const MaxTailRounds = 1_000_000

func errTooManyRounds(at ast.Pos) *EvalError {
	return errorf(at, "too much recursion: a function called itself in tail position more than %d times "+
		"in a row, without reaching a base case", MaxTailRounds)
}

func (tailCall) isValue()        {}
func (tailCall) Display() string { return "<tail call>" }

// callsItself reports whether fn, handed nargs more arguments, is a call of
// self with every argument it takes: the same code over the same scope.
func callsItself(fn Value, self *VFn, nargs int) (VFn, bool) {
	if self == nil {
		return VFn{}, false
	}
	f, ok := fn.(VFn)
	return f, ok && f.Native == nil && f.Env == self.Env && f.Body == self.Body &&
		len(f.Applied)+nargs == f.Arity
}

// MaxEvalDepth bounds how deeply evaluations may nest before the evaluator
// refuses to go on.
//
// Go's stack overflow is a FATAL error, not a panic: `recover()` never runs,
// the deferred handlers at the request boundary never run, and a server
// answering other users dies because one request recursed too deep. So the
// evaluator has to stop before the stack does, and what it counts has to be
// what the stack spends.
//
// That is every nested evaluation, not every call. Each one holds an evalAt
// frame, and the frame of whatever it went through (an operator, a call, a
// builtin running a callback), until it returns. A count of calls would price
// a call at its usual few nested expressions, and a function whose recursive
// call sits inside 25 `++` spends about eight times that per call, enough to
// overflow the stack under any call budget set for the plain shape.
//
// The number is derived rather than chosen: the stack one evaluation may grow
// to, divided by the most one level of nesting costs. When evalAt grows a
// field, the budget shrinks with it. A function calling itself in tail
// position spends none of it (evalTail).
var MaxEvalDepth = derivedMaxEvalDepth()

// stackAllowanceBytes is the stack one evaluation may grow to. It is a fixed
// size, not whatever the process would allow, because it is what one request
// can make the server hold: requests are evaluated concurrently, each on its
// own goroutine, and each may grow its stack this far. 64 MiB is about 26,800
// levels, or about 6,700 calls of a plain `1 + count (n - 1)`, thirteen times
// what the browser and the phone allow.
const stackAllowanceBytes = 64 << 20

// worstCaseLevelBytes is the most Go stack one level of nesting costs: an
// evalAt frame and the frames between it and the next evalAt, on the costliest
// path measured (TestEveryLevelOfNestingFitsItsBudget holds every shape in
// that test to it).
//
// Raise this if a measurement ever finds a costlier level; do not lower it to
// buy depth.
const worstCaseLevelBytes = 2_500

// stackSafetyFactor is how much of the usable stack the allowance may take at
// most. Two means the guard fires with at least half of it untouched, on a
// host whose stack limit is too small for the full allowance.
const stackSafetyFactor = 2

// minEvalDepth is the floor: below it an app would break on honest recursion.
const minEvalDepth = 4_000

// stackCeilingBytes reports the goroutine stack limit Go enforces. debug.SetMaxStack
// returns the PREVIOUS value, so setting and immediately restoring reads it
// without changing anything, which matters because this package is imported
// by the compiler and the LSP, not only by the server, and none of them asked
// to have their limits moved.
func stackCeilingBytes() int {
	limit := debug.SetMaxStack(1 << 30)
	debug.SetMaxStack(limit)
	return limit
}

// usableStackBytes is how much of that limit a goroutine can actually use. A
// stack grows by doubling, and a doubling that would pass the limit is the
// fatal overflow, so the largest stack is the largest power of two within it:
// 512 MiB under the default limit of 1,000,000,000 bytes, not 1 GB.
func usableStackBytes() int {
	ceiling := stackCeilingBytes()
	usable := 1
	for usable <= ceiling/2 {
		usable *= 2
	}
	return usable
}

// derivedMaxEvalDepth reads the process's own stack limit as well, so a host
// whose limit is smaller than twice the allowance gets a budget that fits it
// without this file knowing it exists.
func derivedMaxEvalDepth() int {
	allowance := min(stackAllowanceBytes, usableStackBytes()/stackSafetyFactor)
	return max(allowance/worstCaseLevelBytes, minEvalDepth)
}

// Apply applies a function value to one argument, handling currying.
// Exported entry point used by the unified server to invoke handlers.
func Apply(fn Value, arg Value) (Value, error) {
	return apply(fn, arg)
}

// apply is the entry point for callers outside the evaluator: chiefly the
// builtins that invoke a user function (List.map, Dict.foldl, Random.andThen).
// It resumes the depth the function value was stamped with rather than starting
// over at zero: without that, recursion routed through a higher-order builtin
// would reset the count on every lap and never trip the guard.
func apply(fn Value, arg Value) (Value, error) {
	if f, ok := fn.(VFn); ok {
		return applyAt(fn, arg, f.Depth)
	}
	return applyAt(fn, arg, 0)
}

func applyAt(fn Value, arg Value, depth int) (Value, error) {
	if depth >= MaxEvalDepth {
		return nil, errTooMuchRecursion(bodyPosition(fn))
	}
	f, ok := fn.(VFn)
	if !ok {
		return nil, internalErrorf(ast.Pos{}, "a value that is not a function was applied (got %T)", fn)
	}
	if f.Native == nil && len(f.Applied)+1 == f.Arity {
		// The last argument of a closure: the one case that needs no
		// argument slice at all, and by far the commonest call there is.
		return callClosure(f, arg, nil, depth)
	}
	applied := make([]Value, len(f.Applied)+1)
	copy(applied, f.Applied)
	applied[len(f.Applied)] = arg
	return finishApply(f, applied, depth)
}

// applyBatch applies f to several arguments in one step. It computes exactly
// what feeding them to applyAt one at a time computes, without the closure and
// the argument slice each intermediate step would build and throw away: a
// three-argument call used to allocate two partial applications on the way to
// its third argument.
//
// The caller has already made applyAt's depth check, and guarantees
// 2 <= len(args) <= f.Arity-len(f.Applied): a batch never runs past the point
// where the function is saturated, because what a saturated call returns (and
// whether it fails) has to be known before the next argument is looked at.
func applyBatch(f VFn, args []Value, depth int) (Value, error) {
	if f.Native == nil && len(f.Applied)+len(args) == f.Arity {
		return callClosure(f, nil, args, depth)
	}
	applied := make([]Value, len(f.Applied)+len(args))
	copy(applied, f.Applied)
	copy(applied[len(f.Applied):], args)
	return finishApply(f, applied, depth)
}

// finishApply is the tail both entry points share once the arguments are
// gathered into a slice the callee may keep.
func finishApply(f VFn, applied []Value, depth int) (Value, error) {
	if len(applied) < f.Arity {
		// Partial application: return a new closure. It keeps this call's
		// depth so that finishing the application later resumes the count.
		return VFn{
			Params:  f.Params,
			Body:    f.Body,
			Env:     f.Env,
			Native:  f.Native,
			Applied: applied,
			Arity:   f.Arity,
			Depth:   depth,
		}, nil
	}
	// Fully applied
	if f.Native != nil {
		// A builtin receives plain values and has no way to be told how deep
		// it already is, so the depth rides on the function arguments it is
		// about to call. `List.foldl (\_ _ -> loop n) 0 [1]` recurses forever
		// through Go frames; stamping the lambda is what lets the guard see it.
		// Indexed rather than ranged, to avoid copying each interface value.
		// Measured as a wash against `range`: kept for the smaller loop body.
		for i := range applied {
			if af, isFn := applied[i].(VFn); isFn {
				af.Depth = depth + 1
				applied[i] = af
			}
		}
		return f.Native(applied)
	}
	return callClosure(f, nil, applied[len(f.Applied):], depth)
}

// callClosure runs a closure whose last arguments have just arrived: the ones
// it already held, then `last` (one argument) or `rest` (a batch). Parameters
// are bound straight into the environment, in order, so the call allocates one
// small frame per parameter and nothing else.
func callClosure(f VFn, last Value, rest []Value, depth int) (Value, error) {
	env := f.Env
	held := len(f.Applied)
	for i, v := range f.Applied {
		env = env.Bind(f.Params[i], v)
	}
	if rest == nil {
		env = env.Bind(f.Params[held], last)
	} else {
		for i, v := range rest {
			env = env.Bind(f.Params[held+i], v)
		}
	}
	body, ok := f.Body.(ast.Expr)
	if !ok {
		return nil, internalErrorf(ast.Pos{}, "a closure carries a body that is not an expression")
	}
	for rounds := 1; ; rounds++ {
		v, err := evalTail(body, env, depth+1, &f)
		next, again := v.(tailCall)
		if err != nil || !again {
			return v, err
		}
		if rounds > MaxTailRounds {
			return nil, errTooManyRounds(next.at)
		}
		env = f.Env
		for i, name := range f.Params {
			env = env.Bind(name, next.args[i])
		}
	}
}

// errTooMuchRecursion reports the budget where it ran out: the expression the
// evaluator was about to enter, or the body of the function about to be
// called.
func errTooMuchRecursion(at ast.Pos) *EvalError {
	return errorf(at, "too much recursion: the evaluation went more than %d levels deep. "+
		"A function is calling itself without reaching a base case", MaxEvalDepth)
}

// bodyPosition is where a function's body starts, for a closure. A builtin has
// no source position.
func bodyPosition(fn Value) ast.Pos {
	if f, ok := fn.(VFn); ok {
		if body, ok := f.Body.(ast.Expr); ok {
			return body.Position()
		}
	}
	return ast.Pos{}
}

// applyArgs is apply folded over several arguments, `apply(apply(fn, a), b)`,
// for the builtins that feed a callback more than one (List.foldl, Dict.map,
// List.sortWith). Same result and same depth accounting, without the partial
// application in between while fn is still waiting for more than one.
func applyArgs(fn Value, args ...Value) (Value, error) {
	cur := fn
	for i := 0; i < len(args); {
		if f, ok := cur.(VFn); ok && len(args)-i > 1 {
			if waiting := f.Arity - len(f.Applied); waiting > 1 {
				// apply(f, a) would build a partial stamped with f.Depth, and
				// applying the next argument to that resumes at the same
				// depth: one check covers the batch.
				if f.Depth >= MaxEvalDepth {
					return nil, errTooMuchRecursion(bodyPosition(f))
				}
				take := min(waiting, len(args)-i)
				next, err := applyBatch(f, args[i:i+take], f.Depth)
				if err != nil {
					return nil, err
				}
				cur = next
				i += take
				continue
			}
		}
		next, err := apply(cur, args[i])
		if err != nil {
			return nil, err
		}
		cur = next
		i++
	}
	return cur, nil
}

// spineMax is how many arguments of one written call are gathered on the Go
// stack. A longer call still works: the part of the spine beyond it is
// evaluated as the head.
const spineMax = 6

// evalApp evaluates an application. `f a b c` parses as ((f a) b) c, and the
// straightforward reading of that tree applies one argument at a time, which
// builds a partial application for every argument but the last. This walks the
// spine instead and hands the function as many arguments as it is waiting for.
//
// The order of everything observable is the tree's: the head first, then each
// argument left to right, and a call that becomes saturated runs BEFORE the
// arguments after it are evaluated. That last part is not a detail. Mar is
// pure but not total, so which of two failures a program reports depends on
// which one is reached first.
func evalApp(n *ast.EApp, env *Env, depth int, self *VFn) (Value, error) {
	if _, nested := n.Fn.(*ast.EApp); !nested {
		fn, err := evalAt(n.Fn, env, depth)
		if err != nil {
			return nil, err
		}
		arg, err := evalAt(n.Arg, env, depth)
		if err != nil {
			return nil, err
		}
		if f, again := callsItself(fn, self, 1); again {
			return tailCall{args: append(append(make([]Value, 0, f.Arity), f.Applied...), arg), at: n.Pos}, nil
		}
		return applyAt(fn, arg, depth)
	}

	var exprs [spineMax]ast.Expr
	count := 0
	head := ast.Expr(n)
	for count < spineMax {
		app, ok := head.(*ast.EApp)
		if !ok {
			break
		}
		count++
		exprs[spineMax-count] = app.Arg
		head = app.Fn
	}
	args := exprs[spineMax-count:]

	cur, err := evalAt(head, env, depth)
	if err != nil {
		return nil, err
	}
	if f, again := callsItself(cur, self, len(args)); again {
		next := append(make([]Value, 0, f.Arity), f.Applied...)
		for _, a := range args {
			v, err := evalAt(a, env, depth)
			if err != nil {
				return nil, err
			}
			next = append(next, v)
		}
		return tailCall{args: next, at: n.Pos}, nil
	}
	var vals [spineMax]Value
	for i := 0; i < len(args); {
		take := 1
		f, isFn := cur.(VFn)
		if isFn {
			if waiting := f.Arity - len(f.Applied); waiting > 1 {
				take = min(waiting, len(args)-i)
			}
		}
		if take == 1 {
			arg, err := evalAt(args[i], env, depth)
			if err != nil {
				return nil, err
			}
			if cur, err = applyAt(cur, arg, depth); err != nil {
				return nil, err
			}
			i++
			continue
		}
		for j := 0; j < take; j++ {
			v, err := evalAt(args[i+j], env, depth)
			if err != nil {
				return nil, err
			}
			// applyAt refuses at the depth limit as soon as it is handed the
			// first argument, before the second is evaluated. So does this.
			if j == 0 && depth >= MaxEvalDepth {
				return nil, errTooMuchRecursion(bodyPosition(f))
			}
			vals[j] = v
		}
		if cur, err = applyBatch(f, vals[:take], depth); err != nil {
			return nil, err
		}
		i += take
	}
	return cur, nil
}

// evalBinop evaluates `left op right`.
//
// Every operator Mar has is a builtin, and none can be redefined: a program
// has no syntax that binds an operator's name. So the operator is resolved
// here, from the same Go functions BaseEnv registers, instead of by walking
// the environment from the innermost parameter out to the root on every `+`.
// An operator this table does not know takes the general path, which looks it
// up and reports it.
func evalBinop(n *ast.EBinop, env *Env, depth int) (Value, error) {
	shortCircuit := n.Op == "&&" || n.Op == "||"
	impl := binopImpl(n.Op)
	if impl == nil && !shortCircuit {
		return evalBinopGeneral(n, env, depth)
	}
	left, err := evalAt(n.Left, env, depth)
	if err != nil {
		return nil, err
	}
	// `&&` and `||` SHORT-CIRCUIT: when the left operand already decides
	// the answer, the right one is never evaluated.
	//
	// This is not an optimisation, and purity does not make it one. Mar is
	// pure but not TOTAL: pure checked code has exactly two ways to fail,
	// and both are reachable from an operand. `n < 1 && 9007199254740991 + n > 0`
	// used to raise an Int overflow even though the left side said False,
	// and `depth < 80 && walk tree > 0` used to spend the stack the guard
	// existed to protect. A guard that its own language ignores is not a
	// guard. Elm short-circuits here, so this also closes an Elm divergence
	// that was never declared (ADR: Elm-fidelity).
	if shortCircuit {
		lb, isBool := left.(VBool)
		if !isBool {
			return nil, internalErrorf(n.Pos, "an operand of `%s` evaluated to something that is not a Bool", n.Op)
		}
		if n.Op == "&&" && !lb.V {
			return VBool{V: false}, nil
		}
		if n.Op == "||" && lb.V {
			return VBool{V: true}, nil
		}
		right, err := evalAt(n.Right, env, depth)
		if err != nil {
			return nil, err
		}
		rb, isBool := right.(VBool)
		if !isBool {
			return nil, internalErrorf(n.Pos, "an operand of `%s` evaluated to something that is not a Bool", n.Op)
		}
		return rb, nil
	}
	right, err := evalAt(n.Right, env, depth)
	if err != nil {
		return nil, err
	}
	// `|>` and `<|` APPLY an operand and `::` keeps one, so the depth has to
	// ride along on a function operand exactly as it does in applyAt:
	// otherwise recursion written with a pipe would slip past the guard. The
	// other operators neither call nor keep what they are given.
	if n.Op == "|>" || n.Op == "<|" || n.Op == "::" {
		left, right = stampDepth(left, depth+1), stampDepth(right, depth+1)
	}
	return impl(left, right)
}

func stampDepth(v Value, depth int) Value {
	if f, isFn := v.(VFn); isFn {
		f.Depth = depth
		return f
	}
	return v
}

// evalBinopGeneral resolves the operator through the environment. Nothing a
// checked program writes reaches it: it is what reports an operator the
// evaluator has never heard of.
func evalBinopGeneral(n *ast.EBinop, env *Env, depth int) (Value, error) {
	op, ok := env.Lookup(n.Op)
	if !ok {
		return nil, internalErrorf(n.Pos, "unknown operator: %s", n.Op)
	}
	left, err := evalAt(n.Left, env, depth)
	if err != nil {
		return nil, err
	}
	right, err := evalAt(n.Right, env, depth)
	if err != nil {
		return nil, err
	}
	out, err := applyAt(op, left, depth)
	if err != nil {
		return nil, err
	}
	return applyAt(out, right, depth)
}

func joinName(mod ast.ModuleName, name string) string {
	if len(mod) == 0 {
		return name
	}
	return strings.Join(mod, ".") + "." + name
}

// The two `number` dictionaries: what a literal in a definition polymorphic
// over `number` is turned into, as a function of the integer it was written
// as (see ast.NumDict).
var (
	numDictInt = VFn{Arity: 1, Native: func(args []Value) (Value, error) {
		return args[0], nil
	}}
	numDictDecimal = VFn{Arity: 1, Native: func(args []Value) (Value, error) {
		i, ok := args[0].(VInt)
		if !ok {
			return nil, internalErrorf(ast.Pos{}, "a number dictionary was applied to something that is not an Int (got %T)", args[0])
		}
		return VDecimal{Coef: big.NewInt(i.V), Scale: 0}, nil
	}}
)

// passDicts applies a reference's value to the dictionaries the checker
// chose for this occurrence (ast.EVar.Dicts), in order. With none it is the
// value itself.
func passDicts(v Value, dicts []ast.NumDict, env *Env, pos ast.Pos, depth int) (Value, error) {
	for _, d := range dicts {
		var dict Value = numDictInt
		switch {
		case d.Param != "":
			found, ok := env.Lookup(d.Param)
			if !ok {
				return nil, internalErrorf(pos, "unbound number dictionary: %s", d.Param)
			}
			dict = found
		case d.Decimal:
			dict = numDictDecimal
		}
		next, err := applyAt(v, dict, depth)
		if err != nil {
			return nil, err
		}
		v = next
	}
	return v, nil
}

// lookupElaborated resolves the implementation the typechecker chose for a
// reference (ast.EVar.Impl / ast.EQualified.Impl): the polymorphic form of a
// definition that takes `number` dictionaries, or the native of List.sum and
// List.product that takes one (ADR 0045). Empty means the checker had nothing
// to say, which is every other reference. A miss falls through to the
// ordinary name so an unelaborated tree still runs.
func lookupElaborated(impl string, env *Env) (Value, bool) {
	if impl == "" {
		return nil, false
	}
	return env.Lookup(impl)
}

// matchInto matches v against pat. On success it returns env extended with
// the pattern's variables; on failure it returns ok=false and the env it was
// given is untouched (binding never mutates an Env, so a half-matched pattern
// leaves nothing behind for the next branch to see).
//
// Variables are bound in the order the pattern lists them, each in its own
// frame, straight into the environment: a `case` used to build a Go map for
// every branch it TRIED, and copy it into a second one for the branch that
// matched.
func matchInto(pat ast.Pattern, v Value, env *Env) (*Env, bool) {
	switch p := pat.(type) {
	case *ast.PWildcard:
		return env, true
	case *ast.PVar:
		return env.Bind(p.Name, v), true
	case *ast.PInt:
		iv, ok := v.(VInt)
		return env, ok && iv.V == p.Value
	case *ast.PString:
		sv, ok := v.(VString)
		return env, ok && sv.V == p.Value
	case *ast.PChar:
		cv, ok := v.(VChar)
		return env, ok && cv.V == p.Value
	case *ast.PUnit:
		_, ok := v.(VUnit)
		return env, ok
	case *ast.PCtor:
		// True and False are the constructors of Bool to the checker, and a
		// Bool is a VBool here, not a VCtor. No user type may declare a
		// constructor with either name, so a Bool is the only value one of
		// these patterns meets.
		if bv, isBool := v.(VBool); isBool {
			return env, len(p.Args) == 0 && boolCtorName(bv.V) == p.Name
		}
		cv, ok := v.(VCtor)
		if !ok || cv.Tag != p.Name || len(cv.Args) != len(p.Args) {
			return env, false
		}
		for i, sub := range p.Args {
			if env, ok = matchInto(sub, cv.Args[i], env); !ok {
				return env, false
			}
		}
		return env, true
	case *ast.PTuple:
		tv, ok := v.(VTuple)
		if !ok || len(tv.Members) != len(p.Members) {
			return env, false
		}
		for i, sub := range p.Members {
			if env, ok = matchInto(sub, tv.Members[i], env); !ok {
				return env, false
			}
		}
		return env, true
	case *ast.PList:
		lv, ok := v.(VList)
		if !ok || len(lv.Elements) != len(p.Elements) {
			return env, false
		}
		for i, sub := range p.Elements {
			if env, ok = matchInto(sub, lv.Elements[i], env); !ok {
				return env, false
			}
		}
		return env, true
	case *ast.PCons:
		lv, ok := v.(VList)
		if !ok || len(lv.Elements) == 0 {
			return env, false
		}
		if env, ok = matchInto(p.Head, lv.Elements[0], env); !ok {
			return env, false
		}
		// Tail value is the rest of the list.
		rest := VList{Elements: lv.Elements[1:]}
		return matchInto(p.Tail, rest, env)
	case *ast.PRecord:
		// `{ f1, f2, ... }`: bind each listed field's value into the
		// local scope. Partial-match semantics: the value record may
		// have additional fields beyond those listed; we just ignore
		// them. The typechecker has already verified that every
		// listed field exists on the value's static type, so a
		// missing field here means the runtime value is shaped
		// differently than typecheck thought, which would itself be
		// a typechecker bug. We treat that as "doesn't match" rather
		// than panic.
		rv, ok := v.(VRecord)
		if !ok {
			return env, false
		}
		for _, fname := range p.Fields {
			fv, present := rv.Fields[fname]
			if !present {
				return env, false
			}
			env = env.Bind(fname, fv)
		}
		return env, true
	}
	return env, false
}

// boolCtorName is the constructor a Bool value is, by its name in a pattern.
func boolCtorName(b bool) string {
	if b {
		return "True"
	}
	return "False"
}

// missingFieldMessage names the field that is not there and lists the ones
// that are. The wording matches the JS and Swift runtimes, so the same mistake
// reads the same wherever a program runs; only the browser adds a line about
// reloading the page, which is the one place that advice applies.
//
// The typechecker makes this unreachable for records built from this program's
// types, so reaching it means a record arrived from outside them: decoded wire
// data, or a model a dev server preserved across a reload.
//
// Field order is the record's own where it has one; a record built by decoding
// may not, and sorted names beat map iteration order, which would print a
// different list every run.
func missingFieldMessage(name string, rec VRecord) string {
	had := rec.Order
	if len(had) == 0 {
		had = make([]string, 0, len(rec.Fields))
		for k := range rec.Fields {
			had = append(had, k)
		}
		sort.Strings(had)
	}
	list := strings.Join(had, ", ")
	if list == "" {
		list = "(no fields)"
	}
	return "record has no field `" + name + "`\n\n" +
		"this record has: " + list + "\n\n" +
		"reading a field that does not exist is a type error, so this record " +
		"did not come from this program's types."
}
