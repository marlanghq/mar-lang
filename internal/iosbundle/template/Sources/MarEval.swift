// Tree-walking interpreter for mar's expression AST. Direct
// translation of `evalExpr / apply / matchInto` in runtime.js.
//
// Why tree-walking and not bytecode: the JS runtime is tree-walking
// too, the AST is small, perf is fine for hand-written UI code, and
// staying line-by-line equivalent to the JS keeps the two
// implementations from drifting.

import Foundation

/// @MainActor: evaluating Mar is a main-actor operation in this runtime, and
/// always was. Evaluation is entered from view bodies and from dispatch, the
/// only dispatch in this template is DispatchQueue.main.async, and a builtin
/// reaches MarSharedRegistry and MarPath, which hold global state. Swift 6
/// turns that from a property of how the code happens to be called into a
/// rule the compiler keeps.
@MainActor
enum Eval {

    // MARK: - Recursion guard

    /// How deep the interpreter will recurse before refusing.
    ///
    /// A function that never reaches its base case used to run until the
    /// thread's stack was gone, which on iOS is a crash the app cannot catch
    /// or report: the user just sees it disappear.
    ///
    /// The number is MEASURED, not mirrored from the Go runtime, because the
    /// two platforms are not comparable: Go grows a goroutine stack to a
    /// gigabyte and survives 100_000 Mar frames, while this interpreter runs
    /// on the main thread's stack. On an 8 MB stack (the Mac's, the
    /// simulator's), built the way the template ships it (-O -wmo), it
    /// completes 1000 nested Mar calls and segfaults by 2000. 512 sits at
    /// half the known-good depth, which leaves room for frames fatter than
    /// the probe's: a deeply nested expression uses more stack per call than
    /// `1 + countDown (n - 1)` does.
    ///
    /// An iPhone app's main thread has 1 MB, which holds fewer than 512 of
    /// the fatter frames, so the count is not the only limit: a call, and
    /// every expression, is also refused when the stack the thread has left
    /// is down to stackReserve (stackRunsOut). The count is the rule every
    /// client shares; the stack is what this device has.
    ///
    /// The asymmetry is honest rather than unfortunate: a program that
    /// recurses 5000 deep does not work on a phone today either. This turns
    /// the crash into a message.
    static let maxCallDepth = 512

    /// Ambient rather than threaded through every call, because unlike the Go
    /// server: where requests are handled concurrently and a shared counter
    /// would be wrong: everything that drives this interpreter is confined to
    /// the main actor: MarDispatcher, AppViewModel and MarPageRuntime are all
    /// @MainActor, and the effects that reach user code hop back onto it.
    ///
    /// Being ambient is also what makes it catch recursion routed through a
    /// higher-order builtin (`List.foldl (\_ _ -> loop n) 0 [1]`): the counter
    /// does not care whether the next call came from the evaluator or from
    /// Swift code inside a builtin.
    /// Plain state now, not `nonisolated(unsafe)`. That spelling was already
    /// here, and it is the escape hatch: it tells Swift 6 to stop asking
    /// rather than answering. With Eval on the main actor the counter is
    /// isolated for real, which is what the annotation was pretending.
    static var callDepth = 0

    /// Stack kept free below the deepest point evaluation may reach. Every
    /// expression checks (eval) and so does every call, so between two
    /// checks the stack grows by an evaluator frame (under 1 KB built
    /// -O -wmo) and by what a builtin uses before it calls back into Mar or
    /// returns. Measured on the core built -O -wmo, with the builtin run at
    /// every depth of a recursion that goes down to the floor: the String,
    /// List, sorting, Dict, Decimal, Date, Time and JSON.encode builtins and
    /// `==` on a small record need under 2 KB of it, JSON.decode (through
    /// JSONSerialization) under 6 KB. 64 KB is ten times the most measured,
    /// for the paths the measurement did not reach and for the error path.
    ///
    /// It does not cover native code whose own recursion follows the depth
    /// of a value (`==` and ordering on a nested value, the JSON of one): a
    /// value nested deeply enough overflows the stack from anywhere.
    /// Releasing one is bounded on its own (MarRelease).
    static let stackReserve: UInt = 64 * 1024

