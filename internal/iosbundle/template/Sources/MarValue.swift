// Runtime values for the mar interpreter: direct port of the JS
// `VInt / VString / VRecord / VCtor / VFn / VView / VEffect / ...`
// constructors in internal/jsserve/runtime.js.
//
// Indirect enum so we can store recursive shapes (records of records,
// list of values, ctor args, etc.) without manual boxing. MarFn and
// MarEffect are reference types because they carry mutable state
// (partial application, native closures over the environment).

import Foundation

// `@unchecked Sendable` because MarValue carries reference types
// (MarFn / MarEffect) that hold native closures the compiler can't
// prove are concurrency-safe. In practice they're treated as
// immutable values: once constructed, no mutation crosses actor
// boundaries: the dispatch loop reads them on @MainActor and
// URLSession completion handlers re-enter @MainActor before
// touching them again. Letting Swift 6 infer Sendable would force
// us to refactor the runtime model unnecessarily; this conformance
// captures the invariant we actually rely on.
// NOT `indirect enum` as a whole: a blanket `indirect` heap-boxes EVERY value,
// including `.int`, behind an allocation + ARC retain/release. A canvas frame
// builds millions of MarValues (every `rect x y w h c` is 5 scalar args, times
// hundreds of shapes), so that boxing dominated the interpreter: it's why iOS
// native (20fps) trailed the same tree-walk running on JavaScriptCore in the
// web view (30fps): JSC tags small ints and doesn't refcount them; we were
// heap-allocating them. Only `.view` embeds a MarValue BY VALUE directly
// (MarView.msg is `MarValue?`), so only it needs `indirect` to break the
// size recursion. Every other case holds MarValues through an Array /
// Dictionary / class (`.list`, `.record`, `.ctor`, `.fn`, …): those are
// already references, so the enum stays finite-sized and scalars live inline
// on the stack with no allocation and no ARC traffic.
enum MarValue: @unchecked Sendable {
    case int(Int)
    case string(String)
    case bool(Bool)
    case unit
    /// Time interval, a whole number of milliseconds inside the range of
    /// Int. Built only via the Time.* smart constructors and Time.diff;
    /// user code never coerces a number into one directly. Wire format is
    /// `{"__duration": ms}`.
    case duration(Int)
    /// Absolute moment, Unix milliseconds. Built via Time.now or
    /// Time.fromIso. Wire format is `{"__time": "ISO 8601"}`.
    case time(Int)
    /// A day of the calendar, with no time of day and no time zone: days
    /// from 1970-01-01, 0000-01-01 to 9999-12-31. Built through
    /// MarCivil.dateOf. Wire format is `{"__date": "2026-11-17"}`.
    case date(Int)
    /// A rotation, carried as deci-degrees in 0..3599. Built only via
    /// Math.degrees / .deciDegrees / .turns, so the unit is named at
    /// construction and nowhere else (ADR 0029). The representation is
    /// normative, it fixes the resolution, but not observable, since no
    /// builtin hands it back. Wire format: `{"__angle": 450}`.
    case angle(Int)
    /// A single Unicode scalar value: Elm-style Char, NOT a grapheme
    /// cluster. We use `Unicode.Scalar` (not Swift's default
    /// `Character`) so semantics line up exactly with Go's `rune` and
    /// what JS yields when it spreads a string: `String.toList "🇧🇷"` gives two Chars, not
    /// one. Wire format: `{"__char": "x"}`.
    case char(Unicode.Scalar)
    /// Exact base-10 number (see MarDecimal.swift). Wire format:
    /// `{"__dec": "1.50"}`, a string, never a JSON number.
    case decimal(MarDec)
    /// The inert exact quotient `/` produces. Opaque: no codec, no
    /// arithmetic, not comparable: only Decimal.rounded / exact /
    /// withRemainder turn it into a value.
    ///
    /// `indirect` for SIZE, not recursion: an enum is as large as its
    /// largest case, and two inline MarDecs (2 x 24 bytes) made EVERY
    /// MarValue 48 bytes, an Int included. Boxed, this rare case costs one
    /// allocation per `/`, and every other value shrinks to 32 bytes (a
    /// stride of 32: 24 for `.decimal` / `.ctor` plus the tag), which is a
    /// third less to copy in every list, record, Dict pair and Env slot.
    indirect case division(num: MarDec, den: MarDec)
    case list([MarValue])
    case tuple([MarValue])
    case record(fields: [String: MarValue], order: [String])

