// All the natively-implemented mar functions the user code can call.
// One-to-one port of `makeBuiltinEnv` in internal/jsserve/runtime.js.
//
// Two naming conventions register every builtin: the snake/camel name
// the parser desugars qualified calls into (`stringFromInt`,
// `navigationStack`, ...) and the dotted name a user can also write
// directly (`String.fromInt`, `UI.navigationStack`). Same value, two keys.

import Foundation

// This file is the iOS runtime's dispatch table: one entry per Mar builtin,
// grouped by MARK sections. Its length and branch count are the size of the
// standard library, not a function that grew, so the length and complexity
// rules are off for the file rather than silenced per declaration.
// swiftlint:disable file_length
// swiftlint:disable type_body_length function_body_length cyclomatic_complexity
enum MarBuiltins {

    /// makeEnv defines every runtime builtin in one place, organized
    /// by section markers. The length is intentional: this is the
    /// dispatch table for the language; splitting it would scatter
    /// related entries.
    ///
    /// @MainActor: building the environment builds Mar functions, and a Mar
    /// function runs on the main actor. Without it every value this function
    /// hands to a builtin closure -- a Calendar, a comparison, a fold -- was
    /// captured across an isolation boundary, which Swift 6 reports as
    /// "sending ... risks causing data races". Installing happens once, at
    /// load, on main.
    @MainActor
    static func makeEnv() -> Env {
        let env = Env(parent: nil)

        // MARK: Booleans / Maybe / Result / Order
        //
        // Order (LT/EQ/GT) is the three-way comparison result returned
        // by List.sortWith comparators. Same convention as Elm: using
        // a named sum type beats raw -1/0/1 Ints because the call site
        // reads as "compareName a b -> LT" instead of "-> -1".
        env.define("True",  .bool(true))
        env.define("False", .bool(false))
        env.define("Nothing", .ctor(tag: "Nothing", args: []))
        env.define("Just",  .fn(MarFn.native(1) { .ctor(tag: "Just", args: $0) }))
        env.define("Ok",    .fn(MarFn.native(1) { .ctor(tag: "Ok",   args: $0) }))
        env.define("Err",   .fn(MarFn.native(1) { .ctor(tag: "Err",  args: $0) }))
        env.define("LT",    .ctor(tag: "LT", args: []))
        env.define("EQ",    .ctor(tag: "EQ", args: []))
        env.define("GT",    .ctor(tag: "GT", args: []))

        // HTTP Method constructors: the verbs passed to Service.declare.
        // Bare nullary ctors like LT/EQ/GT; Service.declare reads the tag
        // off the chosen one to record the contract's verb. Mirrors the
        // Go runtime (Method ctors) and JS (`def('GET', VCtor('GET'))`).
        env.define("GET",    .ctor(tag: "GET",    args: []))
        env.define("POST",   .ctor(tag: "POST",   args: []))
        env.define("PUT",    .ctor(tag: "PUT",    args: []))
        env.define("PATCH",  .ctor(tag: "PATCH",  args: []))
        env.define("DELETE", .ctor(tag: "DELETE", args: []))

        // Service.Error constructors: the transport failure a Service.call
        // delivers in its Err. MarHTTP builds these directly. The
        // Service.Error and Auth outcome constructors themselves come from
        // the generated registry (MarBuiltinCtors.swift). Keep the
        // errorToString messages identical to Go and JS.
        let serviceErrorToString = MarFn.native(1) { args -> MarValue in
            guard case let .ctor(tag, cargs) = args[0] else { return .string("") }
            switch tag {
            case "Offline": return .string("Can't reach the server. Check your connection and try again.")
            case "Unauthorized": return .string("Your session has expired. Please sign in again.")
            case "RateLimited": return .string("Too many requests. Wait a moment and try again.")
            case "ServerError":
                if case let .string(s)? = cargs.first { return .string(s) }
                return .string("")
            default: return .string(tag)
            }
        }
        env.define("serviceErrorToString", .fn(serviceErrorToString))
        env.define("Service.errorToString", .fn(serviceErrorToString))

        // MARK: Arithmetic, `+ - *` close over both Int and Decimal
        // (the typechecker's `number` constraint guarantees the
        // operands agree); matches runtime.js and the Go runtime.
        env.define("+", .fn(MarFn.native(2) { args in
            if case .decimal(let a) = args[0], case .decimal(let b) = args[1] {
                return .decimal(try DecMath.decAdd(a, b))
            }
            return .int(try MarInt.add(asInt(args[0]), asInt(args[1])))
        }))
        env.define("-", .fn(MarFn.native(2) { args in
            if case .decimal(let a) = args[0], case .decimal(let b) = args[1] {
                return .decimal(try DecMath.decSub(a, b))
            }
            return .int(try MarInt.sub(asInt(args[0]), asInt(args[1])))
        }))
        env.define("*", .fn(MarFn.native(2) { args in
            if case .decimal(let a) = args[0], case .decimal(let b) = args[1] {
                return .decimal(try DecMath.decMul(a, b))
            }
            return .int(try MarInt.mul(asInt(args[0]), asInt(args[1])))
        }))
        // `//`, truncating Int division, total: /0 yields 0 on every runtime.
        env.define("//", .fn(MarFn.native(2) { args in
            let b = asInt(args[1])
            return .int(b == 0 ? 0 : asInt(args[0]) / b)
        }))
        // `/`: Decimal-only; produces the inert exact quotient,
        // resolved only by Decimal.rounded / exact / withRemainder.
        env.define("/", .fn(MarFn.native(2) { args in
            guard case .decimal(let a) = args[0], case .decimal(let b) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "Decimal", got: Eval.typeOf(args[0]))
            }
            return .division(num: a, den: b)
        }))

        // MARK: Comparison
        env.define("==", .fn(MarFn.native(2) { args in .bool(args[0].equalsMar(args[1])) }))
        env.define("/=", .fn(MarFn.native(2) { args in .bool(!args[0].equalsMar(args[1])) }))
        env.define("<",  .fn(MarFn.native(2) { args in .bool(args[0].compareMar(args[1]) <  0) }))
        env.define(">",  .fn(MarFn.native(2) { args in .bool(args[0].compareMar(args[1]) >  0) }))
        env.define("<=", .fn(MarFn.native(2) { args in .bool(args[0].compareMar(args[1]) <= 0) }))
        env.define(">=", .fn(MarFn.native(2) { args in .bool(args[0].compareMar(args[1]) >= 0) }))

        // always : a -> b -> a, Elm's Basics.always (constant function).
        env.define("always", .fn(MarFn.native(2) { args in args[0] }))

        // MARK: Logic
        env.define("&&", .fn(MarFn.native(2) { args in .bool(asBool(args[0]) && asBool(args[1])) }))
        env.define("||", .fn(MarFn.native(2) { args in .bool(asBool(args[0]) || asBool(args[1])) }))
        // not : Bool -> Bool, Elm's Basics.not. Mar has no prefix operator,
        // so negation is an ordinary function.
        env.define("not", .fn(MarFn.native(1) { args in .bool(!asBool(args[0])) }))

        // The BARE builtin constructors -- Pointer's Coarse / Fine and
        // CanvasMode's Pixelated / Crisp. The qualified ones come from the
        // generated MarBuiltinCtors.swift; these four have no module, so they
        // fall outside that generator and used to be registered inside
        // MarInput and MarCanvas, which import SwiftUI, UIKit and
        // GameController.
        //
        // A data constructor is not a UI concern, and the import put these out
        // of reach of everything that runs without a screen: the offline core
        // answered `unbound name: Coarse` for a program that only asks whether
        // a Device is touch-only, which is a pure function of a record.
        env.define("Coarse",    .ctor(tag: "Coarse", args: []))
        env.define("Fine",      .ctor(tag: "Fine", args: []))
        env.define("Pixelated", .ctor(tag: "Pixelated", args: []))
        env.define("Crisp",     .ctor(tag: "Crisp", args: []))

        // Device.touchOnly / canHover: pure readings off a Device record, and
        // here for the same reason. Only the SOURCE of the record is the
        // host's matchMedia; the logic is a function anyone can call, and the
        // Go runtime's comment says it mirrors the JS -- which nothing checked
        // while it sat behind an import of SwiftUI.
        func deviceBool(_ v: MarValue, _ k: String) -> Bool {
            if case .record(let f, _) = v, case .bool(let b)? = f[k] { return b }
            return false
        }
        env.defineFn("deviceTouchOnly", "Device.touchOnly", 1) { a in
            let coarse: Bool = {
                if case .record(let f, _) = a[0], case .ctor(let t, _)? = f["pointer"] {
                    return t == "Coarse"
                }
                return false
            }()
            return .bool(coarse && !deviceBool(a[0], "anyFine") && !deviceBool(a[0], "supportsHover"))
        }
        env.defineFn("deviceCanHover", "Device.canHover", 1) { a in
            .bool(deviceBool(a[0], "supportsHover"))
        }

        // The numeric kit, bare and Elm-named. max/min/clamp go through
        // compareMar, the same ordering `<` uses, so Comparable is one
        // definition of order across Int, Decimal, String and Char.
        env.define("max", .fn(MarFn.native(2) { args in
            args[0].compareMar(args[1]) >= 0 ? args[0] : args[1]
        }))
        env.define("min", .fn(MarFn.native(2) { args in
            args[0].compareMar(args[1]) <= 0 ? args[0] : args[1]
        }))
        // clamp low high x. Crossed bounds pin to low: the caller's bug, but
        // total either way.
        env.define("clamp", .fn(MarFn.native(3) { args in
            let low = args[0], high = args[1], x = args[2]
            if x.compareMar(low) <= 0 { return low }
            if x.compareMar(high) >= 0 { return high }
            return x
        }))
        env.define("abs", .fn(MarFn.native(1) { args in
            if case .decimal(var d) = args[0] {
                d.negative = false
                return .decimal(d)
            }
            let n = asInt(args[0])
            return .int(n < 0 ? -n : n)
        }))
        // modBy takes the DIVISOR's sign (floor modulo), remainderBy the
        // DIVIDEND's (truncated, in step with `//`). Both total at 0.
        env.define("modBy", .fn(MarFn.native(2) { args in
            let d = asInt(args[0]), n = asInt(args[1])
            if d == 0 { return .int(0) }
            var r = n % d
            if r != 0 && ((r < 0) != (d < 0)) { r += d }
            return .int(r)
        }))
        env.define("remainderBy", .fn(MarFn.native(2) { args in
            let d = asInt(args[0]), n = asInt(args[1])
            return .int(d == 0 ? 0 : n % d)
        }))

        // MARK: Append (string + list, polymorphic)
        env.define("++", .fn(MarFn.native(2) { args in
            switch (args[0], args[1]) {
            case (.string(let a), .string(let b)): return .string(a + b)
            case (.list(let a), .list(let b)):     return .list(a + b)
            default: throw MarRuntimeError.message("++: unsupported operand types")
            }
        }))

        // MARK: Cons
        env.define("::", .fn(MarFn.native(2) { args in
            guard case .list(let tail) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[1]))
            }
            return .list([args[0]] + tail)
        }))

        // MARK: Pipes
        env.define("|>", .fn(MarFn.native(2) { args in try Eval.apply(args[1], args[0]) }))
        env.define("<|", .fn(MarFn.native(2) { args in try Eval.apply(args[0], args[1]) }))

        // MARK: Decimal stdlib, semantics match internal/runtime/
        // decimal.go and runtime.js exactly (conformance vectors in
        // decimal_test.go are the contract).
        func asDec(_ v: MarValue, _ op: String) throws -> MarDec {
            if case .decimal(let d) = v { return d }
            throw MarRuntimeError.message("\(op): expected Decimal")
        }
        func asDiv(_ v: MarValue, _ op: String) throws -> (MarDec, MarDec) {
            if case .division(let n, let d) = v { return (n, d) }
            throw MarRuntimeError.message("\(op): expected a Decimal division (a / b)")
        }
        env.define("decimalZero", .decimal(MarDec.zero))
        env.define("Decimal.zero", .decimal(MarDec.zero))

        let decimalFromInt = MarFn.native(1) { args in .decimal(MarDec.fromInt(asInt(args[0]))) }
        env.define("decimalFromInt", .fn(decimalFromInt))
        env.define("Decimal.fromInt", .fn(decimalFromInt))

        let decimalFromCents = MarFn.native(1) { args in
            var d = MarDec.fromInt(asInt(args[0]))
            d.scale = 2
            return .decimal(d)
        }
        env.define("decimalFromCents", .fn(decimalFromCents))
        env.define("Decimal.fromCents", .fn(decimalFromCents))

        let decimalToCents = MarFn.native(1) { args in
            let d = try asDec(args[0], "Decimal.toCents")
            if d.scale > 2 {
                throw MarRuntimeError.message("Decimal.toCents: value has scale \(d.scale) (more than 2 places); round explicitly first with Decimal.toScale")
            }
            let r = try DecMath.decToScale(d, 2, "Down")
            guard let n = DecMath.toInt(r.digits, negative: r.negative) else {
                throw MarRuntimeError.message("Decimal.toCents: value does not fit an Int")
            }
            return .int(n)
        }
        env.define("decimalToCents", .fn(decimalToCents))
        env.define("Decimal.toCents", .fn(decimalToCents))

        let decimalTruncate = MarFn.native(1) { args in
            .int(try DecMath.decToInt(try asDec(args[0], "Decimal.truncate"), "Down"))
        }
        env.define("decimalTruncate", .fn(decimalTruncate))
        env.define("Decimal.truncate", .fn(decimalTruncate))

        let decimalRound = MarFn.native(1) { args in
            .int(try DecMath.decToInt(try asDec(args[0], "Decimal.round"), "HalfEven"))
        }
        env.define("decimalRound", .fn(decimalRound))
        env.define("Decimal.round", .fn(decimalRound))

        let decimalFloor = MarFn.native(1) { args in
            .int(try DecMath.decToInt(try asDec(args[0], "Decimal.floor"), "Floor"))
        }
        env.define("decimalFloor", .fn(decimalFloor))
        env.define("Decimal.floor", .fn(decimalFloor))

        let decimalCeiling = MarFn.native(1) { args in
            .int(try DecMath.decToInt(try asDec(args[0], "Decimal.ceiling"), "Ceiling"))
        }
        env.define("decimalCeiling", .fn(decimalCeiling))
        env.define("Decimal.ceiling", .fn(decimalCeiling))

        let decimalToIntWith = MarFn.native(2) { args in
            .int(try DecMath.decToInt(try asDec(args[1], "Decimal.toIntWith"), try DecMath.roundingTag(args[0])))
        }
        env.define("decimalToIntWith", .fn(decimalToIntWith))
        env.define("Decimal.toIntWith", .fn(decimalToIntWith))

        let decimalToScale = MarFn.native(3) { args in
            .decimal(try DecMath.decToScale(try asDec(args[2], "Decimal.toScale"), asInt(args[1]), try DecMath.roundingTag(args[0])))
        }
        env.define("decimalToScale", .fn(decimalToScale))
        env.define("Decimal.toScale", .fn(decimalToScale))

        let decimalAbs = MarFn.native(1) { args in
            var d = try asDec(args[0], "Decimal.abs")
            d.negative = false
            return .decimal(d)
        }
        env.define("decimalAbs", .fn(decimalAbs))
        env.define("Decimal.abs", .fn(decimalAbs))

        let decimalNegate = MarFn.native(1) { args in
            var d = try asDec(args[0], "Decimal.negate")
            d.negative = !d.negative && !d.isZero
            return .decimal(d)
        }
        env.define("decimalNegate", .fn(decimalNegate))
        env.define("Decimal.negate", .fn(decimalNegate))

        let decimalCompare = MarFn.native(2) { args in
            let c = DecMath.decCompare(try asDec(args[0], "Decimal.compare"), try asDec(args[1], "Decimal.compare"))
            return .ctor(tag: c < 0 ? "LT" : (c > 0 ? "GT" : "EQ"), args: [])
        }
        env.define("decimalCompare", .fn(decimalCompare))
        env.define("Decimal.compare", .fn(decimalCompare))

        let decimalFromString = MarFn.native(1) { args in
            guard let d = DecMath.parseDecimalString(asString(args[0])) else {
                return .ctor(tag: "Nothing", args: [])
            }
            return .ctor(tag: "Just", args: [.decimal(d)])
        }
        env.define("decimalFromString", .fn(decimalFromString))
        env.define("Decimal.fromString", .fn(decimalFromString))

        let decimalToString = MarFn.native(1) { args in
            .string(DecMath.decString(try asDec(args[0], "Decimal.toString")))
        }
        env.define("decimalToString", .fn(decimalToString))
        env.define("Decimal.toString", .fn(decimalToString))

        // Division resolvers: the ONLY exits from Decimal.Division,
        // and the only places rounding can happen.
        let decimalRounded = MarFn.native(3) { args in
            let mode = try DecMath.roundingTag(args[0])
            let scale = asInt(args[1])
            let (num, den) = try asDiv(args[2], "Decimal.rounded")
            if scale < 0 {
                throw MarRuntimeError.message("Decimal.rounded: negative scale \(scale)")
            }
            if scale > DecMath.maxDecimalPlaces { throw DecMath.errScaleArgument("Decimal.rounded", scale) }
            if den.isZero {
                // Total, matching Int's `//`: zero at the requested scale.
                return .decimal(MarDec(negative: false, digits: [0], scale: scale))
            }
            return .decimal(try DecMath.roundQuotient(num, den, scale, mode))
        }
        env.define("decimalRounded", .fn(decimalRounded))
        env.define("Decimal.rounded", .fn(decimalRounded))

        let decimalWithRemainder = MarFn.native(2) { args in
            let scale = asInt(args[0])
            let (num, den) = try asDiv(args[1], "Decimal.withRemainder")
            if scale < 0 {
                throw MarRuntimeError.message("Decimal.withRemainder: negative scale \(scale)")
            }
            if scale > DecMath.maxDecimalPlaces { throw DecMath.errScaleArgument("Decimal.withRemainder", scale) }
            let q: MarDec = den.isZero
                ? MarDec(negative: false, digits: [0], scale: scale)
                : try DecMath.roundQuotient(num, den, scale, "Down")
            // remainder = a - q*b, exactly, so q * b + r == a holds by
            // construction. q*b is not fitted on its own, and is formed from q
            // at n places (the zeros the fit took from a quotient over 34
            // digits put back), so the remainder carries max(scale a,
            // n + scale b) places, fitted (decimal.go says why).
            let qDigits = q.isZero ? q.digits : q.digits + [UInt8](repeating: 0, count: scale - q.scale)
            let qb = MarDec(negative: (q.negative != den.negative) && !q.isZero && !den.isZero,
                            digits: DecMath.mulAbs(qDigits, den.digits), scale: scale + den.scale)
            let r = try DecMath.remainderOf(num, qb)
            return .record(fields: ["quotient": .decimal(q), "remainder": .decimal(r)],
                           order: ["quotient", "remainder"])
        }
        env.define("decimalWithRemainder", .fn(decimalWithRemainder))
        env.define("Decimal.withRemainder", .fn(decimalWithRemainder))

        // MARK: String stdlib
        let stringFromInt = MarFn.native(1) { args in .string(String(asInt(args[0]))) }
        env.define("stringFromInt",   .fn(stringFromInt))
        env.define("String.fromInt",  .fn(stringFromInt))

        let stringLength = MarFn.native(1) { args in
            guard case .string(let s) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "String", got: Eval.typeOf(args[0]))
            }
            // A Mar String is a sequence of Unicode SCALAR VALUES (ADR
            // 0038). Not Swift's own `count`, which is grapheme clusters and
            // answers 1 for a Brazilian flag whose scalar count is 2.
            return .int(s.unicodeScalars.count)
        }
        env.define("stringLength",  .fn(stringLength))
        env.define("String.length", .fn(stringLength))

        // ---- scalar-exact search --------------------------------------
        // Every search below matches SCALARS, which is why none of them uses
        // Swift's own contains, hasPrefix, hasSuffix,
        // components(separatedBy:) or replacingOccurrences: those compare
        // with Unicode canonical equivalence, so a needle spelled with a
        // combining accent would be found inside a haystack spelled with a
        // precomposed one. A Mar String is a sequence of scalars and two
        // spellings are two strings. ADR 0038 clause 4.
        func scalarFind(_ hay: [Unicode.Scalar], _ pin: [Unicode.Scalar], from: Int) -> Int? {
            if pin.isEmpty { return from <= hay.count ? from : nil }
            var i = from
            while i + pin.count <= hay.count {
                if hay[i ..< i + pin.count].elementsEqual(pin) { return i }
                i += 1
            }
            return nil
        }

        // String.contains : String -> String -> Bool
        // First arg is the needle, second is the haystack:
        // pipe-friendly: `haystack |> String.contains "foo"`.
        let stringContains = MarFn.native(2) { args in
            guard case .string(let needle) = args[0],
                  case .string(let hay)    = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "String, String", got: Eval.typeOf(args[0]))
            }
            return .bool(scalarFind(Array(hay.unicodeScalars), Array(needle.unicodeScalars), from: 0) != nil)
        }
        env.define("stringContains",  .fn(stringContains))
        env.define("String.contains", .fn(stringContains))

        // String.startsWith : String -> String -> Bool
        // Same arg order: `s |> String.startsWith "prefix"`.
        let stringStartsWith = MarFn.native(2) { args in
            guard case .string(let prefix) = args[0],
                  case .string(let s)      = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "String, String", got: Eval.typeOf(args[0]))
            }
            let sv = Array(s.unicodeScalars), pv = Array(prefix.unicodeScalars)
            return .bool(pv.count <= sv.count && sv.prefix(pv.count).elementsEqual(pv))
        }
        env.define("stringStartsWith",  .fn(stringStartsWith))
        env.define("String.startsWith", .fn(stringStartsWith))

        // Case mapping goes through Foundation, not through Swift's own
        // String.uppercased()/lowercased(): the native ones skip Unicode's
        // CONDITIONAL rules, and would return a word-final capital sigma as
        // the medial form. NSString applies them. ADR 0038 clause 6.
        let stringToUpper = MarFn.native(1) { args in
            guard case .string(let s) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "String", got: Eval.typeOf(args[0]))
            }
            return .string((s as NSString).uppercased)
        }
        env.define("stringToUpper",  .fn(stringToUpper))
        env.define("String.toUpper", .fn(stringToUpper))

        let stringToLower = MarFn.native(1) { args in
            guard case .string(let s) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "String", got: Eval.typeOf(args[0]))
            }
            return .string((s as NSString).lowercased)
        }
        env.define("stringToLower",  .fn(stringToLower))
        env.define("String.toLower", .fn(stringToLower))

        // String.split : String -> String -> List String
        // First arg is the separator. Empty separator = list of single-
        // codepoint strings (matches the Go runtime's strings.Split).
        let stringSplit = MarFn.native(2) { args in
            guard case .string(let sep) = args[0],
                  case .string(let s)   = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "String, String", got: Eval.typeOf(args[0]))
            }
            let parts: [String]
            if sep.isEmpty {
                // Mirror strings.Split(s, ""): emit one element per
                // Unicode scalar so behaviour matches across runtimes.
                parts = s.unicodeScalars.map { String($0) }
            } else {
                let sv = Array(s.unicodeScalars), pv = Array(sep.unicodeScalars)
                var acc: [String] = []
                var at = 0
                while let hit = scalarFind(sv, pv, from: at) {
                    acc.append(String(String.UnicodeScalarView(sv[at ..< hit])))
                    at = hit + pv.count
                }
                acc.append(String(String.UnicodeScalarView(sv[at...])))
                parts = acc
            }
            return .list(parts.map { .string($0) })
        }
        env.define("stringSplit",  .fn(stringSplit))
        env.define("String.split", .fn(stringSplit))

        // String.join : String -> List String -> String
        let stringJoin = MarFn.native(2) { args in
            guard case .string(let sep) = args[0],
                  case .list(let xs)    = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "String, List String", got: Eval.typeOf(args[0]))
            }
            var parts: [String] = []
            parts.reserveCapacity(xs.count)
            for x in xs {
                guard case .string(let s) = x else {
                    throw MarRuntimeError.typeMismatch(expected: "String", got: Eval.typeOf(x))
                }
                parts.append(s)
            }
            return .string(parts.joined(separator: sep))
        }
        env.define("stringJoin",  .fn(stringJoin))
        env.define("String.join", .fn(stringJoin))

        // String.trim : String -> String, MarSpace removed from both ends.
        let stringTrim = MarFn.native(1) { args in
            guard case .string(let s) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "String", got: Eval.typeOf(args[0]))
            }
            return .string(MarSpace.trim(s))
        }
        env.define("stringTrim",  .fn(stringTrim))
        env.define("String.trim", .fn(stringTrim))

        // String.endsWith : String suffix -> String s -> Bool
        let stringEndsWith = MarFn.native(2) { args in
            guard case .string(let suf) = args[0], case .string(let s) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "String, String", got: Eval.typeOf(args[0]))
            }
            let sv = Array(s.unicodeScalars), fv = Array(suf.unicodeScalars)
            return .bool(fv.count <= sv.count && sv.suffix(fv.count).elementsEqual(fv))
        }
        env.define("stringEndsWith",  .fn(stringEndsWith))
        env.define("String.endsWith", .fn(stringEndsWith))

        // String.toInt : Maybe-returning parser, Nothing on any parse
        // failure. Int(_:) reads an optional sign and ASCII digits, nothing
        // else, which is what Go's strconv.ParseInt reads; MarSpace at either
        // end is read past first.
        let stringToInt = MarFn.native(1) { args in
            guard case .string(let s) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "String", got: Eval.typeOf(args[0]))
            }
            // A number too big to BE an Int is a parse failure like any other,
            // not an error: the type already says this text might not be a
            // number. Missing this check is what the conformance corpus caught
            //: the arithmetic was bounded and this was not.
            if let n = Int(MarSpace.trim(s)), MarInt.inRange(n) {
                return .ctor(tag: "Just", args: [.int(n)])
            }
            return .ctor(tag: "Nothing", args: [])
        }
        env.define("stringToInt",  .fn(stringToInt))
        env.define("String.toInt", .fn(stringToInt))

        // String.replace : needle -> replacement -> s -> String
        let stringReplace = MarFn.native(3) { args in
            guard case .string(let needle) = args[0],
                  case .string(let rep) = args[1],
                  case .string(let s) = args[2] else {
                throw MarRuntimeError.typeMismatch(expected: "String, String, String", got: Eval.typeOf(args[0]))
            }
            // join after . split before, so the empty needle has to agree
            // with this runtime's own String.split "".
            if needle.isEmpty {
                return .string(s.unicodeScalars.map { String($0) }.joined(separator: rep))
            }
            let sv = Array(s.unicodeScalars), nv = Array(needle.unicodeScalars)
            var out = ""
            var at = 0
            while let hit = scalarFind(sv, nv, from: at) {
                out += String(String.UnicodeScalarView(sv[at ..< hit])) + rep
                at = hit + nv.count
            }
            out += String(String.UnicodeScalarView(sv[at...]))
            return .string(out)
        }
        env.define("stringReplace",  .fn(stringReplace))
        env.define("String.replace", .fn(stringReplace))

        // String.repeat : Int -> String -> String
        let stringRepeat = MarFn.native(2) { args in
            guard case .int(let n) = args[0], case .string(let s) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "Int, String", got: Eval.typeOf(args[0]))
            }
            if n <= 0 { return .string("") }
            return .string(String(repeating: s, count: n))
        }
        env.define("stringRepeat",  .fn(stringRepeat))
        env.define("String.repeat", .fn(stringRepeat))

        // String.padLeft / padRight: pad with a Char (Elm-style).
        // Stays in sync with the Go/JS sides where `pad` is a single
        // scalar repeated to fill.
        func padString(_ s: String, _ width: Int, _ pad: Unicode.Scalar, _ left: Bool) -> String {
            // Measured in scalars, like String.length.
            let have = s.unicodeScalars.count
            if have >= width { return s }
            let need = width - have
            let filler = String(repeating: String(pad), count: need)
            return left ? filler + s : s + filler
        }

        let stringPadLeft = MarFn.native(3) { args in
            guard case .int(let w) = args[0],
                  case .char(let pad) = args[1],
                  case .string(let s) = args[2] else {
                throw MarRuntimeError.typeMismatch(expected: "Int, Char, String", got: Eval.typeOf(args[0]))
            }
            return .string(padString(s, w, pad, true))
        }
        env.define("stringPadLeft",  .fn(stringPadLeft))
        env.define("String.padLeft", .fn(stringPadLeft))

        let stringPadRight = MarFn.native(3) { args in
            guard case .int(let w) = args[0],
                  case .char(let pad) = args[1],
                  case .string(let s) = args[2] else {
                throw MarRuntimeError.typeMismatch(expected: "Int, Char, String", got: Eval.typeOf(args[0]))
            }
            return .string(padString(s, w, pad, false))
        }
        env.define("stringPadRight",  .fn(stringPadRight))
        env.define("String.padRight", .fn(stringPadRight))

        // String.indexes : needle -> s -> List Int, non-overlapping
        // positions of every occurrence, counted in SCALARS like every other
        // position in the language. ADR 0038 clause 3.
        let stringIndexes = MarFn.native(2) { args in
            guard case .string(let needle) = args[0], case .string(let s) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "String, String", got: Eval.typeOf(args[0]))
            }
            if needle.isEmpty { return .list([]) }
            var out: [MarValue] = []
            // Walk a position cursor through s, jumping past each
            // match. Counts UTF-16-style code units (NSString
            // semantics) to stay byte-compatible with the JS runtime.
            let hay = Array(s.unicodeScalars)
            let pin = Array(needle.unicodeScalars)
            var at = 0
            while let hit = scalarFind(hay, pin, from: at) {
                out.append(.int(hit))
                at = hit + pin.count
            }
            return .list(out)
        }
        env.define("stringIndexes",  .fn(stringIndexes))
        env.define("String.indexes", .fn(stringIndexes))

        // MARK: List stdlib
        let listLength = MarFn.native(1) { args in
            guard case .list(let xs) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[0]))
            }
            return .int(xs.count)
        }
        env.define("listLength",  .fn(listLength))
        env.define("List.length", .fn(listLength))

        let listMap = MarFn.native(2) { args in
            guard case .list(let xs) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[1]))
            }
            var out: [MarValue] = []
            out.reserveCapacity(xs.count)
            for x in xs { out.append(try Eval.apply(args[0], x)) }
            return .list(out)
        }
        env.define("listMap",  .fn(listMap))
        env.define("List.map", .fn(listMap))

        // listSum / listProduct : List number -> number. A non-empty list
        // settles its own type from the first element. The empty list has
        // nothing to inspect: a reference at Int reads this fold, whose
        // answer is `empty`, and any other reads numericFoldWith's, which the
        // checker hands the member's dictionary (ADR 0045). An Int fold adds
        // and multiplies through MarInt, so leaving the range of Int raises
        // the sentence `+` and `*` raise.
        let listSum = numericFold(DecMath.decAdd, MarInt.add, .int(0))
        env.define("listSum",  .fn(listSum))
        env.define("List.sum", .fn(listSum))
        // `$` keeps the name out of reach of a program's own definitions,
        // which would otherwise hide it (internal/stdnames/numdict.go).
        env.define("$listSumWith", .fn(numericFoldWith(DecMath.decAdd, MarInt.add, 0)))

        let listFilter = MarFn.native(2) { args in
            guard case .list(let xs) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[1]))
            }
            var out: [MarValue] = []
            for x in xs {
                if case .bool(true) = try Eval.apply(args[0], x) { out.append(x) }
            }
            return .list(out)
        }
        env.define("listFilter",  .fn(listFilter))
        env.define("List.filter", .fn(listFilter))

        // MARK: List.reverse
        // Returns a new reversed list, does not mutate the source.
        let listReverse = MarFn.native(1) { args in
            guard case .list(let xs) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[0]))
            }
            return .list(Array(xs.reversed()))
        }
        env.define("listReverse",  .fn(listReverse))
        env.define("List.reverse", .fn(listReverse))

        // List.foldl : (a -> b -> b) -> b -> List a -> b
        // Tight-loop fold; errors from the function abort the fold.
        let listFoldl = MarFn.native(3) { args in
            let fn = args[0]
            var acc = args[1]
            guard case .list(let xs) = args[2] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[2]))
            }
            for x in xs {
                acc = try Eval.applyMany(fn, [x, acc])
            }
            return acc
        }
        env.define("listFoldl",  .fn(listFoldl))
        env.define("List.foldl", .fn(listFoldl))

        // List.range : Int -> Int -> List Int, inclusive of both
        // endpoints; empty list when from > to (matches the Go runtime).
        let listRange = MarFn.native(2) { args in
            guard case .int(let from) = args[0],
                  case .int(let to)   = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "Int, Int", got: Eval.typeOf(args[0]))
            }
            if from > to {
                return .list([])
            }
            var out: [MarValue] = []
            out.reserveCapacity(to - from + 1)
            for i in from...to {
                out.append(.int(i))
            }
            return .list(out)
        }
        env.define("listRange",  .fn(listRange))
        env.define("List.range", .fn(listRange))

        // List.head : List a -> Maybe a
        let listHead = MarFn.native(1) { args in
            guard case .list(let xs) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[0]))
            }
            if let first = xs.first {
                return .ctor(tag: "Just", args: [first])
            }
            return .ctor(tag: "Nothing", args: [])
        }
        env.define("listHead",  .fn(listHead))
        env.define("List.head", .fn(listHead))

        // List.tail : List a -> Maybe (List a)
        // Nothing when the list is empty; Just (rest) otherwise.
        let listTail = MarFn.native(1) { args in
            guard case .list(let xs) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[0]))
            }
            if xs.isEmpty {
                return .ctor(tag: "Nothing", args: [])
            }
            return .ctor(tag: "Just", args: [.list(Array(xs.dropFirst()))])
        }
        env.define("listTail",  .fn(listTail))
        env.define("List.tail", .fn(listTail))

        let listIsEmpty = MarFn.native(1) { args in
            guard case .list(let xs) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[0]))
            }
            return .bool(xs.isEmpty)
        }
        env.define("listIsEmpty",  .fn(listIsEmpty))
        env.define("List.isEmpty", .fn(listIsEmpty))

        // List.concat : List (List a) -> List a
        let listConcat = MarFn.native(1) { args in
            guard case .list(let xs) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[0]))
            }
            var out: [MarValue] = []
            for x in xs {
                guard case .list(let inner) = x else {
                    throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(x))
                }
                out.append(contentsOf: inner)
            }
            return .list(out)
        }
        env.define("listConcat",  .fn(listConcat))
        env.define("List.concat", .fn(listConcat))

        // MARK: List.take / List.drop
        let listTake = MarFn.native(2) { args in
            guard case .int(let n) = args[0], case .list(let xs) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "Int, List", got: Eval.typeOf(args[0]))
            }
            if n <= 0 { return .list([]) }
            if n >= xs.count { return .list(xs) }
            return .list(Array(xs.prefix(n)))
        }
        env.define("listTake",  .fn(listTake))
        env.define("List.take", .fn(listTake))

        let listDrop = MarFn.native(2) { args in
            guard case .int(let n) = args[0], case .list(let xs) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "Int, List", got: Eval.typeOf(args[0]))
            }
            if n <= 0 { return .list(xs) }
            if n >= xs.count { return .list([]) }
            return .list(Array(xs.dropFirst(n)))
        }
        env.define("listDrop",  .fn(listDrop))
        env.define("List.drop", .fn(listDrop))

        // MARK: List.move, pure splice (from → to). Mirrors the Go
        // and JS impls: no-op on from == to or out-of-bounds indices
        // so stale Msgs (race between client and server where the
        // list shrunk) don't corrupt the data.
        let listMove = MarFn.native(3) { args in
            guard case .int(let from) = args[0], case .int(let to) = args[1], case .list(let xs) = args[2] else {
                throw MarRuntimeError.typeMismatch(expected: "Int, Int, List", got: Eval.typeOf(args[0]))
            }
            let n = xs.count
            if from == to || from < 0 || from >= n || to < 0 || to >= n { return .list(xs) }
            var out = xs
            let elt = out.remove(at: from)
            out.insert(elt, at: to)
            return .list(out)
        }
        env.define("listMove",  .fn(listMove))
        env.define("List.move", .fn(listMove))

        // MARK: List.member, structural equality.
        let listMember = MarFn.native(2) { args in
            guard case .list(let xs) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[1]))
            }
            for x in xs where args[0].equalsMar(x) { return .bool(true) }
            return .bool(false)
        }
        env.define("listMember",  .fn(listMember))
        env.define("List.member", .fn(listMember))

        // MARK: List.any / List.all, short-circuit.
        let listAny = MarFn.native(2) { args in
            guard case .list(let xs) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[1]))
            }
            for x in xs {
                if case .bool(true) = try Eval.apply(args[0], x) { return .bool(true) }
            }
            return .bool(false)
        }
        env.define("listAny",  .fn(listAny))
        env.define("List.any", .fn(listAny))

        let listAll = MarFn.native(2) { args in
            guard case .list(let xs) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[1]))
            }
            for x in xs {
                if case .bool(false) = try Eval.apply(args[0], x) { return .bool(false) }
            }
            return .bool(true)
        }
        env.define("listAll",  .fn(listAll))
        env.define("List.all", .fn(listAll))

        // MARK: List.foldr : (a -> b -> b) -> b -> List a -> b
        let listFoldr = MarFn.native(3) { args in
            var acc = args[1]
            guard case .list(let xs) = args[2] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[2]))
            }
            for x in xs.reversed() {
                acc = try Eval.applyMany(args[0], [x, acc])
            }
            return acc
        }
        env.define("listFoldr",  .fn(listFoldr))
        env.define("List.foldr", .fn(listFoldr))

        // MARK: List.indexedMap : (Int -> a -> b) -> List a -> List b
        let listIndexedMap = MarFn.native(2) { args in
            guard case .list(let xs) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[1]))
            }
            var out: [MarValue] = []
            out.reserveCapacity(xs.count)
            for (i, x) in xs.enumerated() {
                out.append(try Eval.applyMany(args[0], [.int(i), x]))
            }
            return .list(out)
        }
        env.define("listIndexedMap",  .fn(listIndexedMap))
        env.define("List.indexedMap", .fn(listIndexedMap))

        // MARK: List.repeat : Int -> a -> List a
        let listRepeat = MarFn.native(2) { args in
            guard case .int(let n) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "Int", got: Eval.typeOf(args[0]))
            }
            if n <= 0 { return .list([]) }
            return .list(Array(repeating: args[1], count: n))
        }
        env.define("listRepeat",  .fn(listRepeat))
        env.define("List.repeat", .fn(listRepeat))

        // MARK: List.intersperse : a -> List a -> List a
        let listIntersperse = MarFn.native(2) { args in
            guard case .list(let xs) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[1]))
            }
            if xs.count <= 1 { return .list(xs) }
            var out: [MarValue] = []
            out.reserveCapacity(2 * xs.count - 1)
            for (i, x) in xs.enumerated() {
                if i > 0 { out.append(args[0]) }
                out.append(x)
            }
            return .list(out)
        }
        env.define("listIntersperse",  .fn(listIntersperse))
        env.define("List.intersperse", .fn(listIntersperse))

        // MARK: List.partition : (a -> Bool) -> List a -> (List a, List a)
        let listPartition = MarFn.native(2) { args in
            guard case .list(let xs) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[1]))
            }
            var yes: [MarValue] = []
            var no: [MarValue] = []
            for x in xs {
                if case .bool(true) = try Eval.apply(args[0], x) {
                    yes.append(x)
                } else {
                    no.append(x)
                }
            }
            return .tuple([.list(yes), .list(no)])
        }
        env.define("listPartition",  .fn(listPartition))
        env.define("List.partition", .fn(listPartition))

        // MARK: List.concatMap : (a -> List b) -> List a -> List b
        let listConcatMap = MarFn.native(2) { args in
            guard case .list(let xs) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[1]))
            }
            var out: [MarValue] = []
            for x in xs {
                let r = try Eval.apply(args[0], x)
                guard case .list(let inner) = r else {
                    throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(r))
                }
                out.append(contentsOf: inner)
            }
            return .list(out)
        }
        env.define("listConcatMap",  .fn(listConcatMap))
        env.define("List.concatMap", .fn(listConcatMap))

        // MARK: List.filterMap : (a -> Maybe b) -> List a -> List b
        let listFilterMap = MarFn.native(2) { args in
            guard case .list(let xs) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[1]))
            }
            var out: [MarValue] = []
            for x in xs {
                let r = try Eval.apply(args[0], x)
                if case .ctor(let tag, let cargs) = r, tag == "Just", cargs.count == 1 {
                    out.append(cargs[0])
                }
            }
            return .list(out)
        }
        env.define("listFilterMap",  .fn(listFilterMap))
        env.define("List.filterMap", .fn(listFilterMap))

        // MARK: List.maximum / List.minimum : List a -> Maybe a
        // listMaximum / listMinimum : List comparable -> Maybe comparable,
        // over compareMar, which orders the four scalars plus tuples and
        // lists of them. Nothing means EMPTY. An element compareMar cannot
        // order keeps the first element and logs — the one place iOS still
        // differs from the other two, and unreachable from a checked
        // program because of the Comparable constraint. See compareMar.
        let listMaximum = MarFn.native(1) { args in
            guard case .list(let xs) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[0]))
            }
            guard var best = xs.first else { return .ctor(tag: "Nothing", args: []) }
            for x in xs.dropFirst() where best.compareMar(x) < 0 { best = x }
            return .ctor(tag: "Just", args: [best])
        }
        env.define("listMaximum",  .fn(listMaximum))
        env.define("List.maximum", .fn(listMaximum))

        let listMinimum = MarFn.native(1) { args in
            guard case .list(let xs) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[0]))
            }
            guard var best = xs.first else { return .ctor(tag: "Nothing", args: []) }
            for x in xs.dropFirst() where best.compareMar(x) > 0 { best = x }
            return .ctor(tag: "Just", args: [best])
        }
        env.define("listMinimum",  .fn(listMinimum))
        env.define("List.minimum", .fn(listMinimum))

        // MARK: List.product : List number -> number
        let listProduct = numericFold(DecMath.decMul, MarInt.mul, .int(1))
        env.define("listProduct",  .fn(listProduct))
        env.define("List.product", .fn(listProduct))
        env.define("$listProductWith", .fn(numericFoldWith(DecMath.decMul, MarInt.mul, 1)))

        // MARK: List.sort / sortBy / sortWith
        // Swift's Array.sort(by:) is stable since Swift 5.0.
        let listSort = MarFn.native(1) { args in
            guard case .list(let xs) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[0]))
            }
            return .list(xs.sorted { $0.compareMar($1) < 0 })
        }
        env.define("listSort",  .fn(listSort))
        env.define("List.sort", .fn(listSort))

        let listSortBy = MarFn.native(2) { args in
            guard case .list(let xs) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[1]))
            }
            // Cache keys: fn runs once per element, not O(n log n).
            var keys: [MarValue] = []
            keys.reserveCapacity(xs.count)
            for x in xs { keys.append(try Eval.apply(args[0], x)) }
            let idx = Array(0..<xs.count).sorted { keys[$0].compareMar(keys[$1]) < 0 }
            return .list(idx.map { xs[$0] })
        }
        env.define("listSortBy",  .fn(listSortBy))
        env.define("List.sortBy", .fn(listSortBy))

        // listSortWith : (a -> a -> Order) -> List a -> List a
        // Comparator returns LT/EQ/GT (a 3-way sum), not -1/0/1. The
        // sort callback maps LT → "is less than", EQ/GT → "is not".
        let listSortWith = MarFn.native(2) { args in
            guard case .list(let xs) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[1]))
            }
            // Swift's sort doesn't support throwing comparators, so
            // we materialize a side error via reference type.
            final class SortError { var err: Error? }
            let box = SortError()
            let sorted = xs.sorted { a, b in
                guard box.err == nil else { return false }
                do {
                    let v = try Eval.applyMany(args[0], [a, b])
                    if case .ctor(let tag, _) = v {
                        switch tag {
                        case "LT": return true
                        case "EQ", "GT": return false
                        default:
                            box.err = MarRuntimeError.message(
                                "List.sortWith: comparator returned \(tag), expected LT/EQ/GT")
                            return false
                        }
                    }
                    box.err = MarRuntimeError.typeMismatch(expected: "Order", got: Eval.typeOf(v))
                    return false
                } catch {
                    box.err = error
                    return false
                }
            }
            if let err = box.err { throw err }
            return .list(sorted)
        }
        env.define("listSortWith",  .fn(listSortWith))
        env.define("List.sortWith", .fn(listSortWith))

        // MARK: Maybe.withDefault
        let maybeWithDefault = MarFn.native(2) { args in
            if case .ctor(let tag, let cargs) = args[1], tag == "Just" {
                return cargs[0]
            }
            return args[0]
        }
        env.define("maybeWithDefault",  .fn(maybeWithDefault))
        env.define("Maybe.withDefault", .fn(maybeWithDefault))

        // Maybe.map : (a -> b) -> Maybe a -> Maybe b
        let maybeMap = MarFn.native(2) { args in
            let fn = args[0]
            guard case .ctor(let tag, let cargs) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "Maybe", got: Eval.typeOf(args[1]))
            }
            if tag == "Just", let inner = cargs.first {
                let v = try Eval.apply(fn, inner)
                return .ctor(tag: "Just", args: [v])
            }
            return args[1]
        }
        env.define("maybeMap",  .fn(maybeMap))
        env.define("Maybe.map", .fn(maybeMap))

        // Maybe.andThen : (a -> Maybe b) -> Maybe a -> Maybe b
        let maybeAndThen = MarFn.native(2) { args in
            let fn = args[0]
            guard case .ctor(let tag, let cargs) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "Maybe", got: Eval.typeOf(args[1]))
            }
            if tag == "Just", let inner = cargs.first {
                return try Eval.apply(fn, inner)
            }
            return args[1]
        }
        env.define("maybeAndThen",  .fn(maybeAndThen))
        env.define("Maybe.andThen", .fn(maybeAndThen))

        // Result.map : (a -> b) -> Result e a -> Result e b
        let resultMap = MarFn.native(2) { args in
            let fn = args[0]
            guard case .ctor(let tag, let cargs) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "Result", got: Eval.typeOf(args[1]))
            }
            if tag == "Ok", let inner = cargs.first {
                let v = try Eval.apply(fn, inner)
                return .ctor(tag: "Ok", args: [v])
            }
            return args[1]
        }
        env.define("resultMap",  .fn(resultMap))
        env.define("Result.map", .fn(resultMap))

        // Result.andThen : (a -> Result e b) -> Result e a -> Result e b
        let resultAndThen = MarFn.native(2) { args in
            let fn = args[0]
            guard case .ctor(let tag, let cargs) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "Result", got: Eval.typeOf(args[1]))
            }
            if tag == "Ok", let inner = cargs.first {
                return try Eval.apply(fn, inner)
            }
            return args[1]
        }
        env.define("resultAndThen",  .fn(resultAndThen))
        env.define("Result.andThen", .fn(resultAndThen))

        // Result.mapError : (e1 -> e2) -> Result e1 a -> Result e2 a
        let resultMapError = MarFn.native(2) { args in
            let fn = args[0]
            guard case .ctor(let tag, let cargs) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "Result", got: Eval.typeOf(args[1]))
            }
            if tag == "Err", let inner = cargs.first {
                let v = try Eval.apply(fn, inner)
                return .ctor(tag: "Err", args: [v])
            }
            return args[1]
        }
        env.define("resultMapError",  .fn(resultMapError))
        env.define("Result.mapError", .fn(resultMapError))

        // MARK: Result.withDefault / fromMaybe / toMaybe
        let resultWithDefault = MarFn.native(2) { args in
            if case .ctor(let tag, let cargs) = args[1], tag == "Ok", cargs.count == 1 {
                return cargs[0]
            }
            return args[0]
        }
        env.define("resultWithDefault",  .fn(resultWithDefault))
        env.define("Result.withDefault", .fn(resultWithDefault))

        let resultFromMaybe = MarFn.native(2) { args in
            if case .ctor(let tag, let cargs) = args[1], tag == "Just", cargs.count == 1 {
                return .ctor(tag: "Ok", args: [cargs[0]])
            }
            return .ctor(tag: "Err", args: [args[0]])
        }
        env.define("resultFromMaybe",  .fn(resultFromMaybe))
        env.define("Result.fromMaybe", .fn(resultFromMaybe))

        let resultToMaybe = MarFn.native(1) { args in
            if case .ctor(let tag, let cargs) = args[0], tag == "Ok", cargs.count == 1 {
                return .ctor(tag: "Just", args: [cargs[0]])
            }
            return .ctor(tag: "Nothing", args: [])
        }
        env.define("resultToMaybe",  .fn(resultToMaybe))
        env.define("Result.toMaybe", .fn(resultToMaybe))

        // MARK: Maybe.map2 / map3 / andMap / filter
        let maybeMap2 = MarFn.native(3) { args in
            guard case .ctor(let ta, let aa) = args[1],
                  case .ctor(let tb, let ab) = args[2],
                  ta == "Just", tb == "Just", aa.count == 1, ab.count == 1 else {
                return .ctor(tag: "Nothing", args: [])
            }
            let partial = try Eval.apply(args[0], aa[0])
            let v = try Eval.apply(partial, ab[0])
            return .ctor(tag: "Just", args: [v])
        }
        env.define("maybeMap2",  .fn(maybeMap2))
        env.define("Maybe.map2", .fn(maybeMap2))

        let maybeMap3 = MarFn.native(4) { args in
            guard case .ctor(let ta, let aa) = args[1],
                  case .ctor(let tb, let ab) = args[2],
                  case .ctor(let tc, let ac) = args[3],
                  ta == "Just", tb == "Just", tc == "Just",
                  aa.count == 1, ab.count == 1, ac.count == 1 else {
                return .ctor(tag: "Nothing", args: [])
            }
            let p1 = try Eval.apply(args[0], aa[0])
            let p2 = try Eval.apply(p1, ab[0])
            let v  = try Eval.apply(p2, ac[0])
            return .ctor(tag: "Just", args: [v])
        }
        env.define("maybeMap3",  .fn(maybeMap3))
        env.define("Maybe.map3", .fn(maybeMap3))

        let maybeAndMap = MarFn.native(2) { args in
            guard case .ctor(let tv, let va) = args[0],
                  case .ctor(let tf, let fa) = args[1],
                  tv == "Just", tf == "Just", va.count == 1, fa.count == 1 else {
                return .ctor(tag: "Nothing", args: [])
            }
            let v = try Eval.apply(fa[0], va[0])
            return .ctor(tag: "Just", args: [v])
        }
        env.define("maybeAndMap",  .fn(maybeAndMap))
        env.define("Maybe.andMap", .fn(maybeAndMap))

        let maybeFilter = MarFn.native(2) { args in
            guard case .ctor(let tag, let cargs) = args[1],
                  tag == "Just", cargs.count == 1 else {
                return .ctor(tag: "Nothing", args: [])
            }
            if case .bool(true) = try Eval.apply(args[0], cargs[0]) {
                return args[1]
            }
            return .ctor(tag: "Nothing", args: [])
        }
        env.define("maybeFilter",  .fn(maybeFilter))
        env.define("Maybe.filter", .fn(maybeFilter))

        // MARK: Tuple, 2-tuple helpers.
        let tupleFirst = MarFn.native(1) { args in
            guard case .tuple(let xs) = args[0], xs.count >= 2 else {
                throw MarRuntimeError.typeMismatch(expected: "2-tuple", got: Eval.typeOf(args[0]))
            }
            return xs[0]
        }
        env.define("tupleFirst",  .fn(tupleFirst))
        env.define("Tuple.first", .fn(tupleFirst))

        let tupleSecond = MarFn.native(1) { args in
            guard case .tuple(let xs) = args[0], xs.count >= 2 else {
                throw MarRuntimeError.typeMismatch(expected: "2-tuple", got: Eval.typeOf(args[0]))
            }
            return xs[1]
        }
        env.define("tupleSecond",  .fn(tupleSecond))
        env.define("Tuple.second", .fn(tupleSecond))

        let tuplePair = MarFn.native(2) { args in
            return .tuple([args[0], args[1]])
        }
        env.define("tuplePair",  .fn(tuplePair))
        env.define("Tuple.pair", .fn(tuplePair))

        let tupleMapFirst = MarFn.native(2) { args in
            guard case .tuple(let xs) = args[1], xs.count >= 2 else {
                throw MarRuntimeError.typeMismatch(expected: "2-tuple", got: Eval.typeOf(args[1]))
            }
            let v = try Eval.apply(args[0], xs[0])
            return .tuple([v, xs[1]])
        }
        env.define("tupleMapFirst",  .fn(tupleMapFirst))
        env.define("Tuple.mapFirst", .fn(tupleMapFirst))

        let tupleMapSecond = MarFn.native(2) { args in
            guard case .tuple(let xs) = args[1], xs.count >= 2 else {
                throw MarRuntimeError.typeMismatch(expected: "2-tuple", got: Eval.typeOf(args[1]))
            }
            let v = try Eval.apply(args[0], xs[1])
            return .tuple([xs[0], v])
        }
        env.define("tupleMapSecond",  .fn(tupleMapSecond))
        env.define("Tuple.mapSecond", .fn(tupleMapSecond))

        let tupleMapBoth = MarFn.native(3) { args in
            guard case .tuple(let xs) = args[2], xs.count >= 2 else {
                throw MarRuntimeError.typeMismatch(expected: "2-tuple", got: Eval.typeOf(args[2]))
            }
            let a = try Eval.apply(args[0], xs[0])
            let b = try Eval.apply(args[1], xs[1])
            return .tuple([a, b])
        }
        env.define("tupleMapBoth",  .fn(tupleMapBoth))
        env.define("Tuple.mapBoth", .fn(tupleMapBoth))

        // MARK: Dict / Set
        //
        // Lives in MarDict.swift (parallel to the Go side's
        // internal/runtime/dict.go) to keep this file from growing
        // unbounded. Same sorted-pairs invariant, same wire markers
        // (`__dict` / `__set`).
        MarDict.register(env)

        // MARK: Char
        //
        // Char.* + String <-> [Char] bridges. Lives in MarChar.swift
        // (parallel to internal/runtime/char.go on the server). The
        // padLeft/padRight pair updated above to take a Char depends
        // on this module being registered alongside.
        MarChar.register(env)

        // MARK: View constructors

        registerViewBuiltins(env)

        // MARK: Page.create
        let pageCreate = MarFn.native(1) { args in
            guard case .record(let fs, _) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "record", got: Eval.typeOf(args[0]))
            }
            // [path, init, update, view, title]
            let pathV = fs["path"] ?? .string("")
            let initV = fs["init"] ?? .unit
            let updateV = fs["update"] ?? .unit
            let viewV = fs["view"] ?? .unit
            let titleV = fs["title"] ?? .string("")
            let subsV = fs["subscriptions"] ?? .unit
            return .ctor(tag: "__Page",
                         args: [pathV, initV, updateV, viewV, titleV, subsV])
        }
        env.define("pageCreate",  .fn(pageCreate))

        // MARK: Shared state (ADR-0026)
        //
        // The three builtins are thin on purpose; MarSharedStore.swift holds
        // the behaviour, so there is one place to read when the web and iOS
        // runtimes are compared.
        //
        // `App.shared` builds the def, with no key yet: the module loader
        // makes its store under the name of the definition that holds it
        // (MarSharedRegistry.nameStore), as the web's loader names the def.
        let appShared = MarFn.native(1) { args in
            guard case .record(let fs, _) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "record", got: Eval.typeOf(args[0]))
            }
            return .ctor(tag: "__Shared", args: [
                fs["init"] ?? .unit, fs["update"] ?? .unit, fs["subscriptions"] ?? .unit
            ])
        }
        env.define("appShared", .fn(appShared))
        env.define("App.shared", .fn(appShared))

        // App.locale : String
        //
        // The tag mar.json declared, baked into Info.plist at build
        // time by `mar build --target ios`. Read from the bundle
        // rather than carried in program.json: it is already there as
        // CFBundleDevelopmentRegion's twin, and an older program.json
        // therefore keeps loading. Missing key means a hand-made
        // bundle, and "en" is what the other runtimes fall back to.
        let localeTag = (Bundle.main.object(forInfoDictionaryKey: "MarLocale") as? String) ?? ""
        env.define("appLocale", .string(localeTag.isEmpty ? "en" : localeTag))
        env.define("App.locale", .string(localeTag.isEmpty ? "en" : localeTag))

        // Page.withShared def builder: the page is a FUNCTION of the shared
        // model, so the wrapper carries the builder unapplied. decodedPages()
        // resolves it, and MarPageRuntime re-resolves it on every read.
        let pageWithShared = MarFn.native(2) { args in
            guard case .ctor(let tag, let sargs) = args[0], tag == "__Shared",
                  case .string(let key) = sargs.first ?? .unit else {
                throw MarRuntimeError.typeMismatch(expected: "App.Shared", got: Eval.typeOf(args[0]))
            }
            return .ctor(tag: "__SharedPage", args: [.string(key), args[1]])
        }
        env.define("pageWithShared", .fn(pageWithShared))
        env.define("Page.withShared", .fn(pageWithShared))

        // Cmd.toShared def msg: an effect that lands in the store's update
        // rather than the page's. It returns unit: a shared message has no
        // reply, which is what keeps the two update loops from interleaving.
        let cmdToShared = MarFn.native(2) { args in
            guard case .ctor(let tag, let sargs) = args[0], tag == "__Shared",
                  case .string(let key) = sargs.first ?? .unit else {
                throw MarRuntimeError.typeMismatch(expected: "App.Shared", got: Eval.typeOf(args[0]))
            }
            let msg = args[1]
            return .effect(MarEffect(tag: "toShared") {
                MarSharedRegistry.lookup(key)?.dispatch(msg)
                return .unit
            })
        }
        env.define("cmdToShared", .fn(cmdToShared))
        env.define("Cmd.toShared", .fn(cmdToShared))
        env.define("Page.create", .fn(pageCreate))

        // MARK: Page.protected
        //
        // Same shape as Page.create plus User-aware handler
        // signatures. We emit a `__ProtectedPage` ctor (distinct
        // from `__Page`) so AppContext can detect protected pages,
        // gate them on Auth.me, and thread the User into
        // init/update/view as the first argument. The redirect
        // destination is centralized in Auth.config.signInPage:
        // the renderer reads it from AppContext at render time.
        let pageProtected = MarFn.native(1) { args in
            guard case .record(let fs, _) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "record", got: Eval.typeOf(args[0]))
            }
            let pathV = fs["path"] ?? .string("")
            let initV = fs["init"] ?? .unit
            let updateV = fs["update"] ?? .unit
            let viewV = fs["view"] ?? .unit
            let titleV = fs["title"] ?? .string("")
            let subsV = fs["subscriptions"] ?? .unit
            return .ctor(tag: "__ProtectedPage",
                         args: [pathV, initV, updateV, viewV, titleV, subsV])
        }
        env.define("pageProtected",  .fn(pageProtected))
        env.define("Page.protected", .fn(pageProtected))

        // MARK: Page.adminProtected (web-only)
        //
        // The built-in admin panel is a web-target tool: there is no iOS
        // admin app. We register the name so the builtin-coverage drift test
        // passes, but it errors if ever invoked on iOS.
        let pageAdminProtected = MarFn.native(1) { _ in
            throw MarRuntimeError.message("Page.adminProtected is web-only; the admin panel has no iOS app")
        }
        env.define("pageAdminProtected",  .fn(pageAdminProtected))
        env.define("Page.adminProtected", .fn(pageAdminProtected))

        let pageDynamicAdminProtected = MarFn.native(1) { _ in
            throw MarRuntimeError.message("Page.dynamicAdminProtected is web-only; the admin panel has no iOS app")
        }
        env.define("pageDynamicAdminProtected",  .fn(pageDynamicAdminProtected))
        env.define("Page.dynamicAdminProtected", .fn(pageDynamicAdminProtected))

        // MARK: Page.sheet
        //
        // Presentation, not a fifth page kind: takes a page built by any
        // of the constructors here, or a Page.withShared, and marks it as
        // PRESENTED over the screen it was reached from rather than pushed
        // onto the stack. The route is unchanged, same path, same stack
        // entry, so only ContentView's StackShell reads this, to hand the
        // sheet routes on top of the stack to `.sheet` instead of
        // `.navigationDestination`.
        //
        // Carried as a seventh ctor arg, on whichever value it wraps; a
        // Page.withShared wrapper is padded to it like a page. Every reader
        // indexes args defensively (`args.count >= n`), so appending is
        // invisible to the four existing shapes.
        let pageSheet = MarFn.native(1) { args in
            guard case .ctor(let tag, let ctorArgs) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "Page", got: Eval.typeOf(args[0]))
            }
            var withPresentation = ctorArgs.items
            while withPresentation.count < 6 { withPresentation.append(.unit) }
            if withPresentation.count == 6 {
                withPresentation.append(.bool(true))
            } else {
                withPresentation[6] = .bool(true)
            }
            return .ctor(tag: tag, args: withPresentation)
        }
        env.define("pageSheet",  .fn(pageSheet))
        env.define("Page.sheet", .fn(pageSheet))

        // Mar.Admin.*: privileged server-introspection for the web admin
        // panel. No iOS admin app, so these are web-only: registered (each
        // name spelled literally for the builtin-coverage drift test) but they
        // error if ever invoked on iOS.
        let marAdminWebOnly = MarFn.native(1) { _ in
            throw MarRuntimeError.message("Mar.Admin.* is web-only; the admin panel has no iOS app")
        }
        env.define("marAdminServerInfo", .fn(marAdminWebOnly))
        env.define("Mar.Admin.serverInfo", .fn(marAdminWebOnly))
        env.define("marAdminDbStats", .fn(marAdminWebOnly))
        env.define("Mar.Admin.dbStats", .fn(marAdminWebOnly))
        env.define("marAdminRecentRequests", .fn(marAdminWebOnly))
        env.define("Mar.Admin.recentRequests", .fn(marAdminWebOnly))
        env.define("marAdminListEntities", .fn(marAdminWebOnly))
        env.define("Mar.Admin.listEntities", .fn(marAdminWebOnly))
        env.define("marAdminListEntityRows", .fn(marAdminWebOnly))
        env.define("Mar.Admin.listEntityRows", .fn(marAdminWebOnly))
        env.define("marAdminListBackups", .fn(marAdminWebOnly))
        env.define("Mar.Admin.listBackups", .fn(marAdminWebOnly))
        env.define("marAdminRequestCode", .fn(marAdminWebOnly))
        env.define("Mar.Admin.requestCode", .fn(marAdminWebOnly))
        env.define("marAdminVerifyCode", .fn(marAdminWebOnly))
        env.define("Mar.Admin.verifyCode", .fn(marAdminWebOnly))
        env.define("marAdminSignOut", .fn(marAdminWebOnly))
        env.define("Mar.Admin.signOut", .fn(marAdminWebOnly))

        // MARK: Page.dynamic
        //
        // Pattern path with `:param` segments. Emits `__DynamicPage`
        // so AppContext can match URLs against the pattern at
        // navigation time and thread a Params record through
        // init/update/view as the leading argument. Same record shape
        // as Page.create: only the ctor tag differs.
        let pageDynamic = MarFn.native(1) { args in
            guard case .record(let fs, _) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "record", got: Eval.typeOf(args[0]))
            }
            let pathV = fs["path"] ?? .string("")
            let initV = fs["init"] ?? .unit
            let updateV = fs["update"] ?? .unit
            let viewV = fs["view"] ?? .unit
            let titleV = fs["title"] ?? .string("")
            let subsV = fs["subscriptions"] ?? .unit
            return .ctor(tag: "__DynamicPage",
                         args: [pathV, initV, updateV, viewV, titleV, subsV])
        }
        env.define("pageDynamic",  .fn(pageDynamic))
        env.define("Page.dynamic", .fn(pageDynamic))

        // MARK: Page.dynamicProtected
        //
        // Pattern path + auth gate. Combines __DynamicPage's URL
        // matching with __ProtectedPage's Auth.me bootstrap. Handler
        // signature is `User -> Params -> ...` (User first).
        let pageDynamicProtected = MarFn.native(1) { args in
            guard case .record(let fs, _) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "record", got: Eval.typeOf(args[0]))
            }
            let pathV = fs["path"] ?? .string("")
            let initV = fs["init"] ?? .unit
            let updateV = fs["update"] ?? .unit
            let viewV = fs["view"] ?? .unit
            let titleV = fs["title"] ?? .string("")
            let subsV = fs["subscriptions"] ?? .unit
            return .ctor(tag: "__DynamicProtectedPage",
                         args: [pathV, initV, updateV, viewV, titleV, subsV])
        }
        env.define("pageDynamicProtected",  .fn(pageDynamicProtected))
        env.define("Page.dynamicProtected", .fn(pageDynamicProtected))

        // MARK: Nav.push / Nav.replace
        //
        // Programmatic navigation. Reads the URL string from the
        // effect args and asks AppContext to swap the active page.
        // Replace also invalidates the cached User so a logout flow
        // re-fetches /_auth/whoami on the next protected entry.
        let navPush = MarFn.native(1) { args in
            let path: String
            if case .string(let s) = args[0] { path = s } else { path = "" }
            return .effect(MarEffect(tag: "navPush") {
                if MarDispatcher.shared.refusedFromCovered("Nav.push") { return .unit }
                Task { @MainActor in AppContext.shared.navigate(path: path, replace: false) }
                return .unit
            })
        }
        env.define("navPush",  .fn(navPush))
        env.define("Nav.push", .fn(navPush))

        let navReplace = MarFn.native(1) { args in
            let path: String
            if case .string(let s) = args[0] { path = s } else { path = "" }
            return .effect(MarEffect(tag: "navReplace") {
                if MarDispatcher.shared.refusedFromCovered("Nav.replace") { return .unit }
                Task { @MainActor in AppContext.shared.navigate(path: path, replace: true) }
                return .unit
            })
        }
        env.define("navReplace",  .fn(navReplace))
        env.define("Nav.replace", .fn(navReplace))

        // MARK: Nav.dismiss
        //
        // Closes a presented route (Page.sheet): the verb a sheet's own
        // Cancel / Done needs, matching the swipe-down the system already
        // gives. With a pushed route on top it pops that instead, and at
        // the app's first screen it does nothing. A VALUE, not a function.
        let navDismiss = MarValue.effect(MarEffect(tag: "navDismiss") {
            if MarDispatcher.shared.refusedFromCovered("Nav.dismiss") { return .unit }
            Task { @MainActor in AppContext.shared.dismissTop() }
            return .unit
        })
        env.define("navDismiss",  navDismiss)
        env.define("Nav.dismiss", navDismiss)

        // Auth.completeSignIn : Cmd msg
        // Drains the framework-managed `pendingReturnPath` set when a
        // 401 redirected the user to sign-in; navigates there. Falls
        // back to "/" when no return target was captured (user landed
        // on sign-in directly, or this is the first cold start).
        // Resets the redirect-coalescer so the next genuine session
        // expiry triggers a fresh redirect.
        //
        // Forgets the cached user, like every replace and like the
        // browser's replaceFresh: the destination is almost always a
        // Page.protected, and its gate asks /_auth/whoami again, now with
        // the token Auth.verifyCode stored before delivering its result.
        // This used to keep the cached user, on the belief that
        // Auth.verifyCode had stored the new one there. Nothing did: the
        // cache still held the "no user" the gate read before sign-in, so
        // the gate sent the person straight back to sign-in.
        //
        // Lives under Auth.* (not Nav.*) because it bundles auth-
        // specific cleanup with the navigation step; Nav.* is kept
        // focused on pure navigation primitives.
        let authCompleteSignIn = MarEffect(tag: "authCompleteSignIn") {
            if MarDispatcher.shared.refusedFromCovered("Auth.completeSignIn") { return .unit }
            Task { @MainActor in
                let target = AppContext.shared.pendingReturnPath ?? "/"
                AppContext.shared.pendingReturnPath = nil
                AppContext.shared.redirectingToSignIn = false
                AppContext.shared.navigate(path: target, replace: true)
            }
            return .unit
        }
        env.define("authCompleteSignIn",  .effect(authCompleteSignIn))
        env.define("Auth.completeSignIn", .effect(authCompleteSignIn))

        // MARK: linkTo / Nav.pushTo / Nav.replaceTo
        //
        // Type-safe navigation built on top of `Path r`. The user
        // passes a Path (a String at runtime: the typechecker
        // enforces the surface contract) plus the params record;
        // MarPath parses the pattern, validates the record's shape,
        // and renders the URL.
        //
        // linkTo is pure (returns the URL string); Nav.pushTo and
        // Nav.replaceTo wrap the result in an Effect that drives
        // AppContext.navigate(path:replace:), same hook used by
        // the older Nav.push / Nav.replace.
        let linkTo = MarFn.native(2) { args in
            guard case .string(let src) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "Path", got: Eval.typeOf(args[0]))
            }
            let pattern = MarPath.parse(src)
            let url = try MarPath.build(pattern, params: args[1])
            return .string(url)
        }
        env.define("linkTo", .fn(linkTo))

        let navPushTo = MarFn.native(2) { args in
            guard case .string(let src) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "Path", got: Eval.typeOf(args[0]))
            }
            let pattern = MarPath.parse(src)
            // Build eagerly so missing-param / wrong-type errors fire
            // at the call site, not later inside the Effect closure.
            let url = try MarPath.build(pattern, params: args[1])
            return .effect(MarEffect(tag: "navPushTo") {
                if MarDispatcher.shared.refusedFromCovered("Nav.pushTo") { return .unit }
                Task { @MainActor in AppContext.shared.navigate(path: url, replace: false) }
                return .unit
            })
        }
        env.define("navPushTo",  .fn(navPushTo))
        env.define("Nav.pushTo", .fn(navPushTo))

        let navReplaceTo = MarFn.native(2) { args in
            guard case .string(let src) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "Path", got: Eval.typeOf(args[0]))
            }
            let pattern = MarPath.parse(src)
            let url = try MarPath.build(pattern, params: args[1])
            return .effect(MarEffect(tag: "navReplaceTo") {
                if MarDispatcher.shared.refusedFromCovered("Nav.replaceTo") { return .unit }
                Task { @MainActor in AppContext.shared.navigate(path: url, replace: true) }
                return .unit
            })
        }
        env.define("navReplaceTo",  .fn(navReplaceTo))
        env.define("Nav.replaceTo", .fn(navReplaceTo))

        // MARK: App.frontend / backend / fullstack
        //
        // Each returns an Effect that, when run, captures the page
        // list (or no-op for backend) into the global AppContext so
        // the iOS shell can read it back. Mirrors the JS overrides
        // for `mar dev` / `mar build`.
        // App.frontend / fullstack effects run synchronously from
        // AppViewModel.runProgram, which is @MainActor. We assert
        // that here so the effect closure can call into the
        // MainActor-isolated AppContext.
        let appFrontend = MarFn.native(1) { args in
            return .effect(MarEffect(tag: "mountPages") {
                MainActor.assumeIsolated {
                    AppContext.shared.capturePages(args[0])
                }
                return .unit
            })
        }
        env.define("appFrontend",   .fn(appFrontend))
        env.define("App.frontend",  .fn(appFrontend))

        let appBackend = MarFn.native(1) { _ in
            .effect(MarEffect(tag: "noop") { .unit })
        }
        env.define("appBackend",  .fn(appBackend))
        env.define("App.backend", .fn(appBackend))

        let appFullstack = MarFn.native(1) { args in
            return .effect(MarEffect(tag: "mountPages") {
                if case .record(let fs, _) = args[0], let pages = fs["pages"] {
                    MainActor.assumeIsolated {
                        AppContext.shared.capturePages(pages)
                    }
                }
                return .unit
            })
        }
        env.define("appFullstack",  .fn(appFullstack))
        env.define("App.fullstack", .fn(appFullstack))

        // MARK: Effect.*, sync helpers
        let effectSucceed = MarFn.native(1) { args in
            .effect(MarEffect(tag: "pure") { args[0] })
        }
        env.define("effectSucceed",  .fn(effectSucceed))
        env.define("Task.succeed", .fn(effectSucceed))

        // Task.fail : e -> Task a, throws when run, carrying
        // the user-supplied error value. Mirror of the Go runtime's
        // effectError; if the failure isn't caught upstream, it
        // surfaces as a dispatcher-level error.
        let effectFail = MarFn.native(1) { args in
            let err = args[0]
            return .effect(MarEffect(tag: "fail") {
                // Most user code passes a String; if it's anything else,
                // fall through to the type name so we still surface a
                // useful message rather than swallowing it.
                let msg: String
                if case .string(let s) = err {
                    msg = s
                } else {
                    msg = "(non-string error: " + Eval.typeOf(err) + ")"
                }
                throw MarRuntimeError.message("Effect.fail: " + msg)
            })
        }
        env.define("effectFail",  .fn(effectFail))
        env.define("Task.fail", .fn(effectFail))

        // Task.forEach : (a -> Task ()) -> List a -> Task ()
        // Sequential: each effect runs in order, halting on the first
        // error. Returns unit on success.
        let effectForEach = MarFn.native(2) { args in
            let fn = args[0]
            guard case .list(let xs) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[1]))
            }
            return .effect(MarEffect(tag: "forEach") {
                for x in xs {
                    let v = try Eval.apply(fn, x)
                    guard case .effect(let eff) = v else {
                        throw MarRuntimeError.typeMismatch(expected: "Effect", got: Eval.typeOf(v))
                    }
                    _ = try eff.run()
                }
                return .unit
            })
        }
        env.define("effectForEach",  .fn(effectForEach))
        env.define("Task.forEach", .fn(effectForEach))

        // Task.sequence : List (Task a) -> Task (List a)
        // Runs each effect, collecting the results into a list.
        let effectSequence = MarFn.native(1) { args in
            guard case .list(let xs) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[0]))
            }
            return .effect(MarEffect(tag: "sequence") {
                var out: [MarValue] = []
                out.reserveCapacity(xs.count)
                for x in xs {
                    guard case .effect(let eff) = x else {
                        throw MarRuntimeError.typeMismatch(expected: "Effect", got: Eval.typeOf(x))
                    }
                    out.append(try eff.run())
                }
                return .list(out)
            })
        }
        env.define("effectSequence",  .fn(effectSequence))
        env.define("Task.sequence", .fn(effectSequence))

        // Cmd.batch : List (Cmd msg) -> Cmd msg
        // Fire-and-forget fan-out (the Cmd.batch of Mar). Each child's
        // run() starts its own work and delivers through its own toMsg
        // (Service.call effects dispatch via MarDispatcher when their
        // request resolves). The batch's own value is unit, the same
        // dynamic shape Effect.none uses.
        let effectBatch = MarFn.native(1) { args in
            guard case .list(let xs) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[0]))
            }
            return .effect(MarEffect(tag: "batch") {
                for x in xs {
                    guard case .effect(let eff) = x else {
                        throw MarRuntimeError.typeMismatch(expected: "Effect", got: Eval.typeOf(x))
                    }
                    _ = try eff.run()
                }
                return .unit
            })
        }
        env.define("effectBatch",  .fn(effectBatch))
        env.define("Cmd.batch", .fn(effectBatch))

        let effectMap = MarFn.native(2) { args in
            guard case .effect(let inner) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "Effect", got: Eval.typeOf(args[1]))
            }
            let fn = args[0]
            return .effect(MarEffect(tag: "map") {
                let v = try inner.run()
                return try Eval.apply(fn, v)
            })
        }
        env.define("effectMap",  .fn(effectMap))
        env.define("Task.map", .fn(effectMap))

        let effectAndThen = MarFn.native(2) { args in
            guard case .effect(let inner) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "Effect", got: Eval.typeOf(args[1]))
            }
            let fn = args[0]
            return .effect(MarEffect(tag: "andThen") {
                let v = try inner.run()
                let next = try Eval.apply(fn, v)
                guard case .effect(let outer) = next else {
                    throw MarRuntimeError.typeMismatch(expected: "Effect", got: Eval.typeOf(next))
                }
                return try outer.run()
            })
        }
        env.define("effectAndThen",  .fn(effectAndThen))
        env.define("Task.andThen", .fn(effectAndThen))

        env.define("effectNone",  .effect(MarEffect(tag: "none") { .unit }))
        env.define("Cmd.none", .effect(MarEffect(tag: "none") { .unit }))

        // Sub.none / Sub.batch: the frontend subscription monoid. A Sub is a
        // declarative value (a "__Sub" ctor carrying its items); the page
        // runtime's reconcileSubs reads it (see MarPageRuntime).
        env.define("subNone",  .ctor(tag: "__Sub", args: []))
        env.define("Sub.none", .ctor(tag: "__Sub", args: []))
        let subBatch = MarFn.native(1) { args in
            guard case .list(let subs) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[0]))
            }
            var items: [MarValue] = []
            for sub in subs {
                if case .ctor(let tag, let xs) = sub, tag == "__Sub" {
                    items.append(contentsOf: xs)
                }
            }
            return .ctor(tag: "__Sub", args: items)
        }
        env.define("subBatch",  .fn(subBatch))
        env.define("Sub.batch", .fn(subBatch))

        // Random, PURE, seedable core. A Generator a is Seed -> (a, Seed):
        // MarFn.native(1) taking a Seed, returning .tuple([value, nextSeed]).
        // PCG-XSH-RR (UInt64 state) mirrors internal/runtime/random.go
        // bit-for-bit: the golden vectors in random_test.go are the contract.
        // A Seed rides in a .tuple of two 32-bit halves, opaque at the type
        // level, so no new MarValue case is needed. NOTE: not compiled in CI
        // (no xcode): verify on a real iOS build.
        let PCG_MUL: UInt64 = 6364136223846793005
        let PCG_INC: UInt64 = 1442695040888963407
        func pcgStep(_ state: UInt64) -> (UInt64, UInt32) {
            let ns = state &* PCG_MUL &+ PCG_INC
            let xs = UInt32(truncatingIfNeeded: ((state >> 18) ^ state) >> 27)
            let rot = UInt32(state >> 59)
            let out: UInt32 = rot == 0 ? xs : (xs >> rot) | (xs << (32 - rot))
            return (ns, out)
        }
        func seedState(_ v: MarValue) -> UInt64 {
            guard case .tuple(let xs) = v, xs.count == 2,
                  case .int(let hi) = xs[0], case .int(let lo) = xs[1] else { return 0 }
            return (UInt64(UInt32(truncatingIfNeeded: hi)) << 32) | UInt64(UInt32(truncatingIfNeeded: lo))
        }
        func makeSeed(_ state: UInt64) -> MarValue {
            .tuple([.int(Int(state >> 32)), .int(Int(state & 0xFFFFFFFF))])
        }
        func scramble(_ n: Int) -> UInt64 {
            pcgStep(UInt64(bitPattern: Int64(n)) &* PCG_MUL &+ PCG_INC).0
        }
        func entropySeed() -> MarValue {
            var rng = SystemRandomNumberGenerator()
            return makeSeed(rng.next())
        }
        @MainActor
    func runGen(_ g: MarValue, _ seed: MarValue) throws -> (MarValue, MarValue) {
            let r = try Eval.apply(g, seed)
            guard case .tuple(let xs) = r, xs.count == 2 else {
                throw MarRuntimeError.typeMismatch(expected: "(value, seed)", got: Eval.typeOf(r))
            }
            return (xs[0], xs[1])
        }
        func asGen(_ step: @escaping (MarValue) throws -> (MarValue, MarValue)) -> MarValue {
            .fn(MarFn.native(1) { a in let (v, next) = try step(a[0]); return .tuple([v, next]) })
        }

        let randomInitialSeed = MarFn.native(1) { args in
            guard case .int(let n) = args[0] else { throw MarRuntimeError.typeMismatch(expected: "Int", got: Eval.typeOf(args[0])) }
            return makeSeed(scramble(n))
        }
        env.define("randomInitialSeed", .fn(randomInitialSeed))
        env.define("Random.initialSeed", .fn(randomInitialSeed))
        let randomStep = MarFn.native(2) { args in
            let (v, next) = try runGen(args[0], args[1]); return .tuple([v, next])
        }
        env.define("randomStep", .fn(randomStep))
        env.define("Random.step", .fn(randomStep))
        let randomSeed = MarValue.effect(MarEffect(tag: "randomSeed") { entropySeed() })
        env.define("randomSeed", randomSeed)
        env.define("Random.seed", randomSeed)

        let randomGenerate = MarFn.native(2) { args in
            let toMsg = args[0], g = args[1]
            return .effect(MarEffect(tag: "randomGenerate") {
                let reply = MarDispatcher.shared.replyTo()
                let (v, _) = try runGen(g, entropySeed())
                let msg = try Eval.apply(toMsg, v)
                Task { @MainActor in reply(msg) }
                return .unit
            })
        }
        env.define("randomGenerate", .fn(randomGenerate))
        env.define("Random.generate", .fn(randomGenerate))
        // randomIntOffset is Random.int's draw, the steps of intOffset in
        // internal/runtime/random.go (see there for why): a span of up to
        // 2^32 takes one output modulo the span; a wider one takes two outputs
        // as one 64-bit number, replaced by the next two while it is below
        // 2^64 mod span, and reduces it modulo the span. It answers the offset
        // and the state after the draw.
        func randomIntOffset(_ state: UInt64, _ span: UInt64) -> (UInt64, UInt64) {
            if span <= 1 << 32 {
                let (ns, out) = pcgStep(state)
                return (UInt64(out) % span, ns)
            }
            let threshold = (0 &- span) % span  // 2^64 mod span
            var st = state
            while true {
                let (afterHi, hi) = pcgStep(st)
                let (afterLo, lo) = pcgStep(afterHi)
                st = afterLo
                let x = (UInt64(hi) << 32) | UInt64(lo)
                if x >= threshold { return (x % span, st) }
            }
        }
        let randomInt = MarFn.native(2) { args in
            guard case .int(let lo) = args[0], case .int(let hi) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "(Int, Int)", got: Eval.typeOf(args[0]))
            }
            let a = min(lo, hi), b = max(lo, hi)
            let span = UInt64(bitPattern: Int64(b &- a)) &+ 1
            return asGen { seed in
                let (off, ns) = randomIntOffset(seedState(seed), span)
                return (.int(a &+ Int(bitPattern: UInt(off))), makeSeed(ns))
            }
        }
        env.define("randomInt", .fn(randomInt))
        env.define("Random.int", .fn(randomInt))
        let randomConstant = MarFn.native(1) { args in
            let v = args[0]
            return asGen { seed in (v, seed) }
        }
        env.define("randomConstant", .fn(randomConstant))
        env.define("Random.constant", .fn(randomConstant))
        let randomUniform = MarFn.native(2) { args in
            guard case .list(let rest) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[1]))
            }
            let items = [args[0]] + rest
            return asGen { seed in
                let (ns, out) = pcgStep(seedState(seed))
                return (items[Int(UInt64(out) % UInt64(items.count))], makeSeed(ns))
            }
        }
        env.define("randomUniform", .fn(randomUniform))
        env.define("Random.uniform", .fn(randomUniform))
        let randomList = MarFn.native(2) { args in
            guard case .int(let n) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "Int", got: Eval.typeOf(args[0]))
            }
            let g = args[1]
            return asGen { seed in
                var out: [MarValue] = []
                var cur = seed
                if n > 0 { for _ in 0..<n { let (v, next) = try runGen(g, cur); out.append(v); cur = next } }
                return (.list(out), cur)
            }
        }
        env.define("randomList", .fn(randomList))
        env.define("Random.list", .fn(randomList))
        let randomPair = MarFn.native(2) { args in
            let g1 = args[0], g2 = args[1]
            return asGen { seed in
                let (v1, s1) = try runGen(g1, seed)
                let (v2, s2) = try runGen(g2, s1)
                return (.tuple([v1, v2]), s2)
            }
        }
        env.define("randomPair", .fn(randomPair))
        env.define("Random.pair", .fn(randomPair))
        let randomMap = MarFn.native(2) { args in
            let f = args[0], g = args[1]
            return asGen { seed in
                let (v, next) = try runGen(g, seed)
                return (try Eval.apply(f, v), next)
            }
        }
        env.define("randomMap", .fn(randomMap))
        env.define("Random.map", .fn(randomMap))
        let randomMap2 = MarFn.native(3) { args in
            let f = args[0], g1 = args[1], g2 = args[2]
            return asGen { seed in
                let (v1, s1) = try runGen(g1, seed)
                let (v2, s2) = try runGen(g2, s1)
                return (try Eval.apply(try Eval.apply(f, v1), v2), s2)
            }
        }
        env.define("randomMap2", .fn(randomMap2))
        env.define("Random.map2", .fn(randomMap2))
        let randomMap3 = MarFn.native(4) { args in
            let f = args[0], g1 = args[1], g2 = args[2], g3 = args[3]
            return asGen { seed in
                let (v1, s1) = try runGen(g1, seed)
                let (v2, s2) = try runGen(g2, s1)
                let (v3, s3) = try runGen(g3, s2)
                return (try Eval.apply(try Eval.apply(try Eval.apply(f, v1), v2), v3), s3)
            }
        }
        env.define("randomMap3", .fn(randomMap3))
        env.define("Random.map3", .fn(randomMap3))
        let randomAndThen = MarFn.native(2) { args in
            let f = args[0], g = args[1]
            return asGen { seed in
                let (v, s1) = try runGen(g, seed)
                let g2 = try Eval.apply(f, v)
                return try runGen(g2, s1)
            }
        }
        env.define("randomAndThen", .fn(randomAndThen))
        env.define("Random.andThen", .fn(randomAndThen))

        // Cmd.perform : (a -> msg) -> Task a -> Cmd msg
        // The Task->Cmd bridge (Elm's Task.perform): run the task and
        // deliver its produced value to the MVU loop as a msg. The only
        // way a Task (Time.now, future client reads) reaches `update`.
        let cmdPerform = MarFn.native(2) { args in
            guard case .effect(let task) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "Task", got: Eval.typeOf(args[1]))
            }
            let toMsg = args[0]
            return .effect(MarEffect(tag: "perform") {
                let reply = MarDispatcher.shared.replyTo()
                let v = try task.run()
                let msg = try Eval.apply(toMsg, v)
                Task { @MainActor in reply(msg) }
                return .unit
            })
        }
        env.define("cmdPerform",  .fn(cmdPerform))
        env.define("Cmd.perform", .fn(cmdPerform))

        // MARK: Time, Duration type + unit smart constructors
        // Each is n of its unit in milliseconds, exactly, or a refusal when
        // that is past Int (MarInt.duration).
        let mkDuration: (String, Int) -> MarFn = { name, unitMs in
            MarFn.native(1) { args in
                guard case .int(let n) = args[0] else {
                    throw MarRuntimeError.typeMismatch(expected: "Int", got: Eval.typeOf(args[0]))
                }
                return .duration(try MarInt.duration(name, n, unitMs))
            }
        }
        let timeMillis = mkDuration("Time.millis", 1)
        env.define("timeMillis", .fn(timeMillis));   env.define("Time.millis", .fn(timeMillis))
        let timeSeconds = mkDuration("Time.seconds", 1000)
        env.define("timeSeconds", .fn(timeSeconds)); env.define("Time.seconds", .fn(timeSeconds))
        let timeMinutes = mkDuration("Time.minutes", 60 * 1000)
        env.define("timeMinutes", .fn(timeMinutes)); env.define("Time.minutes", .fn(timeMinutes))
        let timeHours = mkDuration("Time.hours", 60 * 60 * 1000)
        env.define("timeHours", .fn(timeHours));     env.define("Time.hours", .fn(timeHours))
        let timeDays = mkDuration("Time.days", 24 * 60 * 60 * 1000)
        env.define("timeDays", .fn(timeDays));       env.define("Time.days", .fn(timeDays))
        let timeWeeks = mkDuration("Time.weeks", 7 * 24 * 60 * 60 * 1000)
        env.define("timeWeeks", .fn(timeWeeks));     env.define("Time.weeks", .fn(timeWeeks))
        // Whole seconds, toward zero: 1.5s is 1 and -1.5s is -1.
        let timeToSeconds = MarFn.native(1) { args in
            guard case .duration(let ms) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "Duration", got: Eval.typeOf(args[0]))
            }
            return .int(ms / 1000)
        }
        env.define("timeToSeconds",  .fn(timeToSeconds))
        env.define("Time.toSeconds", .fn(timeToSeconds))

        // Absolute moments. Time.now reads the wall clock as an
        // Effect; arithmetic shifts moments by Durations; .diff
        // produces a Duration between two moments.
        let timeNow = MarEffect(tag: "timeNow") {
            try MarCivil.timeOf("Time.now", Int((Date().timeIntervalSince1970 * 1000).rounded(.down)))
        }
        env.define("timeNow",  .effect(timeNow))
        env.define("Time.now", .effect(timeNow))

        // Time.every : Duration -> (Time -> msg) -> Sub msg, a recurring
        // subscription. Identity is the interval; the tagger is the payload.
        // The page runtime reconciles it into a repeating Timer that delivers
        // the current Time each tick (fires first after one interval, Elm's
        // Time.every; seed the immediate value with Cmd.perform Tick Time.now).
        let timeEvery = MarFn.native(2) { args in
            guard case .duration = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "Duration", got: Eval.typeOf(args[0]))
            }
            let item = MarValue.ctor(tag: "__SubEvery", args: [args[0], args[1]])
            return .ctor(tag: "__Sub", args: [item])
        }
        env.define("timeEvery",  .fn(timeEvery))
        env.define("Time.every", .fn(timeEvery))

        let timeAdd = MarFn.native(2) { args in
            guard case .time(let t) = args[0],
                  case .duration(let d) = args[1] else {
                throw MarRuntimeError.typeMismatch(
                    expected: "(Time, Duration)",
                    got: "(\(Eval.typeOf(args[0])), \(Eval.typeOf(args[1])))")
            }
            return try MarCivil.timeOf("Time.add", t + d)
        }
        env.define("timeAdd",  .fn(timeAdd))
        env.define("Time.add", .fn(timeAdd))

        let timeSub = MarFn.native(2) { args in
            guard case .time(let t) = args[0],
                  case .duration(let d) = args[1] else {
                throw MarRuntimeError.typeMismatch(
                    expected: "(Time, Duration)",
                    got: "(\(Eval.typeOf(args[0])), \(Eval.typeOf(args[1])))")
            }
            return try MarCivil.timeOf("Time.sub", t - d)
        }
        env.define("timeSub",  .fn(timeSub))
        env.define("Time.sub", .fn(timeSub))

        let timeDiff = MarFn.native(2) { args in
            guard case .time(let a) = args[0],
                  case .time(let b) = args[1] else {
                throw MarRuntimeError.typeMismatch(
                    expected: "(Time, Time)",
                    got: "(\(Eval.typeOf(args[0])), \(Eval.typeOf(args[1])))")
            }
            let (ms, didOverflow) = b.subtractingReportingOverflow(a)
            guard !didOverflow, MarInt.inRange(ms) else { throw MarInt.durationOutOfRange("Time.diff") }
            return .duration(ms)
        }
        env.define("timeDiff",  .fn(timeDiff))
        env.define("Time.diff", .fn(timeDiff))

        let mkCompare: (@escaping (Int, Int) -> Bool) -> MarFn = { op in
            MarFn.native(2) { args in
                guard case .time(let a) = args[0], case .time(let b) = args[1] else {
                    throw MarRuntimeError.typeMismatch(
                        expected: "(Time, Time)",
                        got: "(\(Eval.typeOf(args[0])), \(Eval.typeOf(args[1])))")
                }
                return .bool(op(a, b))
            }
        }
        env.define("timeBefore",  .fn(mkCompare(<)))
        env.define("Time.before", .fn(mkCompare(<)))
        env.define("timeAfter",   .fn(mkCompare(>)))
        env.define("Time.after",  .fn(mkCompare(>)))

        // One pair of functions for writing and reading the text of a Time,
        // shared with the JSON codec: MarCivil.formatTimeISO and parseTimeISO.
        let timeToIso = MarFn.native(1) { args in
            guard case .time(let ms) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "Time", got: Eval.typeOf(args[0]))
            }
            return .string(MarCivil.formatTimeISO(ms))
        }
        env.define("timeToIso",  .fn(timeToIso))
        env.define("Time.toIso", .fn(timeToIso))

        let timeFromIso = MarFn.native(1) { args in
            guard case .string(let s) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "String", got: Eval.typeOf(args[0]))
            }
            if let ms = MarCivil.parseTimeISO(s), MarCivil.inTimeRange(ms) {
                return .ctor(tag: "Just", args: [.time(ms)])
            }
            return .ctor(tag: "Nothing", args: [])
        }
        env.define("timeFromIso",  .fn(timeFromIso))
        env.define("Time.fromIso", .fn(timeFromIso))

        let timeToMillis = MarFn.native(1) { args in
            guard case .time(let ms) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "Time", got: Eval.typeOf(args[0]))
            }
            return .int(ms)
        }
        env.define("timeToMillis",  .fn(timeToMillis))
        env.define("Time.toMillis", .fn(timeToMillis))

        // Calendar arithmetic and getters, by MarCivil (proleptic Gregorian,
        // UTC, integers only). Days are exact; months and years land on the
        // last day of a shorter month: addMonths(2026-01-31, 1) is 2026-02-28.
        let timeFromYMD = MarFn.native(3) { args in
            guard case .int(let y) = args[0],
                  case .int(let m) = args[1],
                  case .int(let d) = args[2] else {
                throw MarRuntimeError.typeMismatch(
                    expected: "(Int, Int, Int)",
                    got: "(\(Eval.typeOf(args[0])), \(Eval.typeOf(args[1])), \(Eval.typeOf(args[2])))")
            }
            return try MarCivil.timeFromYMD(y, m, d)
        }
        env.define("timeFromYMD",  .fn(timeFromYMD))
        env.define("Time.fromYMD", .fn(timeFromYMD))

        let mkCalendarShift: (@escaping (Int, Int) throws -> MarValue) -> MarFn = { shift in
            MarFn.native(2) { args in
                guard case .time(let ms) = args[0], case .int(let n) = args[1] else {
                    throw MarRuntimeError.typeMismatch(
                        expected: "(Time, Int)",
                        got: "(\(Eval.typeOf(args[0])), \(Eval.typeOf(args[1])))")
                }
                return try shift(ms, n)
            }
        }
        let timeAddDays = mkCalendarShift { ms, n in try MarCivil.timeAddDays(ms, n) }
        let timeAddMonths = mkCalendarShift { ms, n in try MarCivil.timeAddMonths(ms, n, "Time.addMonths \(n)") }
        let timeAddYears = mkCalendarShift { ms, n in try MarCivil.timeAddMonths(ms, n * 12, "Time.addYears \(n)") }
        env.define("timeAddDays",    .fn(timeAddDays))
        env.define("Time.addDays",   .fn(timeAddDays))
        env.define("timeAddMonths",  .fn(timeAddMonths))
        env.define("Time.addMonths", .fn(timeAddMonths))
        env.define("timeAddYears",   .fn(timeAddYears))
        env.define("Time.addYears",  .fn(timeAddYears))

        // Component getters, in UTC. Month is 1 for January.
        let mkComponent: (@escaping (MarCivil.Fields) -> Int) -> MarFn = { get in
            MarFn.native(1) { args in
                guard case .time(let ms) = args[0] else {
                    throw MarRuntimeError.typeMismatch(expected: "Time", got: Eval.typeOf(args[0]))
                }
                return .int(get(MarCivil.timeFields(ms)))
            }
        }
        let timeYear = mkComponent { $0.y }
        let timeMonth = mkComponent { $0.m }
        let timeDay = mkComponent { $0.d }
        let timeHour = mkComponent { $0.hour }
        let timeMinute = mkComponent { $0.minute }
        let timeSecond = mkComponent { $0.second }
        env.define("timeYear",    .fn(timeYear));    env.define("Time.year",   .fn(timeYear))
        env.define("timeMonth",   .fn(timeMonth));   env.define("Time.month",  .fn(timeMonth))
        env.define("timeDay",     .fn(timeDay));     env.define("Time.day",    .fn(timeDay))
        env.define("timeHour",    .fn(timeHour));    env.define("Time.hour",   .fn(timeHour))
        env.define("timeMinute",  .fn(timeMinute));  env.define("Time.minute", .fn(timeMinute))
        env.define("timeSecond",  .fn(timeSecond));  env.define("Time.second", .fn(timeSecond))

        // Date: a day of the calendar, by MarCivil (as Go's date.go).
        let dateFromYMD = MarFn.native(3) { args in
            guard case .int(let y) = args[0],
                  case .int(let m) = args[1],
                  case .int(let d) = args[2] else {
                throw MarRuntimeError.typeMismatch(
                    expected: "(Int, Int, Int)",
                    got: "(\(Eval.typeOf(args[0])), \(Eval.typeOf(args[1])), \(Eval.typeOf(args[2])))")
            }
            return try MarCivil.dateFromYMD(y, m, d)
        }
        env.define("dateFromYMD",  .fn(dateFromYMD))
        env.define("Date.fromYMD", .fn(dateFromYMD))

        func oneDate(_ v: MarValue) throws -> Int {
            guard case .date(let days) = v else {
                throw MarRuntimeError.typeMismatch(expected: "Date", got: Eval.typeOf(v))
            }
            return days
        }
        func twoDates(_ args: [MarValue]) throws -> (Int, Int) {
            guard case .date(let a) = args[0], case .date(let b) = args[1] else {
                throw MarRuntimeError.typeMismatch(
                    expected: "(Date, Date)",
                    got: "(\(Eval.typeOf(args[0])), \(Eval.typeOf(args[1])))")
            }
            return (a, b)
        }
        let mkDateField: (@escaping (Int) -> Int) -> MarFn = { get in
            MarFn.native(1) { args in .int(get(try oneDate(args[0]))) }
        }
        let dateYear = mkDateField { MarCivil.civilFromDays($0).y }
        let dateMonth = mkDateField { MarCivil.civilFromDays($0).m }
        let dateDay = mkDateField { MarCivil.civilFromDays($0).d }
        let dateWeekday = mkDateField { MarCivil.weekday($0) }
        env.define("dateYear",    .fn(dateYear));    env.define("Date.year",    .fn(dateYear))
        env.define("dateMonth",   .fn(dateMonth));   env.define("Date.month",   .fn(dateMonth))
        env.define("dateDay",     .fn(dateDay));     env.define("Date.day",     .fn(dateDay))
        env.define("dateWeekday", .fn(dateWeekday)); env.define("Date.weekday", .fn(dateWeekday))

        let mkDateShift: (@escaping (Int, Int) throws -> MarValue) -> MarFn = { shift in
            MarFn.native(2) { args in
                guard case .date(let days) = args[0], case .int(let n) = args[1] else {
                    throw MarRuntimeError.typeMismatch(
                        expected: "(Date, Int)",
                        got: "(\(Eval.typeOf(args[0])), \(Eval.typeOf(args[1])))")
                }
                return try shift(days, n)
            }
        }
        let dateAddDays = mkDateShift { days, n in try MarCivil.dateOf("Date.addDays \(n)", days + n) }
        let dateAddMonths = mkDateShift { days, n in try MarCivil.dateAddMonths(days, n, "Date.addMonths \(n)") }
        let dateAddYears = mkDateShift { days, n in try MarCivil.dateAddMonths(days, n * 12, "Date.addYears \(n)") }
        env.define("dateAddDays",    .fn(dateAddDays));    env.define("Date.addDays",    .fn(dateAddDays))
        env.define("dateAddMonths",  .fn(dateAddMonths));  env.define("Date.addMonths",  .fn(dateAddMonths))
        env.define("dateAddYears",   .fn(dateAddYears));   env.define("Date.addYears",   .fn(dateAddYears))

        // Date.diffDays a b: the days FROM a TO b.
        let dateDiffDays = MarFn.native(2) { args in
            let (a, b) = try twoDates(args)
            return .int(b - a)
        }
        let dateBefore = MarFn.native(2) { args in
            let (a, b) = try twoDates(args)
            return .bool(a < b)
        }
        let dateAfter = MarFn.native(2) { args in
            let (a, b) = try twoDates(args)
            return .bool(a > b)
        }
        env.define("dateDiffDays", .fn(dateDiffDays)); env.define("Date.diffDays", .fn(dateDiffDays))
        env.define("dateBefore",   .fn(dateBefore));   env.define("Date.before",   .fn(dateBefore))
        env.define("dateAfter",    .fn(dateAfter));    env.define("Date.after",    .fn(dateAfter))

        let dateToIso = MarFn.native(1) { args in .string(MarCivil.formatDateISO(try oneDate(args[0]))) }
        let dateFromIso = MarFn.native(1) { args in
            guard case .string(let s) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "String", got: Eval.typeOf(args[0]))
            }
            guard let days = MarCivil.parseDateISO(s) else { return .ctor(tag: "Nothing", args: []) }
            return .ctor(tag: "Just", args: [try MarCivil.dateOf(s, days)])
        }
        env.define("dateToIso",   .fn(dateToIso));   env.define("Date.toIso",   .fn(dateToIso))
        env.define("dateFromIso", .fn(dateFromIso)); env.define("Date.fromIso", .fn(dateFromIso))

        // The day a Time falls on in UTC, and midnight UTC of a Date.
        let dateFromTime = MarFn.native(1) { args in
            guard case .time(let ms) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "Time", got: Eval.typeOf(args[0]))
            }
            return try MarCivil.dateOf("Date.fromTime", MarCivil.fdiv(ms, MarCivil.msPerDay))
        }
        let dateToTime = MarFn.native(1) { args in
            try MarCivil.timeOf("Date.toTime", try oneDate(args[0]) * MarCivil.msPerDay)
        }
        env.define("dateFromTime", .fn(dateFromTime)); env.define("Date.fromTime", .fn(dateFromTime))
        env.define("dateToTime",   .fn(dateToTime));   env.define("Date.toTime",   .fn(dateToTime))

        // Date.today: the device's clock read in the device's time zone.
        let dateToday = MarEffect(tag: "dateToday") {
            let ms = Int((Date().timeIntervalSince1970 * 1000).rounded(.down))
            return try MarCivil.dateOf("Date.today", MarCivil.localDay(ms, .autoupdatingCurrent))
        }
        env.define("dateToday",  .effect(dateToday))
        env.define("Date.today", .effect(dateToday))

        // MARK: JSON encode / decode
        env.define("jsonDecode", .fn(MarFn.native(1) { args in
            guard case .string(let raw) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "String", got: Eval.typeOf(args[0]))
            }
            do {
                let any = try MarJSONCodec.parseJSONExact(raw)
                return .ctor(tag: "Ok", args: [try MarJSONCodec.jsonToMar(any)])
            } catch let e as MarRuntimeError {
                // Already Mar's own sentence -- a number the language cannot
                // hold, say. whyNotJSON is for FOUNDATION's failures, and
                // running it over this one replaced a precise message with a
                // guess about the document's syntax.
                return .ctor(tag: "Err", args: [.string(e.errorDescription ?? "the document is not valid JSON")])
            } catch {
                // Mar's sentence, not Foundation's: see internal/runtime/json.go.
                // `localizedDescription` made the value a program receives depend
                // on the PHONE'S LANGUAGE.
                return .ctor(tag: "Err",
                             args: [.string(MarWire.whyNotJSON(error))])
            }
        }))
        env.define("JSON.decode", env.lookup("jsonDecode")!)

        env.define("jsonEncode", .fn(MarFn.native(1) { args in
            // A Decimal.Division is a QUESTION, not a number: the inert exact
            // quotient, waiting for Decimal.rounded or withRemainder to say how
            // much precision the answer gets. It has no JSON form, and the
            // other two runtimes refuse it with this sentence.
            //
            // This side used to encode it as null -- silently, because
            // marToJSON cannot throw -- so `JSON.encode { q = 1.0 / 3.0 }`
            // shipped {"q":null} off the phone and the receiver got a null
            // where a number belonged. Nothing anywhere said so.
            // Word for word what the other two say. Naming the field would be
            // more helpful and is deliberately NOT done here: any runtime could
            // name it, so one runtime saying more is a divergence rather than
            // platform chrome. Add it to all three or to none.
            if let bad = MarJSONCodec.unencodable(args[0]) {
                throw MarRuntimeError.message(MarJSONCodec.noJSONFormMessage(bad))
            }
            do {
                return .string(try MarJSONCodec.jsonText(args[0]))
            } catch {
                // Not the host's message: `localizedDescription` here is
                // Foundation's, and it changes with the phone's language, so
                // the same value would fail differently per device. The other
                // two runtimes cannot reach this at all (a Mar value is a
                // finite tree with no cycles), which is why the sentence says
                // what is true rather than quoting a serializer.
                throw MarRuntimeError.message("JSON.encode failed: the value cannot be written as JSON")
            }
        }))
        env.define("JSON.encode", env.lookup("jsonEncode")!)

        // MARK: Entity / Repo stubs
        //
        // These exist server-side; the client never invokes them, but
        // shared modules may still mention them at top level. We give
        // each a value that survives evaluation without errors.
        let entityStub = MarFn.native(2) { _ in .ctor(tag: "__Entity", args: []) }
        env.define("entityDefine",  .fn(entityStub))
        env.define("Entity.define", .fn(entityStub))

        let colSerial = MarValue.ctor(tag: "__Column", args: [.string("serial")])
        env.define("entitySerial",  colSerial)
        env.define("Entity.serial", colSerial)

        let colCtor = MarFn.native(1) { _ in .ctor(tag: "__Column", args: [.string("?")]) }
        env.define("entityInt",       .fn(colCtor)); env.define("Entity.int",       .fn(colCtor))
        env.define("entityText",      .fn(colCtor)); env.define("Entity.text",      .fn(colCtor))
        env.define("entityBool",      .fn(colCtor)); env.define("Entity.bool",      .fn(colCtor))
        env.define("entityTimestamp", .fn(colCtor)); env.define("Entity.timestamp", .fn(colCtor))
        env.define("entityDate",      .fn(colCtor)); env.define("Entity.date",      .fn(colCtor))
        let decimalColCtor = MarFn.native(2) { _ in .ctor(tag: "__Column", args: [.string("?")]) }
        env.define("entityDecimal", .fn(decimalColCtor)); env.define("Entity.decimal", .fn(decimalColCtor))
        // enum takes the allowed constructors plus the constraint. Missing here
        // (and on the web) until 2026-07-20: a shared module declaring an enum
        // column typechecked and then died on the client, because the schema is
        // server-only but the module that DECLARES it still has to evaluate.
        let enumColCtor = MarFn.native(2) { _ in .ctor(tag: "__Column", args: [.string("?")]) }
        env.define("entityEnum", .fn(enumColCtor)); env.define("Entity.enum", .fn(enumColCtor))

        let constraintStub = MarValue.ctor(tag: "__Constraint", args: [])
        env.define("entityNotNull",  constraintStub)
        env.define("Entity.notNull", constraintStub)

        let repoServerOnly: (String) -> MarFn = { name in
            MarFn.native(1) { _ in
                .effect(MarEffect(tag: name) {
                    throw MarRuntimeError.message("\(name) runs only server-side")
                })
            }
        }
        env.define("repoAll",          .fn(repoServerOnly("Repo.all")))
        env.define("Repo.all",         .fn(repoServerOnly("Repo.all")))
        env.define("repoFindById",     .fn(MarFn.native(2) { _ in
            .effect(MarEffect(tag: "Repo.findById") { throw MarRuntimeError.message("Repo.findById runs only server-side") })
        }))
        env.define("Repo.findById",    env.lookup("repoFindById")!)
        env.define("repoCreate",       .fn(MarFn.native(2) { _ in
            .effect(MarEffect(tag: "Repo.create") { throw MarRuntimeError.message("Repo.create runs only server-side") })
        }))
        env.define("Repo.create",      env.lookup("repoCreate")!)

        // MARK: Service, RPC over HTTP

        // Service.declare VERB "path" : a typed RPC contract carrying the
        // HTTP verb and URL pattern. The client never runs the handler; it
        // only needs the verb + path so Service.call can build the request.
        // The verb is the chosen Method ctor's tag (GET/POST/…); the path
        // is the pattern, which may carry typed `{name:Type}` params.
        // Mirrors the JS runtime's `serviceDeclare` (verb + path on the
        // __Service ctor) and the Go VService{Verb, Path}.
        let serviceDeclare = MarFn.native(2) { args in
            guard case .ctor(let verb, _) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "HTTP method", got: Eval.typeOf(args[0]))
            }
            let path = asString(args[1])
            return .ctor(tag: "__Service", args: [.string(verb), .string(path)])
        }
        env.define("serviceDeclare",  .fn(serviceDeclare))
        env.define("Service.declare", .fn(serviceDeclare))

        // Service.implement : Service req resp -> (req -> Effect resp) -> ExposedService
        // Browser/iOS-side, the handler never runs: service handlers
        // live on the server. We just return the contract back so the
        // value evaluates and Service.call still sees the verb + path.
        let serviceImplement = MarFn.native(2) { args in args[0] }
        env.define("serviceImplement",  .fn(serviceImplement))
        env.define("Service.implement", .fn(serviceImplement))

        // Service.call : Service req resp -> req -> (Result Service.Error resp -> msg) -> Effect
        //
        // Builds the request from the contract's verb + path, mirroring
        // buildServiceRequest in internal/jsserve/runtime.js: typed
        // `{name:Type}` path params are substituted into the URL from the
        // request record's fields; the remaining fields ride in a single
        // query param `q` = JSON of those fields (GET / DELETE) or in the
        // JSON body (POST / PUT / PATCH). A `()` request sends no body.
        let serviceCall = MarFn.native(3) { args in
            let svc = args[0]
            let req = args[1]
            let toMsg = args[2]
            return .effect(MarEffect(tag: "serviceCall") {
                guard case .ctor("__Service", let svcArgs) = svc,
                      svcArgs.count == 2,
                      case .string(let verb) = svcArgs[0],
                      case .string(let pattern) = svcArgs[1] else {
                    throw MarRuntimeError.message("Service.call: not a service contract")
                }
                let built = buildServiceRequest(verb: verb, pattern: pattern, req: req)
                MarHTTP.fireService(method: verb, request: built, toMsg: toMsg,
                                    reply: MarDispatcher.shared.replyTo())
                return .unit
            })
        }
        env.define("serviceCall",  .fn(serviceCall))
        env.define("Service.call", .fn(serviceCall))

        // MARK: Http.get / Http.post
        let httpGet = MarFn.native(2) { args in
            let url = asString(args[0])
            let toMsg = args[1]
            return .effect(MarEffect(tag: "httpGet") {
                MarHTTP.fire(method: "GET", url: url, body: nil, toMsg: toMsg, reply: MarDispatcher.shared.replyTo())
                return .unit
            })
        }
        env.define("httpGet",  .fn(httpGet))
        env.define("Http.get", .fn(httpGet))

        let httpPost = MarFn.native(3) { args in
            let url = asString(args[0])
            let body = asString(args[1])
            let toMsg = args[2]
            return .effect(MarEffect(tag: "httpPost") {
                MarHTTP.fire(method: "POST", url: url, body: body, toMsg: toMsg, reply: MarDispatcher.shared.replyTo())
                return .unit
            })
        }
        env.define("httpPost",  .fn(httpPost))
        env.define("Http.post", .fn(httpPost))

        // MARK: Auth, passwordless email-code

        // Auth.config: server-side this captures the user entity +
        // signup hook into a global. iOS-side we additionally pull the
        // `signInPage` field's path off: Page.protected reads it as
        // the redirect target when the user has no session. Stashed
        // into AppContext so StackShell can read it at render time.
        let authConfig = MarFn.native(1) { args in
            if case .record(let fs, _) = args[0],
               let pageVal = fs["signInPage"],
               case .ctor(_, let pageArgs) = pageVal,
               let firstArg = pageArgs.first,
               case .string(let path) = firstArg {
                MainActor.assumeIsolated {
                    AppContext.shared.signInPath = path
                }
            }
            return .ctor(tag: "__Auth", args: [args[0]])
        }
        env.define("authConfig",  .fn(authConfig))
        env.define("Auth.config", .fn(authConfig))

        // Auth.protect : Service -> (req -> user -> Effect) -> ExposedService
        // Server-side wraps the handler with a session-validating
        // middleware. iOS-side, just returns the contract: handlers
        // run on the server, never on the device.
        let authProtect = MarFn.native(2) { args in args[0] }
        env.define("authProtect",  .fn(authProtect))
        env.define("Auth.protect", .fn(authProtect))

        // PROPOSAL stubs (see docs/authorization-proposal.md).
        // Authorization always runs server-side; iOS just returns
        // the contract unchanged so the call chain evaluates.
        let authRequireRole = MarFn.native(2) { args in args[1] }
        env.define("authRequireRole",  .fn(authRequireRole))
        env.define("Auth.requireRole", .fn(authRequireRole))

        let authAuthorize = MarFn.native(3) { args in args[2] }
        env.define("authAuthorize",  .fn(authAuthorize))
        env.define("Auth.authorize", .fn(authAuthorize))

        let authRequireOwner = MarFn.native(3) { args in args[2] }
        env.define("authRequireOwner",  .fn(authRequireOwner))
        env.define("Auth.requireOwner", .fn(authRequireOwner))

        // Auth.requestCode : { email } -> (Result Service.Error Auth.RequestOutcome -> msg) -> Effect
        // Domain codes become typed outcomes in the Ok; transport is a
        // Service.Error in the Err. CodeSent never reveals whether the
        // email has an account.
        let authRequestCode = MarFn.native(2) { args in
            let req = args[0]
            let toMsg = args[1]
            return .effect(MarEffect(tag: "Auth.requestCode") {
                MarHTTP.fireAuthOutcome(path: "/_auth/request-code",
                                        body: req,
                                        outcomes: MarHTTP.requestCodeOutcomes,
                                        toMsg: toMsg,
                                        reply: MarDispatcher.shared.replyTo())
                return .unit
            })
        }
        env.define("authRequestCode",  .fn(authRequestCode))
        env.define("Auth.requestCode", .fn(authRequestCode))

        // Auth.verifyCode : { email, code } -> (Result Service.Error (Auth.VerifyOutcome user) -> msg) -> Effect
        let authVerifyCode = MarFn.native(2) { args in
            let req = args[0]
            let toMsg = args[1]
            return .effect(MarEffect(tag: "Auth.verifyCode") {
                MarHTTP.fireAuthOutcome(path: "/_auth/verify-code",
                                        body: req,
                                        outcomes: MarHTTP.verifyCodeOutcomes,
                                        toMsg: toMsg,
                                        reply: MarDispatcher.shared.replyTo())
                return .unit
            })
        }
        env.define("authVerifyCode",  .fn(authVerifyCode))
        env.define("Auth.verifyCode", .fn(authVerifyCode))

        // Auth.logout : (Result String () -> msg) -> Effect
        //
        // Optimistic logout: dispatches Ok(()) IMMEDIATELY and
        // fires the server POST in the background fire-and-forget.
        // See the JS counterpart for the full rationale; in short,
        // operators reported "Sign out feels stuck on slow networks"
        // because the previous flow waited for the server before
        // any UI update. Production apps (Gmail / Slack / Twitter)
        // all logout-then-navigate before the server responds.
        //
        // MarHTTP.fireLogout sends the POST without coupling it to the
        // dispatch, which is exactly the coupling we want to break here.
        let authLogout = MarFn.native(1) { args in
            let toMsg = args[0]
            return .effect(MarEffect(tag: "Auth.logout") {
                let reply = MarDispatcher.shared.replyTo()
                Task { @MainActor in
                    // Fire-and-forget POST carrying the Bearer, so the server
                    // deletes the right session row. Then the Keychain token
                    // and any session cookie go, so the user is locally
                    // signed out either way: a POST that never lands leaves
                    // a row on the server until it expires, and the phone
                    // holds nothing that could use it.
                    MarHTTP.fireLogout()
                    // Clear the cached user IMMEDIATELY so any
                    // Page.protected gate re-evaluating right after
                    // sees "no user" and bounces to sign-in. And move
                    // authEpoch, so a question a gate sent with the old
                    // token cannot answer "signed in" after this.
                    AppContext.shared.forgetUser()
                    AppContext.shared.currentUser = .ctor(tag: "Nothing", args: [])
                    MarSharedRegistry.followSession(nil, answer: false)
                    // Dispatch Ok(()) so the mar update fires its
                    // post-logout action (typically Auth.completeSignIn).
                    let msg = (try? Eval.apply(toMsg, .ctor(tag: "Ok", args: [.unit]))) ?? .unit
                    reply(msg)
                }
                return .unit
            })
        }
        env.define("authLogout",  .fn(authLogout))
        env.define("Auth.logout", .fn(authLogout))

        // Auth.me : (Result String (Maybe User) -> msg) -> Effect
        // GET semantics, `null` body → Nothing, JSON object → Just user.
        let authMe = MarFn.native(1) { args in
            let toMsg = args[0]
            return .effect(MarEffect(tag: "Auth.me") {
                MarHTTP.fireAuthMe(toMsg: toMsg, reply: MarDispatcher.shared.replyTo())
                return .unit
            })
        }
        env.define("authMe",  .fn(authMe))
        env.define("Auth.me", .fn(authMe))

        // Web-first subsystems (native on iOS): the 2D canvas draw-list, the
        // chip-audio synth, and the Gamepad / Keyboard / Device input +
        // capability sources. Registered from their own files to keep this
        // dispatch table readable.
        MarBuiltinCtors.register(env)
        MarMath.register(env)
        MarCanvas.register(env)
        MarSound.register(env)
        MarInput.register(env)

        return env
    }

    // MARK: View builtins

    private static func registerViewBuiltins(_ env: Env) {
        // Helper to read attrs out of a `List Attr` argument. Each Attr
        // is a record { name: String, value: <opaque> } produced by
        // the modifier builtins below.
        func collectAttrs(_ list: MarValue) -> [MarView.Attr] {
            guard case .list(let xs) = list else { return [] }
            var out: [MarView.Attr] = []
            for x in xs {
                if case .record(let fs, _) = x,
                   case .string(let name) = fs["name"] ?? .unit {
                    out.append(MarView.Attr(name: name, value: fs["value"] ?? .unit))
                }
            }
            return out
        }

        func childrenList(_ list: MarValue) -> [MarView] {
            guard case .list(let xs) = list else { return [] }
            return xs.compactMap {
                if case .view(let v) = $0 { return v } else { return nil }
            }
        }

        // 2-arg native: (List Attr, List View) -> View. Used by every
        // UI.* container that accepts both a modifiers list and a
        // children list (navigationStack / uiSection / hstack / vstack).
        func container(_ tag: String) -> MarFn {
            MarFn.native(2) { args in
                .view(MarView(
                    tag: tag,
                    attrs: collectAttrs(args[0]),
                    children: childrenList(args[1]),
                    text: "",
                    msg: nil,
                    key: nil
                ))
            }
        }

        // Shared helper: builds a `{name, value}` record, the runtime
        // shape of an Attr. Used by submit / input-kind attrs below
        // and by the UI.* container modifiers further down.
        func makeAttr(_ name: String, _ value: MarValue) -> MarValue {
            .record(
                fields: ["name": .string(name), "value": value],
                order: ["name", "value"]
            )
        }
        let flagAttr: (String) -> MarValue = { name in makeAttr(name, .unit) }

        // UI.submit : msg -> Attr, declarative event hookup. The
        // renderer reads this attr and wires it to SwiftUI's
        // `.onSubmit` modifier (Return/Done/Go on the keyboard).
        let viewSubmit = MarFn.native(1) { args in makeAttr("submit", args[0]) }
        env.define("viewSubmit", .fn(viewSubmit))

        // Input-kind attrs (UI.email / .password / .newPassword /
        // .numeric / .oneTimeCode). MarRenderer translates these into
        // SwiftUI modifiers: `.keyboardType`, `.textContentType`,
        // `.autocapitalization`, etc., so iOS keyboards and Keychain
        // behave the same way Safari/Chrome do on the web.
        env.define("viewEmail",       flagAttr("inputKindEmail"))
        env.define("viewPassword",    flagAttr("inputKindPassword"))
        env.define("viewNewPassword", flagAttr("inputKindNewPassword"))
        env.define("viewNumeric",     flagAttr("inputKindNumeric"))
        // iOS-only: enables the "Code from Mail" / SMS one-time-code
        // suggestion above the keyboard. Composes with `numeric` so a
        // 6-digit code field uses both: `[ numeric, oneTimeCode ]`.
        // The renderer (MarRenderer.swift) maps this to
        // `.textContentType = .oneTimeCode`.
        env.define("viewOneTimeCode", flagAttr("inputKindOneTimeCode"))

        // ---------- UI module: SwiftUI-style declarative vocabulary ----------
        //
        // Mirror of the Go runtime's UI builtins. Same VView tags as
        // the JS runtime emits ("navigationStack", "form", "uiList",
        // "uiSection", "hstack", "vstack", "textField"). The iOS
        // renderer (MarRenderer.swift) recognizes these tags and
        // produces real SwiftUI primitives: NavigationStack, Form,
        // List, Section, HStack/VStack, TextField: with platform
        // chrome (safe areas, swipe-back, table styling) for free.

        // Helper: 1-arg container that takes only children (no attrs).
        func contentOnlyContainer(_ tag: String) -> MarFn {
            MarFn.native(1) { args in
                .view(MarView(
                    tag: tag,
                    attrs: [],
                    children: childrenList(args[0]),
                    text: "",
                    msg: nil,
                    key: nil
                ))
            }
        }

        // Containers
        env.define("navigationStack",    .fn(container("navigationStack")))
        env.define("UI.navigationStack", .fn(container("navigationStack")))
        env.define("form",        .fn(contentOnlyContainer("form")))
        env.define("UI.form",     .fn(contentOnlyContainer("form")))
        env.define("list",        .fn(container("uiList")))
        env.define("UI.list",     .fn(container("uiList")))
        env.define("uiSection",   .fn(container("uiSection")))
        env.define("UI.section",  .fn(container("uiSection")))
        env.define("uiKeyedList", .fn(container("uiKeyedList")))
        env.define("UI.keyedList", .fn(container("uiKeyedList")))
        env.define("hstack",      .fn(container("hstack")))
        env.define("UI.hstack",   .fn(container("hstack")))
        env.define("vstack",      .fn(container("vstack")))
        env.define("UI.vstack",   .fn(container("vstack")))

        // textField : List Attr -> String placeholder -> String value -> (String -> msg) -> View msg
        let uiTextField = MarFn.native(4) { args in
            var attrs = collectAttrs(args[0])
            attrs.append(MarView.Attr(name: "placeholder", value: args[1]))
            let value: String
            if case .string(let s) = args[2] { value = s } else { value = "" }
            return .view(MarView(
                tag: "textField",
                attrs: attrs,
                children: [],
                text: value,
                msg: args[3],
                key: nil
            ))
        }
        env.define("textField",    .fn(uiTextField))
        env.define("UI.textField", .fn(uiTextField))

        // textArea : List Attr -> String placeholder -> String value -> (String -> msg) -> View msg
        // Multi-line variant of textField. Same wire shape, just a
        // different `tag` for MarRenderer to swap TextField for
        // TextEditor (or any platform-native multi-line control).
        let uiTextArea = MarFn.native(4) { args in
            var attrs = collectAttrs(args[0])
            attrs.append(MarView.Attr(name: "placeholder", value: args[1]))
            let value: String
            if case .string(let s) = args[2] { value = s } else { value = "" }
            return .view(MarView(
                tag: "textArea",
                attrs: attrs,
                children: [],
                text: value,
                msg: args[3],
                key: nil
            ))
        }
        env.define("textArea",    .fn(uiTextArea))
        env.define("UI.textArea", .fn(uiTextArea))

        // picker : List Attr -> a -> List a -> (a -> String) -> (a -> msg) -> View msg
        // Single-selection field for enum-like inputs that have
        // too many variants to render as a stack of toggles. The
        // selected value, option list, and labeling function ride
        // along as attrs so the renderer can rebuild the option
        // list and resolve the picked value at dispatch time.
        // iOS: SwiftUI Picker (menu / wheel). Web: <select>.
        let uiPicker = MarFn.native(5) { args in
            var attrs = collectAttrs(args[0])
            attrs.append(MarView.Attr(name: "selected", value: args[1]))
            attrs.append(MarView.Attr(name: "options", value: args[2]))
            attrs.append(MarView.Attr(name: "toLabel", value: args[3]))
            return .view(MarView(
                tag: "picker",
                attrs: attrs,
                children: [],
                text: "",
                msg: args[4],
                key: nil
            ))
        }
        env.define("picker",    .fn(uiPicker))
        env.define("UI.picker", .fn(uiPicker))

        // datePicker : List Attr -> Date -> (Date -> msg) -> View msg
        // Date-only field. The Date rides along as the `value` attr; the
        // renderer shows a SwiftUI DatePicker (date only) and hands the
        // picked day back as a Date through `(Date -> msg)`.
        let uiDatePicker = MarFn.native(3) { args in
            var attrs = collectAttrs(args[0])
            attrs.append(MarView.Attr(name: "value", value: args[1]))
            return .view(MarView(
                tag: "datePicker",
                attrs: attrs,
                children: [],
                text: "",
                msg: args[2],
                key: nil
            ))
        }
        env.define("datePicker",    .fn(uiDatePicker))
        env.define("UI.datePicker", .fn(uiDatePicker))

        // text: plain text leaf. The attrs list carries the
        // universal layout attrs (width / height); `text [width
        // fill] "..."` is the equal-columns idiom.
        let uiText = MarFn.native(2) { args in
            let attrs = collectAttrs(args[0])
            let s: String
            if case .string(let str) = args[1] { s = str } else { s = "" }
            return .view(MarView(
                tag: "text", attrs: attrs, children: [], text: s, msg: nil, key: nil
            ))
        }
        env.define("uiText",  .fn(uiText))
        env.define("UI.text", .fn(uiText))

        // UI.button : List Attr -> msg -> String -> View msg
        let uiButton = MarFn.native(3) { args in
            let label: String
            if case .string(let s) = args[2] { label = s } else { label = "" }
            return .view(MarView(
                tag: "button",
                attrs: collectAttrs(args[0]),
                children: [],
                text: label,
                msg: args[1],
                key: nil
            ))
        }
        env.define("uiButton",  .fn(uiButton))
        env.define("UI.button", .fn(uiButton))

        // UI.disabled : Bool -> Attr, greys out an interactive view
        // (today: button) and suppresses dispatch. Symmetric for
        // true/false so user code can pass a derived Bool without
        // building the attrs list conditionally.
        let uiDisabled = MarFn.native(1) { args in
            makeAttr("disabled", args[0])
        }
        env.define("uiDisabled",  .fn(uiDisabled))
        env.define("UI.disabled", .fn(uiDisabled))

        // UI.keyed : String -> View msg -> KeyedView msg
        // Wraps a regular View with a stable identity (the key
        // string) so it can be a child of UI.keyedList. The
        // distinction is compile-time only: at runtime we just
        // append a `key` attr to the inner MarView. MarRenderer
        // reads it back when feeding rows into SwiftUI's ForEach
        // as the row\'s `.id`, so .onMove / .onDelete animate the
        // correct row across mutations.
        //
        // Returns a copy with attrs extended so callers that hold
        // a reference to the unwrapped view don\'t see side-effects.
        let uiKeyed = MarFn.native(2) { args in
            guard case .string(let keyStr) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "String", got: Eval.typeOf(args[0]))
            }
            guard case .view(let view) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "View", got: Eval.typeOf(args[1]))
            }
            var attrs = view.attrs
            attrs.append(MarView.Attr(name: "key", value: .string(keyStr)))
            return .view(MarView(
                tag: view.tag,
                attrs: attrs,
                children: view.children,
                text: view.text,
                msg: view.msg,
                key: view.key
            ))
        }
        env.define("uiKeyed",  .fn(uiKeyed))
        env.define("UI.keyed", .fn(uiKeyed))

        // UI.onMove : Bool -> (Int -> Int -> msg) -> Attr KeyedList
        // Reorder gesture for `list`. Bool = "edit mode active"
        // (rows show drag affordance), function = `(from, to) ->
        // msg` callback. Bundled into one attr so the type system
        // guarantees both are declared together.
        //
        // Stored as a record { editing, handler } so the renderer
        // can pull both off in one place. On iOS this maps to
        // `.onMove { ... }` + `editMode` environment.
        let uiOnMove = MarFn.native(2) { args in
            var fields: [String: MarValue] = [:]
            fields["editing"] = args[0]
            fields["handler"] = args[1]
            return makeAttr("onMove", .record(fields: fields, order: ["editing", "handler"]))
        }
        env.define("uiOnMove",  .fn(uiOnMove))
        env.define("UI.onMove", .fn(uiOnMove))

        // UI.onDelete : Bool -> (Int -> msg) -> Attr Section
        // Per-row delete affordance. Bool = "edit mode active"; when
        // True, SwiftUI's edit-mode minus button shows on every row.
        // When False, swipe-to-delete reveals the destructive action
        // (the standard iOS Mail/Notes pattern).
        //
        // Same packing shape as onMove so both can be set on the same
        // section without conflict. The Swift renderer wires this to
        // SwiftUI's native `.onDelete` modifier on ForEach, which
        // gives swipe + edit-mode + accessibility for free.
        let uiOnDelete = MarFn.native(2) { args in
            var fields: [String: MarValue] = [:]
            fields["editing"] = args[0]
            fields["handler"] = args[1]
            return makeAttr("onDelete", .record(fields: fields, order: ["editing", "handler"]))
        }
        env.define("uiOnDelete",  .fn(uiOnDelete))
        env.define("UI.onDelete", .fn(uiOnDelete))

        // title / subtitle: heading + secondary heading. Reuse the
        // existing "title" / "subtitle" tags so the renderer's
        // existing branches apply (.font(.title2) / .font(.headline)).
        let uiTitle = MarFn.native(1) { args in
            let s: String
            if case .string(let str) = args[0] { s = str } else { s = "" }
            return .view(MarView(tag: "title", attrs: [], children: [], text: s, msg: nil, key: nil))
        }
        env.define("uiTitle",  .fn(uiTitle))
        env.define("UI.title", .fn(uiTitle))

        let uiSubtitle = MarFn.native(1) { args in
            let s: String
            if case .string(let str) = args[0] { s = str } else { s = "" }
            return .view(MarView(tag: "subtitle", attrs: [], children: [], text: s, msg: nil, key: nil))
        }
        env.define("uiSubtitle",  .fn(uiSubtitle))
        env.define("UI.subtitle", .fn(uiSubtitle))

        // errorText: destructive-intent message (red + semi-bold).
        // Same leaf shape as text/title/subtitle; MarRenderer's
        // "errorText" case applies the visual treatment.
        let uiErrorText = MarFn.native(1) { args in
            let s: String
            if case .string(let str) = args[0] { s = str } else { s = "" }
            return .view(MarView(tag: "errorText", attrs: [], children: [], text: s, msg: nil, key: nil))
        }
        env.define("uiErrorText",  .fn(uiErrorText))
        env.define("UI.errorText", .fn(uiErrorText))

        // image : List (Attr Image) -> { src, alt } -> View msg
        // Carries src + alt (and any size/fit/cover attrs) on an "image"
        // view; MarRenderer's "image" case renders an AsyncImage. alt is
        // a required record field, never optional.
        let uiImage = MarFn.native(2) { args in
            var attrs = collectAttrs(args[0])
            var src = ""
            var alt = ""
            if case .record(let fields, _) = args[1] {
                if case .string(let s)? = fields["src"] { src = s }
                if case .string(let a)? = fields["alt"] { alt = a }
            }
            attrs.append(MarView.Attr(name: "src", value: .string(src)))
            attrs.append(MarView.Attr(name: "alt", value: .string(alt)))
            return .view(MarView(tag: "image", attrs: attrs, children: [], text: "", msg: nil, key: nil))
        }
        env.define("uiImage",  .fn(uiImage))
        env.define("UI.image", .fn(uiImage))

        // paragraph : List (Inline msg) -> View msg
        //
        // A flowing block of inline atoms. The `span` children carry
        // their own inline attrs; MarRenderer's `paragraph` case folds
        // them into one AttributedString (run styling + tappable
        // links), mirroring the .mar-paragraph / .mar-inline-* CSS on
        // web. `childrenList` unwraps the list of span views.
        let uiParagraph = MarFn.native(1) { args in
            return .view(MarView(
                tag: "paragraph",
                attrs: [],
                children: childrenList(args[0]),
                text: "",
                msg: nil, key: nil))
        }
        env.define("uiParagraph",  .fn(uiParagraph))
        env.define("UI.paragraph", .fn(uiParagraph))

        // span : List (Attr Inline) -> String -> Inline msg
        //
        // One styled run inside a paragraph: carries the inline attrs
        // (bold / italic / strikethrough / code / link) plus its text.
        // MarRenderer reads them when building the paragraph's
        // AttributedString.
        let uiSpan = MarFn.native(2) { args in
            let attrs = collectAttrs(args[0])
            let s: String
            if case .string(let str) = args[1] { s = str } else { s = "" }
            return .view(MarView(
                tag: "span",
                attrs: attrs,
                children: [],
                text: s,
                msg: nil, key: nil))
        }
        env.define("uiSpan",  .fn(uiSpan))
        env.define("UI.span", .fn(uiSpan))

        // Inline attrs. Bare markers (bold / italic / strikethrough /
        // code) carry no payload; `link` carries the destination URL.
        env.define("inlineBold",          flagAttr("inlineBold"))
        env.define("UI.bold",             flagAttr("inlineBold"))
        env.define("inlineItalic",        flagAttr("inlineItalic"))
        env.define("UI.italic",           flagAttr("inlineItalic"))
        env.define("inlineStrikethrough", flagAttr("inlineStrikethrough"))
        env.define("UI.strikethrough",    flagAttr("inlineStrikethrough"))
        env.define("inlineCode",          flagAttr("inlineCode"))
        env.define("UI.code",             flagAttr("inlineCode"))
        let inlineLink = MarFn.native(1) { args in makeAttr("inlineLink", args[0]) }
        env.define("inlineLink",  .fn(inlineLink))
        env.define("UI.link",     .fn(inlineLink))

        // chars / lines: sizing units. Build a record with __unit
        // and amount fields; the renderer dispatches on __unit to
        // pick .frame(maxWidth:) (chars) or .frame(idealHeight:)
        // (lines). Type-level the Mar code already prevents mixing
        // dimensions (chars only flows into width, lines only into
        // height), so the renderer just trusts the unit it sees.
        let uiChars = MarFn.native(1) { args in
            let n: Int
            if case .int(let i) = args[0] { n = i } else { n = 0 }
            return .record(
                fields: ["__unit": .string("chars"), "amount": .int(n)],
                order: ["__unit", "amount"]
            )
        }
        env.define("uiChars", .fn(uiChars))
        env.define("UI.chars", .fn(uiChars))
        let uiLines = MarFn.native(1) { args in
            let n: Int
            if case .int(let i) = args[0] { n = i } else { n = 0 }
            return .record(
                fields: ["__unit": .string("lines"), "amount": .int(n)],
                order: ["__unit", "amount"]
            )
        }
        env.define("uiLines", .fn(uiLines))
        env.define("UI.lines", .fn(uiLines))

        // fill: the axis-polymorphic "take the available space"
        // sizing value. Same __unit-tagged shape as chars/lines so
        // the renderer dispatches on one field; amount unused.
        let uiFillVal: MarValue = .record(
            fields: ["__unit": .string("fill"), "amount": .int(0)],
            order: ["__unit", "amount"]
        )
        env.define("uiFill", uiFillVal)
        env.define("UI.fill", uiFillVal)

        // width / height: the universal sizing attrs. The renderer
        // reads the Size value via attrLength helpers: chars/lines
        // map to .frame sizes on inputs, fill to .frame(maxWidth/
        // maxHeight: .infinity) on any view.
        let uiWidth = MarFn.native(1) { args in
            return makeAttr("width", args[0])
        }
        env.define("uiWidth", .fn(uiWidth))
        env.define("UI.width", .fn(uiWidth))
        let uiHeight = MarFn.native(1) { args in
            return makeAttr("height", args[0])
        }
        env.define("uiHeight", .fn(uiHeight))
        env.define("UI.height", .fn(uiHeight))

        // align: cross-axis alignment for a stack's hugging
        // children. Value is a plain alignment-name string; the
        // renderer maps it onto the VStack/HStack alignment
        // parameter, honoring only the axis that matches the stack.
        let uiAlign = MarFn.native(1) { args in
            return makeAttr("align", args[0])
        }
        env.define("uiAlign", .fn(uiAlign))
        env.define("UI.align", .fn(uiAlign))
        env.define("uiLeading", .string("leading"))
        env.define("UI.leading", .string("leading"))
        env.define("uiCenter", .string("center"))
        env.define("UI.center", .string("center"))
        env.define("uiTrailing", .string("trailing"))
        env.define("UI.trailing", .string("trailing"))
        env.define("uiTop", .string("top"))
        env.define("UI.top", .string("top"))
        env.define("uiBottom", .string("bottom"))
        env.define("UI.bottom", .string("bottom"))

        // px: pixel sizing unit for images (mirrors chars/lines,
        // tagged "px"). size: the image's frame, w by h (imageBox).
        // fit/cover: content-mode flags (CSS object-fit vocabulary;
        // "cover", not "fill", which is the sizing value above).
        // MarRenderer's "image" case reads these.
        let uiPx = MarFn.native(1) { args in
            let n: Int
            if case .int(let i) = args[0] { n = i } else { n = 0 }
            return .record(
                fields: ["__unit": .string("px"), "amount": .int(n)],
                order: ["__unit", "amount"]
            )
        }
        env.define("uiPx", .fn(uiPx))
        env.define("UI.px", .fn(uiPx))
        let uiSize = MarFn.native(2) { args in
            return makeAttr("size", .record(fields: ["w": args[0], "h": args[1]], order: ["w", "h"]))
        }
        env.define("uiSize", .fn(uiSize))
        env.define("UI.size", .fn(uiSize))
        env.define("uiFit",  flagAttr("contentModeFit"))
        env.define("UI.fit",  flagAttr("contentModeFit"))
        env.define("uiCover", flagAttr("contentModeCover"))
        env.define("UI.cover", flagAttr("contentModeCover"))

        // navigationLink : Path r -> r -> View msg -> View msg
        // Mirror of SwiftUI's NavigationLink. The typed Path +
        // record build the destination URL via the same
        // path-pattern machinery as linkTo; the child View is the
        // tappable label. The renderer wires this to
        // `NavigationLink(value:){content}` which pushes onto the
        // ambient NavigationStack: swipe-back and the chevron come
        // for free.
        let uiNavigationLink = MarFn.native(4) { args in
            var attrs = collectAttrs(args[0])
            guard case .string(let src) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "Path", got: Eval.typeOf(args[1]))
            }
            let pattern = MarPath.parse(src)
            let url = try MarPath.build(pattern, params: args[2])
            guard case .view(let child) = args[3] else {
                throw MarRuntimeError.typeMismatch(expected: "View", got: Eval.typeOf(args[3]))
            }
            attrs.append(MarView.Attr(name: "href", value: .string(url)))
            return .view(MarView(
                tag: "navigationLink",
                attrs: attrs,
                children: [child],
                text: "",
                msg: nil,
                key: nil
            ))
        }
        env.define("uiNavigationLink",  .fn(uiNavigationLink))
        env.define("UI.navigationLink", .fn(uiNavigationLink))

        // empty : View msg, no-op placeholder (renders as
        // EmptyView / display:none).
        let uiEmptyView = MarValue.view(MarView(
            tag: "empty", attrs: [], children: [], text: "", msg: nil, key: nil
        ))
        env.define("uiEmpty",  uiEmptyView)
        env.define("UI.empty", uiEmptyView)

        // spacer : View msg, SwiftUI's `Spacer()`. Expands along
        // the containing stack's main axis to push siblings apart.
        let uiSpacerView = MarValue.view(MarView(
            tag: "spacer", attrs: [], children: [], text: "", msg: nil, key: nil
        ))
        env.define("uiSpacer",  uiSpacerView)
        env.define("UI.spacer", uiSpacerView)

        // toggle : List Attr -> String -> Bool -> (Bool -> msg) -> View msg
        // Mirror of SwiftUI's Toggle. The current state lives in
        // the `isOn` attr; the label sits in `text`; the
        // `Bool -> msg` callback is the bound message. Renderer
        // builds an actual SwiftUI Toggle whose binding dispatches
        // `msg(newValue)` on flip. The leading attrs list carries
        // `disabled` (and future modifiers) so the API matches
        // every other interactive primitive.
        let uiToggle = MarFn.native(4) { args in
            var attrs = collectAttrs(args[0])
            let label: String
            if case .string(let s) = args[1] { label = s } else { label = "" }
            let isOn: Bool
            if case .bool(let b) = args[2] { isOn = b } else { isOn = false }
            attrs.append(MarView.Attr(name: "isOn", value: .bool(isOn)))
            return .view(MarView(
                tag: "toggle",
                attrs: attrs,
                children: [],
                text: label,
                msg: args[3],
                key: nil
            ))
        }
        env.define("uiToggle",  .fn(uiToggle))
        env.define("UI.toggle", .fn(uiToggle))

        // centered : View msg -> View msg
        // Wraps the child in a "centered" view tag: renderer maps
        // to .frame(maxWidth: .infinity, maxHeight: .infinity,
        // alignment: .center) on iOS, flex-center on web.
        let uiCentered = MarFn.native(1) { args in
            guard case .view(let child) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "View", got: Eval.typeOf(args[0]))
            }
            return .view(MarView(
                tag: "centered",
                attrs: [],
                children: [child],
                text: "",
                msg: nil,
                key: nil
            ))
        }
        env.define("uiCentered",  .fn(uiCentered))
        env.define("UI.centered", .fn(uiCentered))

        // sheet : { open, onDismiss, outlet } -> List (View msg) -> View msg
        //
        // iOS page-sheet modal. Mirrors SwiftUI's `.sheet(isPresented:)`.
        // The renderer (MarRenderer.swift) reads the open/outlet attrs
        // and the dismiss Msg, and applies `.sheet(isPresented:)` to
        // the parent view with the sheet's children as content. Same
        // semantic as web: parent owns open/closed state.
        let uiSheet = MarFn.native(2) { args in
            guard case .record(let fs, _) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "{ open, onDismiss, outlet }", got: Eval.typeOf(args[0]))
            }
            guard case .list(let kids) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "List (View msg)", got: Eval.typeOf(args[1]))
            }
            let children: [MarView] = kids.compactMap { v in
                if case .view(let mv) = v { return mv } else { return nil }
            }
            let attrs: [MarView.Attr] = [
                MarView.Attr(name: "open",   value: fs["open"] ?? .bool(false)),
                MarView.Attr(name: "outlet", value: fs["outlet"] ?? .string(""))
            ]
            return .view(MarView(
                tag: "sheet",
                attrs: attrs,
                children: children,
                text: "",
                msg: fs["onDismiss"],   // dispatched on dismissal
                key: nil
            ))
        }
        env.define("uiSheet",  .fn(uiSheet))
        env.define("UI.sheet", .fn(uiSheet))

        // UI.confirm : { title, confirmLabel, destructive,
        //                onConfirm, onCancel } -> View msg
        //
        // Modal destructive-action confirmation. iOS renderer maps
        // this to SwiftUI's `.confirmationDialog(title:isPresented:)`
        // modifier (which on iPhone slides up from the bottom, on
        // iPad anchors centered). The role: .destructive button
        // bubbles up the system red automatically.
        //
        // Both message handlers stashed as attrs because the view
        // has two dispatch paths (confirm / cancel) and MarView's
        // single `msg` slot can hold only one. The renderer reads
        // both off attrs when wiring the dialog buttons.
        let uiConfirm = MarFn.native(1) { args in
            guard case .record(let fs, _) = args[0] else {
                throw MarRuntimeError.typeMismatch(
                    expected: "{ title, confirmLabel, destructive, onConfirm, onCancel }",
                    got: Eval.typeOf(args[0]))
            }
            let attrs: [MarView.Attr] = [
                MarView.Attr(name: "title",        value: fs["title"]        ?? .string("")),
                MarView.Attr(name: "confirmLabel", value: fs["confirmLabel"] ?? .string("")),
                MarView.Attr(name: "destructive",  value: fs["destructive"]  ?? .bool(false)),
                MarView.Attr(name: "onConfirm",    value: fs["onConfirm"]    ?? .unit),
                MarView.Attr(name: "onCancel",     value: fs["onCancel"]     ?? .unit)
            ]
            return .view(MarView(
                tag: "confirmDialog",
                attrs: attrs,
                children: [],
                text: "",
                msg: nil,
                key: nil
            ))
        }
        env.define("uiConfirm",  .fn(uiConfirm))
        env.define("UI.confirm", .fn(uiConfirm))

        // Modifier attrs: produce VAttr values consumed by the
        // matching container's renderer.
        let navTitleCtor = MarFn.native(1) { args in makeAttr("navigationTitle", args[0]) }
        env.define("navigationTitle",    .fn(navTitleCtor))
        env.define("UI.navigationTitle", .fn(navTitleCtor))

        // topBarTrailing / topBarLeading: toolbar items at the
        // trailing / leading edge of the top bar. Match SwiftUI's
        // `.topBarTrailing` / `.topBarLeading` placement (iOS 17+).
        let topBarTrailingCtor = MarFn.native(1) { args in makeAttr("topBarTrailing", args[0]) }
        env.define("uiTopBarTrailing", .fn(topBarTrailingCtor))
        env.define("UI.topBarTrailing", .fn(topBarTrailingCtor))

        let topBarLeadingCtor = MarFn.native(1) { args in makeAttr("topBarLeading", args[0]) }
        env.define("uiTopBarLeading", .fn(topBarLeadingCtor))
        env.define("UI.topBarLeading", .fn(topBarLeadingCtor))

        let headerCtor = MarFn.native(1) { args in makeAttr("header", args[0]) }
        env.define("header",    .fn(headerCtor))
        env.define("UI.header", .fn(headerCtor))

        let footerCtor = MarFn.native(1) { args in makeAttr("footer", args[0]) }
        env.define("footer",    .fn(footerCtor))
        env.define("UI.footer", .fn(footerCtor))

        // numericCode bundles `numeric` + `oneTimeCode` as a single
        // flag: common OTP / 2FA case. Renderer expands it.
        env.define("numericCode",    flagAttr("inputKindNumericCode"))
        env.define("UI.numericCode", flagAttr("inputKindNumericCode"))

        // Re-expose existing input-kind / submit attrs under UI.*
        // so user code that lives entirely in the SwiftUI-style
        // vocabulary doesn't need a separate `import View`.
        env.define("UI.email",       flagAttr("inputKindEmail"))
        env.define("UI.password",    flagAttr("inputKindPassword"))
        env.define("UI.newPassword", flagAttr("inputKindNewPassword"))
        env.define("UI.numeric",     flagAttr("inputKindNumeric"))
        env.define("UI.oneTimeCode", flagAttr("inputKindOneTimeCode"))
        env.define("UI.submit",      .fn(viewSubmit))
    }

    // MARK: - Coercion helpers

    // MARK: Service request building
    //
    // Mirrors buildServiceRequest in internal/jsserve/runtime.js. Turns a
    // contract's verb + path pattern and the request value into a concrete
    // URL and (optionally) a JSON body. Typed `{name:Type}` params are
    // substituted into the URL; the remaining fields ride in the query
    // (`q` JSON param, for GET / DELETE) or the JSON body (POST / PUT /
    // PATCH). A `()` request yields no body.

    struct ServiceRequest {
        let url: String
        let body: String?
    }

    /// A request buildServiceRequest will not build: `message` is the
    /// ServerError the Service.call delivers instead of sending anything.
    struct ServicePathRefusal: Error {
        let message: String
    }

    /// The values a `{name:Type}` param cannot take, and the sentence each
    /// gets. A param fills exactly one segment of the path, and these do not
    /// stay one. Empty, it is no segment at all: as the first segment it
    /// turns the path into `//host`, which URL resolution reads as another
    /// server, and anywhere else it leaves a `//` that the server redirects
    /// to the path without it. "." and ".." are dot segments, which a browser
    /// removes before sending and the server redirects away, so the call
    /// would reach another path. Refusing them keeps every request on the
    /// app's server and on the service the contract names.
    ///
    /// Keep the sentences identical to pathParamRefusal in
    /// internal/jsserve/runtime.js; parityfixture.ServicePathCases holds both.
    static func pathParamRefusal(name: String, value: String) -> ServicePathRefusal? {
        switch value {
        case "":
            return ServicePathRefusal(message: "{\(name)} in the path cannot be empty")
        case ".", "..":
            return ServicePathRefusal(message: "{\(name)} in the path cannot be \"\(value)\"")
        default:
            return nil
        }
    }

    @MainActor
    static func buildServiceRequest(
        verb: String, pattern: String, req: MarValue
    ) -> Result<ServiceRequest, ServicePathRefusal> {
        // Working copy of the record's fields (empty for a `()` request).
        var fields: [String: MarValue] = [:]
        var isObj = false
        if case .record(let fs, _) = req {
            fields = fs
            isObj = true
        }

        // Substitute `{name:Type}` segments out of the path and drop the
        // consumed fields. Bare segments pass through verbatim.
        var hadParam = false
        var segs: [String] = []
        for seg in pattern.split(separator: "/", omittingEmptySubsequences: true) {
            let s = String(seg)
            guard s.hasPrefix("{"), s.hasSuffix("}") else { segs.append(s); continue }
            let inner = s.dropFirst().dropLast()
            guard let colon = inner.firstIndex(of: ":") else { segs.append(s); continue }
            let name = String(inner[inner.startIndex..<colon])
            hadParam = true
            let value = pathParamString(fields[name])
            if let refusal = pathParamRefusal(name: name, value: value) {
                return .failure(refusal)
            }
            // The same encoder linkTo and Nav.* use, via MarPath. This had
            // its own, mirroring JS encodeURIComponent, so a service call
            // and a link to the same value asked for different URLs.
            segs.append(MarPath.encodePathComponent(value))
            fields.removeValue(forKey: name)
        }
        let url = "/" + segs.joined(separator: "/")

        let restEmpty = fields.isEmpty
        if verb == "GET" || verb == "DELETE" {
            if !restEmpty {
                let json = jsonString(forFields: fields, from: req)
                return .success(ServiceRequest(url: url + "?q=" + percentEncodeQueryValue(json), body: nil))
            }
            return .success(ServiceRequest(url: url, body: nil))
        }
        // POST / PUT / PATCH
        if !isObj {
            // A non-record request value (rare): the whole value is the body.
            return .success(ServiceRequest(url: url, body: jsonStringWhole(req)))
        }
        if restEmpty && hadParam {
            return .success(ServiceRequest(url: url, body: nil))
        }
        return .success(ServiceRequest(url: url, body: jsonString(forFields: fields, from: req)))
    }

    /// Renders a single value for a `{name:Type}` URL segment. Mirrors the
    /// JS pathParamString / Go encodePathSegment: String raw, Int/Bool as
    /// their literal, enum ctor lowercased; absent field → "".
    private static func pathParamString(_ v: MarValue?) -> String {
        guard let v else { return "" }
        switch v {
        case .string(let s): return s
        case .int(let n):    return String(n)
        case .bool(let b):   return b ? "true" : "false"
        case .ctor(let tag, _): return tag.lowercased()
        default:             return ""
        }
    }

    /// JSON-encode the surviving fields, preserving the original record's
    /// declaration order minus the consumed path params.
    private static func jsonString(forFields fields: [String: MarValue], from req: MarValue) -> String {
        var order: [String] = []
        if case .record(_, let ord) = req {
            order = ord.filter { fields[$0] != nil }
        }
        if order.isEmpty { order = Array(fields.keys) }
        let rec = MarValue.record(fields: fields, order: order)
        return jsonStringWhole(rec)
    }

    private static func jsonStringWhole(_ v: MarValue) -> String {
        (try? MarJSONCodec.jsonText(v)) ?? "null"
    }

    /// encodeURIComponent for a path segment. URLComponents would
    /// re-interpret reserved characters, so we percent-encode against an
    /// explicit allowed set that matches JS encodeURIComponent.
    private static func percentEncodeQueryValue(_ s: String) -> String {
        s.addingPercentEncoding(withAllowedCharacters: uriComponentAllowed) ?? s
    }

    /// Characters JS encodeURIComponent leaves untouched: unreserved set
    /// A-Z a-z 0-9 - _ . ! ~ * ' ( ). Everything else is percent-encoded.
    private static let uriComponentAllowed: CharacterSet = {
        var set = CharacterSet()
        set.formUnion(.alphanumerics)
        set.insert(charactersIn: "-_.!~*'()")
        return set
    }()

    /// One name over two element types. The elements decide for a non-empty
    /// list, they all share a type, so the first one settles it, which keeps
    /// this right even where a call site was never elaborated. `empty` is the
    /// answer no value can supply, so the typechecker supplies it.
    @MainActor
    static func numericFold(
        _ dec: @escaping (MarDec, MarDec) throws -> MarDec,
        _ ints: @escaping (Int, Int) throws -> Int,
        _ empty: MarValue
    ) -> MarFn {
        MarFn.native(1) { args in
            guard case .list(let xs) = args[0] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[0]))
            }
            guard !xs.isEmpty else { return empty }
            return try foldNumbers(xs, dec, ints)
        }
    }

    /// numericFold with a `number` dictionary ahead of the list: on an empty
    /// list it answers the dictionary applied to unit (0 for a sum, 1 for a
    /// product), which is the caller's member, and on any other it answers as
    /// numericFold does.
    @MainActor
    static func numericFoldWith(
        _ dec: @escaping (MarDec, MarDec) throws -> MarDec,
        _ ints: @escaping (Int, Int) throws -> Int,
        _ unit: Int
    ) -> MarFn {
        MarFn.native(2) { args in
            guard case .list(let xs) = args[1] else {
                throw MarRuntimeError.typeMismatch(expected: "List", got: Eval.typeOf(args[1]))
            }
            guard !xs.isEmpty else { return try Eval.apply(args[0], .int(unit)) }
            return try foldNumbers(xs, dec, ints)
        }
    }

    /// The fold itself, over a list with at least one element: the first one
    /// settles the member.
    static func foldNumbers(
        _ xs: [MarValue],
        _ dec: (MarDec, MarDec) throws -> MarDec,
        _ ints: (Int, Int) throws -> Int
    ) throws -> MarValue {
        let first = xs[0]
        if case .decimal(let d0) = first {
            var acc = d0
            for x in xs.dropFirst() {
                guard case .decimal(let d) = x else {
                    throw MarRuntimeError.typeMismatch(expected: "Decimal", got: Eval.typeOf(x))
                }
                acc = try dec(acc, d)
            }
            return .decimal(acc)
        }
        var acc = asInt(first)
        for x in xs.dropFirst() {
            guard case .int(let n) = x else {
                throw MarRuntimeError.typeMismatch(expected: "Int", got: Eval.typeOf(x))
            }
            acc = try ints(acc, n)
        }
        return .int(acc)
    }

    static func asInt(_ v: MarValue) -> Int {
        switch v {
        case .int(let n): return n
        default: return 0
        }
    }
    static func asBool(_ v: MarValue) -> Bool {
        if case .bool(let b) = v { return b }
        return false
    }
    static func asString(_ v: MarValue) -> String {
        if case .string(let s) = v { return s }
        return ""
    }

    /// The box UI.image takes, in points: the rule the web's .mar-image CSS
    /// and applyImageAttrs draw, so an image has the same box on both.
    ///
    /// - `declared` is the `size` attr (w by h). It is a frame that keeps
    ///   its place: known before the file arrives, never wider than the
    ///   space it sits in, and its w:h shape when it shrinks. A side of 0 or
    ///   less is no frame.
    /// - `natural` is the picture's own size, known once the file has
    ///   arrived. Without a frame the image shows at that width, never wider
    ///   than the space and never enlarged.
    /// - `fills.width` is `width fill`: the box spans the available width at
    ///   the same shape, enlarging if it has to.
    /// - `fills.height` is `height fill`: the box takes the height offered,
    ///   as the web's flex grow and stretch give it. Without a frame its
    ///   width then follows that height at the picture's shape, as the
    ///   browser works out a picture's width from its height.
    /// - `offered` is the width and height the container offers; nil on a
    ///   side it does not say. A height nobody offers is not filled: the
    ///   height follows the shape, as with no `height fill`.
    ///
    /// Before the file arrives an image with no frame is as wide and as tall
    /// as its fills make it, and 0 on a side it does not fill.
    static func imageBox(declared: (w: Double, h: Double)?,
                         natural: (w: Double, h: Double)?,
                         fills: (width: Bool, height: Bool),
                         offered: (width: Double?, height: Double?)) -> (w: Double, h: Double) {
        let room = offered.width.flatMap { $0.isFinite && $0 >= 0 ? $0 : nil }
        let tall = fills.height ? offered.height.flatMap { $0.isFinite && $0 >= 0 ? $0 : nil } : nil
        let framed = declared.flatMap { $0.w > 0 && $0.h > 0 ? $0 : nil }
        guard let shape = framed ?? natural.flatMap({ $0.w > 0 && $0.h > 0 ? $0 : nil }) else {
            return (fills.width ? (room ?? 0) : 0, tall ?? 0)
        }
        let width: Double
        if fills.width {
            width = room ?? shape.w
        } else if framed == nil, let tall {
            width = min(tall * shape.w / shape.h, room ?? .infinity)
        } else {
            width = min(shape.w, room ?? shape.w)
        }
        return (width, tall ?? width * shape.h / shape.w)
    }
}
// swiftlint:enable type_body_length function_body_length cyclomatic_complexity