    /// The lowest stack address evaluation may reach on `stackThread`: the
    /// bottom of that thread's stack plus stackReserve. 0 until a call reads
    /// it, which leaves an expression evaluated before any call unchecked;
    /// that is never deep enough to matter.
    private static var stackFloor: UInt = 0
    private static var stackThread: pthread_t?

    /// Where the current frame is on the stack. Every Apple platform's stack
    /// grows down, so a lower address is a deeper frame.
    @inline(__always)
    private static func stackPosition() -> UInt {
        var here: UInt8 = 0
        return withUnsafeMutablePointer(to: &here) { UInt(bitPattern: $0) }
    }

    /// Whether the stack this thread has left is down to stackReserve. The
    /// size is the thread's own (pthread_get_stacksize_np), not an assumed
    /// one: 1 MB for an iPhone app's main thread, 8 MB on the Mac, whatever
    /// `ulimit -s` gave a command-line process. Read once for each thread
    /// evaluation runs on, which on the main actor is one.
    @inline(never)
    static func stackRunsOut() -> Bool {
        let thread = pthread_self()
        if stackThread != thread {
            let top = UInt(bitPattern: pthread_get_stackaddr_np(thread))
            let size = UInt(pthread_get_stacksize_np(thread))
            stackFloor = top > size + stackReserve ? top - size + stackReserve : 0
            stackThread = thread
        }
        return stackPosition() < stackFloor
    }

    /// The guard's error, for either limit. `callDepth` is how many calls are
    /// nested when the next one is refused: maxCallDepth for the count, fewer
    /// when the stack runs out first.
    static func tooMuchRecursion() -> MarRuntimeError {
        MarRuntimeError.message(
            "too much recursion: more than \(callDepth) nested calls. "
                + "A function is calling itself without reaching a base case")
    }

    /// Enters one call frame. `body` is the closure body evaluation; the depth
    /// is restored however it returns, error included.
    @inline(__always)
    static func inCallFrame<T>(_ body: () throws -> T) throws -> T {
        if callDepth >= maxCallDepth || stackRunsOut() {
            throw tooMuchRecursion()
        }
        callDepth += 1
        defer { callDepth -= 1 }
        return try body()
    }

    // MARK: - Expressions

    // Mirrors the JS runtime's message word for word, so the same mistake
    // reads the same on both platforms. `order` is the declaration order,
    // which makes the list stable rather than hash-shuffled.
    nonisolated static func missingField(_ name: String, _ fields: [String: MarValue], _ order: [String]) -> MarRuntimeError {
        let had = (order.isEmpty ? Array(fields.keys).sorted() : order).joined(separator: ", ")
        return MarRuntimeError.message(
            "record has no field `\(name)`\n\n"
            + "this record has: \(had.isEmpty ? "(no fields)" : had)\n\n"
            + "reading a field that does not exist is a type error, so this record "
            + "did not come from this program's types.")
    }