    /// Ordered, polymorphic key-value map (Elm-style `Dict k v`). Pairs
    /// are kept sorted ascending by key per compareMar; the invariant
    /// is rebuilt on every insert / merge by Dict.swift's helpers.
    /// Wire format: `{"__dict": [[k, v], ...]}` (see MarJSONCodec).
    case dict([MarPair])

    /// Ordered set (Elm-style `Set k`). Same comparable-key constraint
    /// and sorted-on-mutation invariant as `.dict`. Wire format:
    /// `{"__set": [k, ...]}`.
    case set([MarValue])

    /// Tagged union constructor. The tag and the args are the whole identity,
    /// the same as Go's `VCtor{Tag, Args}` and the browser's
    /// `(tag, args) => ({k:'C', tag, args})`. The args are a MarArgs, which
    /// decides how they are held (see there); build one from an array with
    /// `.ctor(tag:args:)` below, as every builtin does.
    case ctor(tag: String, args: MarArgs)

    case fn(MarFn)
    /// The one case that embeds a MarValue by value (via MarView.msg :
    /// MarValue?), so it alone carries `indirect` to keep the enum finite.
    indirect case view(MarView)
    case effect(MarEffect)
}

extension MarValue {
    /// A constructor value from its arguments as an array, which is how the
    /// loader, the builtins and the codecs build one. Overloads the case by
    /// the type of `args`: an array lands here, a MarArgs (one taken from
    /// another constructor) goes to the case as it is.
    static func ctor(tag: String, args: [MarValue]) -> MarValue {
        .ctor(tag: tag, args: MarArgs(args, chains: !MarArgs.neverChains(tag)))
    }
}

/// The arguments of a constructor value: an array, held as it is or, every
/// so many levels of nesting, through a MarArgsBox.
///
/// The box is what keeps releasing a deep value from recursing down the
/// stack. Swift releases a value by recursion: a constructor's argument
/// array frees its elements, an element that is another constructor frees
/// its own array, and so on, with no frame of ours in between to stop it. A
/// chain a program builds without nesting a single call
/// (`List.foldl (\_ acc -> Link acc) End (List.range 1 n)`) took the stack
/// down when it was dropped: 6,000 links on an iPhone app's 1 MB main
/// thread. A box has a deinit, and there MarRelease bounds the stack a
/// release uses (see MarRelease).
///
/// Not every constructor needs one, and a box is one more allocation. Mar
/// types recurse only through custom types, so a value nests without bound
/// only through constructors (and closures and effects, which MarFn and
/// MarEffect cover); a list, tuple, record, Dict or Set nests only as deep
/// as the program's types are written. So `depth` counts the levels a
/// release of these arguments goes down before it meets a deinit of ours,
/// and a constructor is boxed only when that would pass `boxEvery`: a
/// chain of a million links gets a box every 17th link, a tree every 17
/// levels, and `Just 1`, `Rect x y w h` and `Pair a b` none at all.
///
/// The count looks one level into a tuple, a record, or a list or Set of
/// at most `shortList` items (`Got [ a, b ]`), and no further. A longer
/// list or Set, a Dict or a view it takes as deep as `boxEvery`, so a
/// constructor holding one is boxed, one small allocation next to the
/// collection's own, and building a constructor never walks a whole list.
struct MarArgs: RandomAccessCollection {
    private enum Storage {
        case inline([MarValue], depth: UInt8)
        case boxed(MarArgsBox)
    }

    private let storage: Storage

    /// The most levels of nesting a release goes down between two deinits
    /// of ours through constructors. At a few hundred bytes of stack a
    /// level (a record between two constructors included), well inside
    /// MarRelease.reserve.
    static let boxEvery: UInt8 = 16

    /// The most items of a list or Set argument the count looks into.
    static let shortList = 4

    /// Maybe and Result. The checker keeps every user type from declaring
    /// these constructors (bareBuiltinCtors), and neither type holds itself,
    /// so they nest only as deep as the program's types: never boxed,
    /// however deep what they hold. The constructors they sit between are
    /// still counted through them. `Ok items` and `Just record` from a
    /// decoder or Dict.get cost what they always did.
    @inline(__always)
    static func neverChains(_ tag: String) -> Bool {
        tag == "Just" || tag == "Ok" || tag == "Err"
    }