    // One branch per Expr node. The count is the size of the language's
    // grammar, and collapsing arms to lower it would hide which nodes exist.
    // swiftlint:disable:next cyclomatic_complexity
    static func eval(_ expr: Expr, _ env: Env) throws -> MarValue {
        // Between two calls a function body can nest as deep as its source
        // does (an `else if` chain, a `++` chain), so every node checks the
        // stack, not only every call: the stack between two checks is then
        // one frame of this function.
        if stackPosition() < stackFloor {
            throw tooMuchRecursion()
        }
        switch expr {
        case .int(let n):       return .int(n)
        case .decimal(let value):
            guard let value else {
                throw MarRuntimeError.internalError("the parser accepted a decimal literal the evaluator cannot read")
            }
            return .decimal(value)
        case .string(let s):    return .string(s)
        case .char(let c):      return .char(c)
        case .unit:             return .unit

        case .var(let name):
            guard let v = env.lookup(name) else {
                throw MarRuntimeError.unboundName(name)
            }
            return v

        case .ctor(let key, let name),
             .qualified(let key, let name):
            return try lookupQualified(env: env, key: key, name: name)

        case .jsonDecode(let shape):
            // This occurrence of JSON.decode knows what it is decoding INTO,
            // because the checker wrote the call site's type onto the node.
            // Without it the decoder answered Ok for anything that parsed,
            // and the mismatch surfaced later, somewhere else.
            return MarWire.decoder(shape)

        case .serviceCall(let shape):
            // Same idea for the other direction: this occurrence knows what
            // the server is supposed to answer with.
            return MarWire.serviceCaller(shape)

        case .authVerify(let shape):
            // And the sign-in endpoint, which answers with the app's own user.
            return MarWire.authVerifier(shape)

        case .authMe(let shape):
            return MarWire.authMe(shape)

        case .negate(let inner):
            switch try eval(inner, env) {
            case .int(let n):   return .int(-n)
            case .decimal(let d):
                return .decimal(MarDec(negative: !d.negative && !d.isZero, digits: d.digits, scale: d.scale))
            default:
                throw MarRuntimeError.internalError("negate applied to something that is not a number")
            }

        case .app(let fnE, let argE):
            // `f x`, one argument: applied directly, with no spine and no
            // argument array. Same order as below: the function, then the
            // argument.
            guard case .app = fnE else {
                return try apply(try eval(fnE, env), try eval(argE, env))
            }
            // Collapse the application spine `f a b c` into ONE saturated
            // call. Evaluating nested EApp nodes one at a time builds an
            // intermediate partial MarFn (plus a copied `applied` array)
            // per argument, the interpreter's hottest allocation site: a
            // canvas game's view frame is tens of thousands of
            // applications. Evaluation order matches the nested form (fn
            // first, then args left to right), and the intermediate
            // applications skipped here are partials, which do nothing.
            // That holds only while the function takes every argument
            // written: one that takes fewer is CALLED partway, before the
            // arguments after it, and overApply keeps that order.
            var spine: [Expr] = []
            spine.reserveCapacity(8)
            var head = expr
            while case .app(let f, let a) = head {
                spine.append(a)
                head = f
            }
            let fv = try eval(head, env)
            guard case .fn(let f) = fv, f.arity - f.applied.count >= spine.count else {
                return try overApply(fv, spine, env)
            }
            var args: [MarValue] = []
            args.reserveCapacity(spine.count)
            for e in spine.reversed() { args.append(try eval(e, env)) }
            return try applyMany(fv, args)

        case .binop(let op, let left, let right):
            let l = try eval(left, env)
            // `&&` and `||` SHORT-CIRCUIT: when the left operand already decides
            // the answer, the right one is never evaluated. Mirrors evalAt in
            // internal/runtime/eval.go and evalExpr in runtime.js, and it has to
            // happen HERE, before the right operand is evaluated below.
            //
            // Not an optimisation. Mar is pure but not total, so an operand can
            // fail: `n < 1 && 9007199254740991 + n > 0` used to overflow with the
            // left side already False. On this runtime the second failure mode
            // bites hardest -- a recursion guarded by `depth < 80 && walk t > 0`
            // used to spend a stack that only holds about 85 Mar frames, so the
            // guard the author wrote was the thing being ignored.
            if op == "&&" || op == "||" {
                guard case .bool(let a) = l else {
                    throw MarRuntimeError.internalError("an operand of `\(op)` evaluated to something that is not a Bool")
                }
                if op == "&&" && !a { return .bool(false) }
                if op == "||" && a { return .bool(true) }
                let rv = try eval(right, env)
                guard case .bool(let b) = rv else {
                    throw MarRuntimeError.internalError("an operand of `\(op)` evaluated to something that is not a Bool")
                }
                return .bool(b)
            }
            let r = try eval(right, env)
            // Fast paths for the hot operators: skip the env-chain lookup
            // (which hashes the operator string once per frame of the
            // scope chain) and the whole MarFn application machinery.
            // Each arm reproduces its native's semantics EXACTLY
            // (MarBuiltins.swift); operand shapes not handled here fall
            // through to the generic path so coercions keep working.
            switch op {
            case "+":
                if case .int(let a) = l, case .int(let b) = r { return .int(try MarInt.add(a, b)) }
                if case .decimal(let a) = l, case .decimal(let b) = r { return .decimal(try DecMath.decAdd(a, b)) }
            case "-":
                if case .int(let a) = l, case .int(let b) = r { return .int(try MarInt.sub(a, b)) }
                if case .decimal(let a) = l, case .decimal(let b) = r { return .decimal(try DecMath.decSub(a, b)) }
            case "*":
                if case .int(let a) = l, case .int(let b) = r { return .int(try MarInt.mul(a, b)) }
                if case .decimal(let a) = l, case .decimal(let b) = r { return .decimal(try DecMath.decMul(a, b)) }
            case "//": if case .int(let a) = l, case .int(let b) = r { return .int(b == 0 ? 0 : a / b) }
            case "/": if case .decimal(let a) = l, case .decimal(let b) = r { return .division(num: a, den: b) }
            case "==": return .bool(l.equalsMar(r))
            case "/=": return .bool(!l.equalsMar(r))
            case "<":  return .bool(l.compareMar(r) < 0)
            case ">":  return .bool(l.compareMar(r) > 0)
            case "<=": return .bool(l.compareMar(r) <= 0)
            case ">=": return .bool(l.compareMar(r) >= 0)
            // no "&&" / "||" arms: both returned above, before `r` existed.
            case "++":
                if case .string(let a) = l, case .string(let b) = r { return .string(a + b) }
                if case .list(let a) = l, case .list(let b) = r { return .list(a + b) }
            case "::": if case .list(let tail) = r { return .list([l] + tail) }
            case "|>": return try apply(r, l)
            case "<|": return try apply(l, r)
            default: break
            }
            guard let opFn = env.lookup(op) else {
                throw MarRuntimeError.unboundName("operator \(op)")
            }
            return try applyMany(opFn, [l, r])

        case .lambda(let params, let body):
            let names = try params.map { p -> String in
                switch p {
                case .var(let n):  return n
                case .wildcard:    return "__wild"
                default:
                    throw MarRuntimeError.internalError("a lambda parameter is not a name or `_`")
                }
            }
            return .fn(MarFn.closure(params: names, body: body, env: env))

        case .ifExpr(let cond, let thenE, let elseE):
            let c = try eval(cond, env)
            if case .bool(true) = c {
                return try eval(thenE, env)
            }
            return try eval(elseE, env)

        case .letExpr(let bindings, let body):
            return try eval(body, try letScope(bindings, env))

        case .tuple(let xs):
            return .tuple(try xs.map { try eval($0, env) })

        case .list(let xs):
            return .list(try xs.map { try eval($0, env) })

        case .record(let fields, let order):
            var fs: [String: MarValue] = [:]
            fs.reserveCapacity(fields.count)
            for f in fields {
                fs[f.name] = try eval(f.value, env)
            }
            return .record(fields: fs, order: order)

        case .recordUpdate(let recordE, let fields):
            let base = try eval(recordE, env)
            guard case .record(let baseFs, let baseOrder) = base else {
                throw MarRuntimeError.typeMismatch(expected: "record", got: typeOf(base))
            }
            var fs = baseFs
            for f in fields {
                fs[f.name] = try eval(f.value, env)
            }
            return .record(fields: fs, order: baseOrder)

        // A missing field THROWS. It used to fall back to `.unit`, which was
        // the worst of the three runtimes: a record without the field kept
        // running and carried a wrong value forward, silently, with nothing
        // to point at. The typechecker makes this unreachable for records
        // that came from this program's types, so if it fires, a record
        // arrived from outside them and that is worth stopping for.
        case .fieldAccess(let recordE, let field):
            let r = try eval(recordE, env)
            guard case .record(let fs, let order) = r else {
                throw MarRuntimeError.typeMismatch(expected: "record", got: typeOf(r))
            }
            guard let v = fs[field] else { throw Eval.missingField(field, fs, order) }
            return v

        case .fieldAccessor(let field):
            return .fn(MarFn.native(1) { args in
                guard case .record(let fs, let order) = args[0] else {
                    throw MarRuntimeError.typeMismatch(expected: "record", got: typeOf(args[0]))
                }
                guard let v = fs[field] else { throw Eval.missingField(field, fs, order) }
                return v
            })

        case .caseExpr(let subject, let branches):
            let subj = try eval(subject, env)
            for br in branches {
                var bag: [EnvBinding] = []
                if matchInto(br.pattern, subj, &bag) {
                    // Tag-only patterns (the common Msg dispatch) bind
                    // nothing: evaluate the body in the current env
                    // instead of pushing an empty frame every lookup in
                    // the body would have to walk through.
                    if bag.isEmpty { return try eval(br.body, env) }
                    return try eval(br.body, Env(parent: env, adopting: bag))
                }
            }
            throw MarRuntimeError.noMatch
        }
    }

    /// The scope a `let` body runs in: each binding evaluated in order, in the
    /// scope the ones before it made.
    private static func letScope(_ bindings: [LetBinding], _ env: Env) throws -> Env {
        var cur = env
        for b in bindings {
            let v = try eval(b.body, cur)
            var bag: [EnvBinding] = []
            if matchInto(b.pattern, v, &bag), !bag.isEmpty {
                cur = Env(parent: cur, adopting: bag)
            }
        }
        return cur
    }

    /// What a function body evaluates to: its value, or, for a call the body
    /// makes to its own function in tail position with every argument that
    /// function takes, every parameter's value for the next round.
    enum BodyStep {
        case value(MarValue)
        case again([MarValue])
    }

    /// Evaluates the body of `selfFn`, or a part of it in tail position: the
    /// body itself, a branch of an `if` or a `case` there, the body of a `let`
    /// there. A call there that `selfFn` makes to itself, with every argument
    /// it takes, does not run: it comes back as `.again`, and runBody binds
    /// the new arguments and evaluates the body again. So a function that
    /// recurses only in tail position runs in constant stack and never
    /// reaches maxCallDepth, as in Elm, which turns the same calls into a
    /// loop. Like Elm, only a call to the function itself: a tail call to
    /// another function is an ordinary call. Same rule as evalTail in
    /// internal/runtime/eval.go and callsItself in runtime.js.
    ///
    /// Everything else evaluates as `eval` would.
    static func evalBody(_ expr: Expr, _ env: Env, _ selfFn: MarFn) throws -> BodyStep {
        if stackPosition() < stackFloor {
            throw tooMuchRecursion()
        }
        switch expr {
        case .ifExpr(let cond, let thenE, let elseE):
            if case .bool(true) = try eval(cond, env) {
                return try evalBody(thenE, env, selfFn)
            }
            return try evalBody(elseE, env, selfFn)

        case .letExpr(let bindings, let body):
            return try evalBody(body, try letScope(bindings, env), selfFn)

        case .caseExpr(let subject, let branches):
            let subj = try eval(subject, env)
            for br in branches {
                var bag: [EnvBinding] = []
                if matchInto(br.pattern, subj, &bag) {
                    return try evalBody(br.body, bag.isEmpty ? env : Env(parent: env, adopting: bag), selfFn)
                }
            }
            throw MarRuntimeError.noMatch

        case .app:
            // Same order as eval's: the function, then the arguments left to
            // right, and a call with more arguments than its function takes
            // goes to overApply. That call is never a tail call: the
            // function's own call is not the last thing the body does.
            var spine: [Expr] = []
            spine.reserveCapacity(8)
            var head = expr
            while case .app(let f, let a) = head {
                spine.append(a)
                head = f
            }
            let fv = try eval(head, env)
            guard case .fn(let f) = fv, f.arity - f.applied.count >= spine.count else {
                return .value(try overApply(fv, spine, env))
            }
            var args: [MarValue] = []
            args.reserveCapacity(spine.count)
            for e in spine.reversed() { args.append(try eval(e, env)) }
            if f === selfFn, f.applied.count + args.count == f.arity {
                return .again(f.applied + args)
            }
            return .value(args.count == 1 ? try apply(fv, args[0]) : try applyMany(fv, args))

        default:
            return .value(try eval(expr, env))
        }
    }