    /// `chains` false: held inline whatever the depth (neverChains).
    init(_ items: [MarValue], chains: Bool) {
        var deepest: UInt8 = 0
        for v in items {
            let d = MarArgs.depth(of: v)
            if d > deepest { deepest = d }
        }
        if chains && deepest >= MarArgs.boxEvery {
            storage = .boxed(MarArgsBox(items))
        } else {
            storage = .inline(items, depth: deepest == .max ? deepest : deepest + 1)
        }
    }

    /// The levels a release of these arguments goes down before it meets a
    /// deinit of ours: 0 when they are boxed or there are none.
    var depth: UInt8 {
        switch storage {
        case .inline(let items, let depth): return items.isEmpty ? 0 : depth
        case .boxed: return 0
        }
    }

    /// The levels a release of `v` goes down before it meets a deinit of
    /// ours, as far as it can be told without walking a collection.
    private static func depth(of v: MarValue) -> UInt8 {
        switch v {
        case .ctor(_, let args):
            return args.depth
        case .tuple(let xs):
            var deepest: UInt8 = 0
            for x in xs { deepest = Swift.max(deepest, shallowDepth(of: x)) }
            return xs.isEmpty ? 0 : (deepest == .max ? deepest : deepest + 1)
        case .record(let fields, _):
            var deepest: UInt8 = 0
            for x in fields.values { deepest = Swift.max(deepest, shallowDepth(of: x)) }
            return fields.isEmpty ? 0 : (deepest == .max ? deepest : deepest + 1)
        case .list(let xs), .set(let xs):
            if xs.isEmpty { return 0 }
            if xs.count > shortList { return boxEvery }
            var deepest: UInt8 = 0
            for x in xs { deepest = Swift.max(deepest, shallowDepth(of: x)) }
            return deepest == .max ? deepest : deepest + 1
        case .dict(let pairs):
            return pairs.isEmpty ? 0 : boxEvery
        case .view:
            return boxEvery
        default:
            return 0
        }
    }

    /// `depth(of:)` for the elements of a tuple or record: a constructor's
    /// own count, and `boxEvery` for anything else that holds values.
    private static func shallowDepth(of v: MarValue) -> UInt8 {
        switch v {
        case .ctor(_, let args):
            return args.depth
        case .tuple(let xs), .list(let xs), .set(let xs):
            return xs.isEmpty ? 0 : boxEvery
        case .record(let fields, _):
            return fields.isEmpty ? 0 : boxEvery
        case .dict(let pairs):
            return pairs.isEmpty ? 0 : boxEvery
        case .view:
            return boxEvery
        default:
            return 0
        }
    }

    /// The arguments as an array.
    var items: [MarValue] {
        switch storage {
        case .inline(let items, _): return items
        case .boxed(let box): return box.items
        }
    }

    var startIndex: Int { 0 }
    var endIndex: Int { count }

    var count: Int {
        switch storage {
        case .inline(let items, _): return items.count
        case .boxed(let box): return box.items.count
        }
    }

    var isEmpty: Bool { count == 0 }

    subscript(position: Int) -> MarValue {
        switch storage {
        case .inline(let items, _): return items[position]
        case .boxed(let box): return box.items[position]
        }
    }

    func makeIterator() -> IndexingIterator<[MarValue]> { items.makeIterator() }
}

/// The arguments of a constructor that MarArgs boxes, for the deinit.
final class MarArgsBox {
    let items: [MarValue]

    init(_ items: [MarValue]) {
        self.items = items
    }

    deinit {
        if let release = MarRelease.mustHold() {
            release.pointee.held.append(.values(items))
        }
    }
}

/// One entry of a `.dict`. A struct rather than a `(MarValue, MarValue)`
/// tuple, for speed alone: an Array of tuples is copied and destroyed through
/// the Swift runtime's GENERIC tuple witnesses, which walk the tuple's metadata
/// for every element, while a struct gets value witnesses compiled for it.
/// Dict.insert and Dict.update copy the whole pair array on every call (a Dict
/// is an immutable value, so the old one is still referenced), and that copy,
/// plus destroying the previous version, was most of the interpreter's time on
/// a Dict-heavy fold.
struct MarPair {
    var key: MarValue
    var value: MarValue
}

// MARK: - Functions (with native + interpreted variants)