    /// How many times in a row a function may call itself in tail position.
    /// Those calls spend no stack, so maxCallDepth never sees them, and
    /// without a count a loop that never reaches its base case would freeze
    /// the app. Elm has no such count. The same number as MaxTailRounds on the
    /// server and MAX_TAIL_ROUNDS in the browser.
    static let maxTailRounds = 1_000_000

    /// Runs a closure's body from its first frame, going around again for
    /// every call it makes to itself in tail position (evalBody).
    @inline(__always)
    private static func runBody(_ f: MarFn, _ params: [String], _ body: Expr, _ fnEnv: Env, _ first: Env) throws -> MarValue {
        var frame = first
        var rounds = 0
        while true {
            switch try evalBody(body, frame, f) {
            case .value(let v):
                return v
            case .again(let args):
                rounds += 1
                if rounds > maxTailRounds {
                    throw MarRuntimeError.message(
                        "too much recursion: a function called itself in tail position more than "
                            + "\(maxTailRounds) times in a row, without reaching a base case")
                }
                var bound: [EnvBinding] = []
                bound.reserveCapacity(args.count)
                for (p, v) in zip(params, args) { bound.append(EnvBinding(name: p, value: v)) }
                frame = Env(parent: fnEnv, adopting: bound)
            }
        }
    }

    /// Looks a name up either by `Module.name` (qualified) or, if that
    /// fails, by the bare name. Mirrors how the JS interpreter falls
    /// back so `import UI exposing (form)` works AND fully
    /// qualified `UI.form` keeps working.
    private static func lookupQualified(env: Env, key: String, name: String) throws -> MarValue {
        if !key.isEmpty {
            if let v = env.lookup(key) { return v }
        }
        if let v = env.lookup(name) { return v }
        throw MarRuntimeError.unboundName(key.isEmpty ? name : key)
    }

    // MARK: - Function application

    /// Applies a function to one argument with currying. Kept as the
    /// single-argument entry point for taggers, List callbacks, etc.
    /// The exactly-saturating closure case runs WITHOUT building the
    /// one-element argument array `applyMany` would need: List.map /
    /// List.foldl call their user lambda once per element, so on a
    /// canvas frame this path fires millions of times.
    static func apply(_ fn: MarValue, _ arg: MarValue) throws -> MarValue {
        guard case .fn(let f) = fn else {
            throw MarRuntimeError.applyOnNonFunction
        }
        if f.applied.count + 1 == f.arity, f.native == nil,
           let params = f.params, let body = f.body, let fnEnv = f.env {
            var bound: [EnvBinding] = []
            bound.reserveCapacity(f.arity)
            for (p, v) in zip(params, f.applied) { bound.append(EnvBinding(name: p, value: v)) }
            bound.append(EnvBinding(name: params[f.applied.count], value: arg))
            let frame = Env(parent: fnEnv, adopting: bound)
            return try inCallFrame { try runBody(f, params, body, fnEnv, frame) }
        }
        return try applyMany(fn, [arg])
    }