/// Reference type so `applied` accumulates across partial applications
/// without copying the whole closure on every step. Mirrors the JS
/// `apply` function's `concat([arg])` pattern but in-place isn't safe
/// because the caller might re-apply the same partial twice, so we
/// always return a fresh MarFn from `apply` instead of mutating.
///
/// `applied`, `env` and `native` are what a chain of functions nests
/// through (a closure whose frame holds the previous closure, a partial
/// application of a partial application, a Random generator built on the
/// previous one), so the deinit hands them to MarRelease when the stack is
/// low.
final class MarFn {
    let arity: Int
    let applied: [MarValue]
    let params: [String]?              // nil for natives
    let body: Expr?                    // nil for natives
    let env: Env?                      // nil for natives
    let native: (@MainActor ([MarValue]) throws -> MarValue)?

    init(arity: Int,
         applied: [MarValue],
         params: [String]?,
         body: Expr?,
         env: Env?,
         native: (@MainActor ([MarValue]) throws -> MarValue)?) {
        self.arity = arity
        self.applied = applied
        self.params = params
        self.body = body
        self.env = env
        self.native = native
    }

    deinit {
        if let release = MarRelease.mustHold() {
            if !applied.isEmpty { release.pointee.held.append(.values(applied)) }
            if let env { release.pointee.held.append(.env(env)) }
            if let native { release.pointee.held.append(.native(native)) }
        }
    }

    /// Native function constructor: used by Builtins to register
    /// arithmetic, view ctors, effect helpers, etc.
    /// A builtin runs on the main actor. That is not a new constraint, it is
    /// the one that already held: the only dispatch anywhere in this template
    /// is DispatchQueue.main.async, and evaluation is entered from view bodies
    /// and from dispatch, both of which are main. Saying it here rather than
    /// at each of the ten call sites is the difference between a rule and ten
    /// reminders -- and it is what lets MarSharedRegistry and MarPath hold
    /// global state without a lock and without `nonisolated(unsafe)`, which
    /// would silence Swift 6 rather than answer it.
    static func native(_ arity: Int,
                       _ fn: @escaping @MainActor ([MarValue]) throws -> MarValue) -> MarFn {
        MarFn(arity: arity, applied: [], params: nil, body: nil, env: nil, native: fn)
    }

    /// Interpreted closure: produced by `ELambda` evaluation.
    static func closure(params: [String], body: Expr, env: Env) -> MarFn {
        MarFn(arity: params.count,
              applied: [],
              params: params,
              body: body,
              env: env,
              native: nil)
    }
}

// MARK: - View nodes

/// View AST: produced by UI.* builtins, consumed by the SwiftUI
/// renderer. Mirrors the JS `VView` shape exactly so the wire
/// semantics (which lives entirely in the user's mar code) translates
/// to native rendering without surprises.
struct MarView {
    let tag: String
    let attrs: [Attr]
    let children: [MarView]
    let text: String
    /// For `button`: the Msg to dispatch on tap.
    /// For `textField`: a `String -> Msg` function applied to the
    ///   new text on each keystroke.
    /// nil for everything else.
    let msg: MarValue?
    /// Reserved for future keyed-diff support; currently always nil.
    let key: String?

    struct Attr {
        let name: String
        let value: MarValue
    }
}

extension MarView {
    /// What a view's `width` and `height` attrs ask for, read by the web's
    /// rule (applyLayoutAttrs and readLengthAttr in runtime.js): the first
    /// attr of each name decides. `fill` takes the room the container offers
    /// on that axis; `chars N` makes the view N times as wide as a "0" of
    /// its font and `lines N` N lines of its font tall, CSS's `ch` and `lh`.
    /// A negative count is no size, as CSS drops a negative width.
    struct Sizing: Equatable {
        enum Width: Equatable { case fill, chars(Int) }
        enum Height: Equatable { case fill, lines(Int) }
        var width: Width?
        var height: Height?

        /// The axes on which the view has a box of its own to fill: one it
        /// counts (`chars`, `lines`), or one it fills where its container
        /// gives that axis (`widthGiven`, `heightGiven`; ADR 0044 for the
        /// height). A view whose chrome is drawn around its content, a
        /// button, stretches that content over these axes, so the chrome is
        /// as large as the box, as the web's <button> is.
        func box(widthGiven: Bool, heightGiven: Bool) -> (width: Bool, height: Bool) {
            let width: Bool
            switch self.width {
            case .chars?: width = true
            case .fill?: width = widthGiven
            case nil: width = false
            }
            let height: Bool
            switch self.height {
            case .lines?: height = true
            case .fill?: height = heightGiven
            case nil: height = false
            }
            return (width, height)
        }
    }

    /// The views that size themselves, which the web's applyLayoutAttrs
    /// leaves to their own pipelines: a field's or a picker's `chars` is a
    /// cap on its width and a text area's `lines` its rows (applySizing),
    /// and an image takes its `size` (ADR 0043). On them only `fill` is a
    /// layout size.
    static let sizesItself: Set<String> = ["image", "textField", "textArea", "picker", "datePicker"]

    /// The view's layout size, by the rule above.
    var sizing: Sizing {
        var sizing = Sizing()
        if let (unit, amount) = lengthAttr("width") {
            switch unit {
            case "fill": sizing.width = .fill
            case "chars" where amount >= 0 && !MarView.sizesItself.contains(tag): sizing.width = .chars(amount)
            default: break
            }
        }
        if let (unit, amount) = lengthAttr("height") {
            switch unit {
            case "fill": sizing.height = .fill
            case "lines" where amount >= 0 && !MarView.sizesItself.contains(tag): sizing.height = .lines(amount)
            default: break
            }
        }
        return sizing
    }

    /// The unit and amount of the first attr named `name`, nil when there is
    /// none or it is not a size: what readLengthAttr reads on the web, for
    /// the layout here and for the inputs' own sizing.
    func lengthAttr(_ name: String) -> (String, Int)? {
        guard let attr = attrs.first(where: { $0.name == name }),
              case .record(let fields, _) = attr.value,
              case .string(let unit)? = fields["__unit"],
              case .int(let amount)? = fields["amount"] else {
            return nil
        }
        return (unit, amount)
    }
}

/// The runs of `text` a line cannot break inside, in order: the text between
/// two line-break opportunities (Unicode's line-breaking rules, which the
/// browser's and the phone's text layout both follow), each without the
/// spaces that end it, since those hang past the end of a line. CSS lays a
/// box's text out at the box's width and lets a run wider than the box
/// overflow it whole, where SwiftUI's Text would break it between letters;
/// MarViewSizing measures these to do as CSS does.
func marUnbreakableRuns(_ text: String) -> [String] {
    let string = text as NSString
    let tokenizer = CFStringTokenizerCreate(
        nil, string as CFString, CFRangeMake(0, string.length), kCFStringTokenizerUnitLineBreak, nil)
    var runs: [String] = []
    while CFStringTokenizerAdvanceToNextToken(tokenizer) != [] {
        let range = CFStringTokenizerGetCurrentTokenRange(tokenizer)
        var run = string.substring(with: NSRange(location: range.location, length: range.length))
        while let last = run.last, last.isWhitespace {
            run.removeLast()
        }
        runs.append(run)
    }
    return runs
}

/// One showing of a UI.confirm dialog, and the one message it sends. On the
/// web each action on the dialog sends exactly one message: the confirm
/// button onConfirm, and the cancel button, a tap outside and Escape onCancel
/// (attachConfirmDialogDispatchers and onOverlayEscape in runtime.js).
/// SwiftUI reports a tap on a dialog button twice: it runs the button's
/// action, and it writes false to the dialog's isPresented, as it does when
/// the dialog goes away without a button (a tap outside, a swipe down). The
/// renderer hands both to `answer`, the dismissal after the button, and the
/// first answer of the showing is the one that is sent.
@MainActor
final class MarConfirmShowing {
    private var settled = false

    /// The message to send for an answer, or nil when this showing has
    /// already been answered or the program has taken the dialog away.
    func answer(_ msg: MarValue) -> MarValue? {
        guard !settled else { return nil }
        settled = true
        return msg
    }

    /// The program took the dialog out of its view: nothing the dialog
    /// reports afterwards is sent, as a dialog the web takes off the page
    /// sends nothing.
    func withdraw() {
        settled = true
    }
}

// MARK: - Effects

/// An Effect is a thunk that may have side-effects (HTTP, DB, etc.)
/// and produces a value. Async effects (Service.call, Http.get) start
/// a background task in `run` and dispatch a Msg via the global
/// MarDispatcher when the response arrives: `run` itself returns
/// `.unit` synchronously.
///
/// `run` captures the effects an effect is made of (Task.map, Task.andThen,
/// Cmd.batch), which is how a chain of effects nests, so the deinit hands it
/// to MarRelease when the stack is low.
final class MarEffect {
    let tag: String
    let run: () throws -> MarValue