    /// Applies `fn` to the arguments written after it when there are more
    /// of them than it takes, so a call partway through returns the function
    /// the rest go to. `spine` holds them last to first, as the `.app` cases
    /// collect them.
    ///
    /// The order is the nested form's, `((f a) b) c`: the function is called
    /// the moment it has every argument it takes, BEFORE the arguments after
    /// it are evaluated. Mar is pure but not total, so that is observable:
    /// when the call `f a` and the argument `b` both fail, the failure
    /// reported is the call's. Same order as evalApp in
    /// internal/runtime/eval.go and evalApp in runtime.js.
    ///
    /// Not inlined: `eval` is the recursive frame every node pays for, and a
    /// call written with more arguments than its function takes is rare.
    @inline(never)
    static func overApply(_ fn: MarValue, _ spine: [Expr], _ env: Env) throws -> MarValue {
        var cur = fn
        var next = spine.count
        while next > 0 {
            // Something that is not a function takes one argument here, so
            // that argument is evaluated before apply refuses it, as on the
            // server and in the browser.
            var take = 1
            if case .fn(let f) = cur {
                take = max(1, min(f.arity - f.applied.count, next))
            }
            if take == 1 {
                next -= 1
                let arg = try eval(spine[next], env)
                cur = try apply(cur, arg)
                continue
            }
            var args: [MarValue] = []
            args.reserveCapacity(take)
            for _ in 0 ..< take {
                next -= 1
                args.append(try eval(spine[next], env))
            }
            cur = try applyMany(cur, args)
        }
        return cur
    }

    /// Applies a function to N arguments at once. When the arguments
    /// saturate the arity, the call runs directly: no intermediate
    /// partial MarFns, no per-step `applied` array copies, and ONE Env
    /// frame for all params instead of a chain link per param (every
    /// lookup in the body walks that chain, so shorter is faster).
    /// Under-application still materializes a single partial carrying
    /// everything applied so far; over-application (a call returning
    /// another function) loops to feed the remaining args. Semantics
    /// mirror the JS runtime's one-at-a-time `apply` exactly.
    static func applyMany(_ fn: MarValue, _ args: [MarValue]) throws -> MarValue {
        var fv = fn
        var i = 0
        while i < args.count {
            guard case .fn(let f) = fv else {
                throw MarRuntimeError.applyOnNonFunction
            }
            let need = f.arity - f.applied.count
            if args.count - i >= need {
                // Saturated: run the native or the body directly.
                if let native = f.native {
                    if f.applied.isEmpty && i == 0 && need == args.count {
                        // Whole-call fast path: the args array IS the
                        // native's argument list: no copy.
                        fv = try native(args)
                    } else {
                        var all = f.applied
                        all.reserveCapacity(f.arity)
                        all.append(contentsOf: args[i ..< i + need])
                        fv = try native(all)
                    }
                } else {
                    guard let params = f.params, let body = f.body, let fnEnv = f.env else {
                        throw MarRuntimeError.internalError("a closure carries a body that is not an expression")
                    }
                    // Gather the params into one buffer sized once, which
                    // the frame adopts; params of one call are distinct.
                    var bound: [EnvBinding] = []
                    bound.reserveCapacity(f.arity)
                    for (p, v) in zip(params, f.applied) { bound.append(EnvBinding(name: p, value: v)) }
                    var j = 0
                    while j < need {
                        bound.append(EnvBinding(name: params[f.applied.count + j], value: args[i + j]))
                        j += 1
                    }
                    let frame = Env(parent: fnEnv, adopting: bound)
                    fv = try inCallFrame { try runBody(f, params, body, fnEnv, frame) }
                }
                i += need
            } else {
                // Partial: one MarFn remembering everything applied so far.
                fv = .fn(MarFn(arity: f.arity,
                               applied: f.applied + args[i...],
                               params: f.params,
                               body: f.body,
                               env: f.env,
                               native: f.native))
                i = args.count
            }
        }
        return fv
    }

    // MARK: - Pattern matching