    init(tag: String, run: @escaping () throws -> MarValue) {
        self.tag = tag
        self.run = run
    }

    deinit {
        if let release = MarRelease.mustHold() {
            release.pointee.held.append(.run(run))
        }
    }
}

// MARK: - Releasing a deep value

/// How releasing a value stays within the stack, whatever its depth.
///
/// Swift frees a value by recursion: dropping the last reference to an
/// object runs its deinit, then drops what the object holds, which frees
/// those in turn, and so on down. Every level of nesting is a few frames, so
/// a value nested 6,000 deep (a chain of constructors, of closures, of
/// effects) overflowed an iPhone app's 1 MB main thread when it was dropped,
/// a crash the app cannot catch, and an error unwinding past one did the
/// same. No recursion limit applies: List.foldl builds such a value in a
/// loop, without nesting a single call.
///
/// Such a value nests through an object of ours every few levels: a
/// MarArgsBox (MarArgs boxes a constructor's arguments every so many levels
/// of nesting), a MarFn or a MarEffect.
/// The deinit of each calls `mustHold` first. When the stack is down to
/// `reserve`, the deinit hands what its object holds to `held`, as a copy,
/// so dropping the object frees nothing more and the release goes no deeper
/// there. When the stack has room, the deinit first frees whatever is
/// waiting in `held`, one item at a time, each item going down only as far
/// as `reserve` again and handing on the rest; then its own object goes as
/// Swift drops it.
///
/// A chain of any length is so freed in pieces, by a loop, and no release
/// takes the stack below `reserve`. What a deep release left in `held` is
/// freed by the next of these deinits with room on that thread, which while
/// a program runs is at once: every call that builds a closure, an effect
/// or a nested constructor drops one. The objects keep their fields `let`,
/// and that is why the rest waits for the next deinit rather than being
/// freed by the deinit that started the release: a deinit runs before its
/// object's fields are dropped and cannot drop a `let` early, and making
/// MarFn's fields `var` cost every function call about 5% (a retain and a
/// release of what a call reads from them).
///
/// Views are not covered. A view's children are views held in an array,
/// with no object of ours between them, so a view nested thousands deep
/// still releases by recursion; the renderer recurses over the same depth
/// to draw it, so no app shows one.
///
/// The state is per thread: the last reference to a value can go on any
/// thread (a URLSession completion that captured one), and a deinit is not
/// isolated to the main actor.
enum MarRelease {
    /// What a deinit handed over instead of dropping it.
    enum Held {
        case values([MarValue])
        case env(Env)
        case native(@MainActor ([MarValue]) throws -> MarValue)
        case run(() throws -> MarValue)
    }

    struct State {
        /// The lowest stack address a release may reach on this thread: the
        /// bottom of its stack plus `reserve`.
        let floor: UInt
        /// Whether `drain` is running on this thread, so a deinit it causes
        /// does not start another.
        var draining = false
        var held: [Held] = []
    }

    /// Stack a release leaves free. Between two deinits of ours a release
    /// uses a few hundred bytes (a constructor's argument array, a
    /// closure's frame), so this is ample. It is below the evaluator's
    /// reserve (Eval.stackReserve), so a value dropped where evaluation
    /// stopped short of the stack's end still has room to be freed there.
    static let reserve: UInt = 32 * 1024

    private static let key: pthread_key_t = {
        var key = pthread_key_t()
        let status = pthread_key_create(&key) { raw in
            let state = raw.assumingMemoryBound(to: State.self)
            state.deinitialize(count: 1)
            state.deallocate()
        }
        precondition(status == 0, "pthread_key_create: \(status)")
        return key
    }()

    /// Called first by the deinits of MarArgsBox, MarFn and MarEffect.
    /// Returns this thread's state when the stack is low: the caller then
    /// appends what its object holds to `held`. Returns nil when there is
    /// room, after freeing what was held.
    @inline(__always)
    static func mustHold() -> UnsafeMutablePointer<State>? {
        let state = state()
        var here: UInt8 = 0
        let position = withUnsafeMutablePointer(to: &here) { UInt(bitPattern: $0) }
        if position < state.pointee.floor {
            return state
        }
        if !state.pointee.held.isEmpty && !state.pointee.draining {
            drain(state)
        }
        return nil
    }

    /// This thread's state, made the first time a deinit of ours runs on it.
    @inline(__always)
    private static func state() -> UnsafeMutablePointer<State> {
        if let raw = pthread_getspecific(key) {
            return raw.assumingMemoryBound(to: State.self)
        }
        return makeState()
    }

    @inline(never)
    private static func makeState() -> UnsafeMutablePointer<State> {
        let thread = pthread_self()
        let top = UInt(bitPattern: pthread_get_stackaddr_np(thread))
        let size = UInt(pthread_get_stacksize_np(thread))
        let state = UnsafeMutablePointer<State>.allocate(capacity: 1)
        state.initialize(to: State(floor: top > size + reserve ? top - size + reserve : 0))
        pthread_setspecific(key, state)
        return state
    }

    /// Frees what was held, the last first, until nothing is left. Freeing
    /// one item can hold more, which this loop then frees as well.
    @inline(never)
    private static func drain(_ state: UnsafeMutablePointer<State>) {
        state.pointee.draining = true
        while state.pointee.held.popLast() != nil {}
        state.pointee.draining = false
    }
}

// MARK: - Errors

enum MarRuntimeError: Error, LocalizedError {
    case unboundName(String)
    case typeMismatch(expected: String, got: String)
    case applyOnNonFunction
    case noMatch
    case message(String)
    /// Something a CHECKED program cannot do. The Go evaluator drew this line
    /// and kept it -- of its twelve errors only two survived as real program
    /// errors -- and this side had no line at all: a bug in Mar and a mistake
    /// in the user's code arrived in the same voice, so the user read a
    /// sentence that sounded like their fault and the report never came.
    ///
    /// Keep the sentence identical to internalErrorf in internal/runtime and
    /// to marInternal in internal/jsserve/runtime.js; the parity fixture
    /// compares it.
    case internalError(String)

    var errorDescription: String? {
        switch self {
        case .unboundName(let n):           return MarRuntimeError.internalText("unbound name: \(n)")
        case .typeMismatch(let e, let g):   return MarRuntimeError.internalText("type mismatch: expected \(e), got \(g)")
        case .applyOnNonFunction:           return MarRuntimeError.internalText("tried to apply a non-function value")
        case .noMatch:                      return "no case branch matched"
        case .message(let m):               return m
        case .internalError(let m):         return MarRuntimeError.internalText(m)
        }
    }

    /// `noMatch` deliberately stays out of this: a case expression that matched
    /// nothing is the user's program, both clients match on its text, and
    /// there is a test that says so.
    static func internalText(_ what: String) -> String {
        "internal error: " + what +
            " — a checked program cannot do this, so this is a bug in Mar rather than in your code. Please report it."
    }
}

// MARK: - Equality / Comparison
//
// Mirrors `eqValues` and `cmpValues` in runtime.js: used to implement
// `==`, `/=`, `<`, `>`, `<=`, `>=` builtins.

extension MarValue {
    func equalsMar(_ other: MarValue) -> Bool {
        switch (self, other) {
        case (.int(let a),    .int(let b)):    return a == b
        // Numeric equality: 1.50 == 1.5 (scale is display metadata).
        case (.decimal(let a), .decimal(let b)): return DecMath.decCompare(a, b) == 0
        // Scalar-sequence equality, NOT Swift's ==, which is Unicode
        // canonical equivalence and would call the precomposed and combining
        // spellings of one word the same String. MarDict and MarSet key off
        // this, so it decides what a dictionary CONTAINS. UTF-8 encoding is a
        // bijection on scalar sequences, so comparing the bytes IS comparing
        // the scalars, and it is faster. ADR 0038 clause 4.
        case (.string(let a), .string(let b)): return a.utf8.elementsEqual(b.utf8)
        case (.char(let a),   .char(let b)):   return a == b
        // Every constructor wraps into 0..3599, so equality on the
        // representation IS equality of the rotation. Load-bearing: an
        // Angle lives in models, and models go through time travel,
        // App.shared and a rules engine replayed on both sides.
        case (.angle(let a),  .angle(let b)):  return a == b
        // A Duration is milliseconds, so Time.seconds 60 and Time.minutes 1
        // ARE the same interval. A Time is the same moment when it is the
        // same Unix millisecond.
        case (.duration(let a), .duration(let b)): return a == b
        case (.time(let a),   .time(let b)):   return a == b
        case (.date(let a),   .date(let b)):   return a == b
        case (.bool(let a),   .bool(let b)):   return a == b
        case (.unit, .unit):                   return true
        case (.list(let a),   .list(let b)),
             (.tuple(let a),  .tuple(let b)):
            guard a.count == b.count else { return false }
            for (x, y) in zip(a, b) where !x.equalsMar(y) { return false }
            return true
        case (.ctor(let ta, let aa), .ctor(let tb, let ab)):
            guard ta == tb, aa.count == ab.count else { return false }
            for (x, y) in zip(aa, ab) where !x.equalsMar(y) { return false }
            return true
        case (.record(let fa, _), .record(let fb, _)):
            // Same count, and every field of one is in the other with an
            // equal value: the same field names, each compared once.
            guard fa.count == fb.count else { return false }
            for (k, va) in fa {
                guard let vb = fb[k], va.equalsMar(vb) else { return false }
            }
            return true
        case (.dict(let a), .dict(let b)):
            guard a.count == b.count else { return false }
            for (pa, pb) in zip(a, b) {
                if !pa.key.equalsMar(pb.key) { return false }
                if !pa.value.equalsMar(pb.value) { return false }
            }
            return true
        case (.set(let a), .set(let b)):
            guard a.count == b.count else { return false }
            for (x, y) in zip(a, b) where !x.equalsMar(y) { return false }
            return true
        default:
            return false
        }
    }