    /// Tries to match a pattern against a value, populating `bag`
    /// with bindings. Returns true on success. Mirrors `matchInto`
    /// in runtime.js. The bag is a flat pair list (not a Dictionary):
    /// one pattern's variables are distinct by construction, an empty
    /// array literal allocates nothing on the (common) tag-only match,
    /// and the caller adopts the pairs into an Env frame without
    /// re-hashing anything.
    static func matchInto(_ pat: Pat, _ v: MarValue, _ bag: inout [EnvBinding]) -> Bool {
        switch pat {
        case .wildcard:
            return true
        case .var(let name):
            bag.append(EnvBinding(name: name, value: v))
            return true
        case .int(let i):
            if case .int(let n) = v, n == i { return true }
            return false
        case .string(let s):
            // By scalar, as `==` compares (ADR 0038 clause 4). Swift's own ==
            // is canonical equivalence, which would let a precomposed literal
            // match the combining spelling that `==` calls a different String.
            if case .string(let str) = v, str.utf8.elementsEqual(s.utf8) { return true }
            return false
        case .char(let c):
            if case .char(let other) = v, other == c { return true }
            return false
        case .unit:
            if case .unit = v { return true }
            return false
        case .ctor(let name, let args):
            // True and False are the constructors of Bool to the checker,
            // and a Bool is a `.bool` here, not a `.ctor`. No user type may
            // declare a constructor with either name, so a Bool is the only
            // value one of these patterns meets.
            if case .bool(let b) = v {
                return args.isEmpty && name == (b ? "True" : "False")
            }
            guard case .ctor(let tag, let vargs) = v,
                  tag == name,
                  vargs.count == args.count else { return false }
            for (sp, sv) in zip(args, vargs) where !matchInto(sp, sv, &bag) {
                return false
            }
            return true
        case .tuple(let members):
            guard case .tuple(let xs) = v, xs.count == members.count else { return false }
            for (sp, sv) in zip(members, xs) where !matchInto(sp, sv, &bag) {
                return false
            }
            return true
        case .list(let elements):
            guard case .list(let xs) = v, xs.count == elements.count else { return false }
            for (sp, sv) in zip(elements, xs) where !matchInto(sp, sv, &bag) {
                return false
            }
            return true
        case .cons(let head, let tail):
            guard case .list(let xs) = v, !xs.isEmpty else { return false }
            return matchCons(head, tail, xs[...], &bag)
        case .record(let fields):
            // `{ f1, f2 }`: bind each listed field's value. Partial
            // match: extra fields on the value are silently ignored.
            // Typecheck has already verified every listed field
            // exists on the value's type, so a missing field here is
            // a typechecker bug → return false rather than crashing.
            guard case .record(let recFields, _) = v else { return false }
            for fname in fields {
                guard let fv = recFields[fname] else { return false }
                bag.append(EnvBinding(name: fname, value: fv))
            }
            return true
        }
    }

    /// `head :: tail` against the non-empty `xs`. The rest of the list is
    /// copied into a new list only for a tail pattern that binds or inspects
    /// it as a whole: `_` takes it as it is, and a nested `::` goes on
    /// matching inside the same storage.
    private static func matchCons(_ head: Pat, _ tail: Pat, _ xs: ArraySlice<MarValue>, _ bag: inout [EnvBinding]) -> Bool {
        if !matchInto(head, xs[xs.startIndex], &bag) { return false }
        let rest = xs.dropFirst()
        switch tail {
        case .wildcard:
            return true
        case .cons(let h, let t):
            guard !rest.isEmpty else { return false }
            return matchCons(h, t, rest, &bag)
        default:
            return matchInto(tail, .list(Array(rest)), &bag)
        }
    }

    // MARK: - Helpers

    /// nonisolated: naming a value's type is a pure switch over the value,
    /// and it is reached from pure code -- Dict's ordering, compareMar's
    /// mismatch message. Isolating it would have pushed @MainActor into data
    /// structures that touch no state at all, which is isolation spreading
    /// rather than isolation describing. The state is what needs the actor.
    nonisolated static func typeOf(_ v: MarValue) -> String {
        switch v {
        case .int: return "Int"
        case .decimal: return "Decimal"
        case .division: return "Decimal.Division"
        case .string: return "String"
        case .bool: return "Bool"
        case .unit: return "Unit"
        case .duration: return "Duration"
        case .angle: return "Angle"
        case .time: return "Time"
        case .date: return "Date"
        case .list: return "List"
        case .tuple: return "Tuple"
        case .record: return "Record"
        case .ctor(let tag, _): return "Ctor(\(tag))"
        case .char: return "Char"
        case .dict: return "Dict"
        case .set: return "Set"
        case .fn: return "Function"
        case .view: return "View"
        case .effect: return "Effect"
        }
    }
}