    /// Three-way comparison used by `<`, `>`, `<=`, `>=`, by `max`/`min`,
    /// and — load-bearing — as the sort key that Dict and Set keep their
    /// entries in. Ordering is the Comparable set: Int, Decimal, String,
    /// Char, and tuples and lists of those. Tuples compare component-wise
    /// left to right; lists compare lexicographically with a proper prefix
    /// less than what extends it, so [1] < [1, 2].
    ///
    /// Two values with no order between them answer 0 here, which reads as
    /// "these are equal". From a checked program that cannot happen: the
    /// Comparable constraint is what keeps records, constructors, functions
    /// and mixed types from arriving. It is loud rather than silent so that
    /// if a compiler bug ever does reach it, there is something to find.
    ///
    /// The wire is the exception: a decoded Set or Dict is built from values
    /// no checker has seen, so WireOrder (MarJSONCodec) refuses items that do
    /// not share one orderable shape before any of them reaches this.
    func compareMar(_ other: MarValue) -> Int {
        do {
            return try compareChecked(other)
        } catch {
            print("mar: comparison: unsupported types (\(error.left) and \(error.right))"
                + " — this is a bug in Mar rather than in your code")
            return 0
        }
    }

    /// The two values compareChecked found no order between, by type name.
    /// Names rather than a sentence, so the log line above and the wire
    /// decoder's refusal each say their own thing.
    struct Unordered: Error {
        let left: String
        let right: String
    }

    /// compareMar, failing where Go's compareValues returns an error and the
    /// web runtime's cmpValues throws: two values that are not one orderable
    /// type, at any depth.
    func compareChecked(_ other: MarValue) throws(Unordered) -> Int {
        switch (self, other) {
        case (.int(let a), .int(let b)):       return a < b ? -1 : (a > b ? 1 : 0)
        case (.decimal(let a), .decimal(let b)):
            return DecMath.decCompare(a, b)
        case (.string(let a), .string(let b)):
            // Lexicographic by scalar. UTF-8 byte order and scalar order are
            // the same order. Swift's own < is canonical and would call two
            // spellings equal. ADR 0038 clause 5.
            if a.utf8.elementsEqual(b.utf8) { return 0 }
            return a.utf8.lexicographicallyPrecedes(b.utf8) ? -1 : 1
        case (.char(let a), .char(let b)):
            return a.value < b.value ? -1 : (a.value > b.value ? 1 : 0)
        case (.tuple(let a), .tuple(let b)) where a.count == b.count:
            // Different arities are different types and never unify, so the
            // `where` holds for every checked program; Go refuses a mismatch.
            for (x, y) in zip(a, b) {
                let c = try x.compareChecked(y)
                if c != 0 { return c }
            }
            return 0
        case (.list(let a), .list(let b)):
            for (x, y) in zip(a, b) {
                let c = try x.compareChecked(y)
                if c != 0 { return c }
            }
            return a.count < b.count ? -1 : (a.count > b.count ? 1 : 0)
        default:
            throw Unordered(left: Eval.typeOf(self), right: Eval.typeOf(other))
        }
    }
}
