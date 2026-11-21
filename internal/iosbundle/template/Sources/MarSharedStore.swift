import Foundation
import Observation

/// Client state that outlives navigation (ADR-0026), mirroring the JS runtime's
/// `sharedStores` in internal/jsserve/runtime.js.
///
/// The web keys a store by the IDENTITY OF THE DEF VALUE: `App.shared { ... }`
/// is a top-level binding, so it evaluates once and everyone holding it holds
/// the same object. `MarValue` is an enum, a value type, so object identity
/// does not exist here. Instead `App.shared` stamps a key onto the ctor it
/// returns, in evaluation order, exactly the way the web's `__originKey`
/// (`shared:0`, `shared:1`) does. Top-level evaluation is dependency-sorted and
/// therefore deterministic, so the same def gets the same key every run.
///
/// The three builtins are deliberately thin: all of the behaviour is here, so
/// there is one place to read when the two runtimes are compared.
/// @MainActor because a store holds the model a live page renders from, and
/// the only dispatch in this template is DispatchQueue.main.async. Under Swift
/// 6 its registry was five errors' worth of unprotected global state; the
/// isolation answers them by stating the rule that already held.
@Observable
@MainActor
final class MarSharedStore {
    /// The store's own model, updated only through `dispatch`.
    private(set) var model: MarValue = .unit

    @ObservationIgnored let key: String
    @ObservationIgnored private let updateFn: MarValue
    @ObservationIgnored private let subscriptionsFn: MarValue

    init(key: String, model: MarValue, updateFn: MarValue, subscriptionsFn: MarValue) {
        self.key = key
        self.model = model
        self.updateFn = updateFn
        self.subscriptionsFn = subscriptionsFn
    }

    /// One message through the store's own update. Returns nothing: callers
    /// react through the registry's observers, so a page cannot accidentally
    /// read a model that a later message has already replaced.
    func dispatch(_ msg: MarValue) {
        let out: MarValue
        do {
            out = try Eval.apply(Eval.apply(updateFn, msg), model)
        } catch {
            // Unlike a page msg, a shared msg has no "arrived after navigation"
            // excuse: the store is page-independent and always live, so a
            // failure here is a real one and is reported rather than swallowed.
            // Same reasoning as sharedDispatch in runtime.js.
            print("[mar] shared update failed: \(error.localizedDescription)")
            return
        }
        // update : msg -> model -> (model, Cmd)
        var effect: MarValue?
        if case .tuple(let parts) = out, parts.count >= 1 {
            model = parts[0]
            if parts.count >= 2 { effect = parts[1] }
        } else {
            model = out
        }
        MarSharedRegistry.preserve(key: key, model: model)
        if let effect { MarSharedRegistry.runEffect(effect, owner: key) }
        MarSharedRegistry.notifyChanged()
    }

    /// The store's subscriptions, resolved against the CURRENT model. Callers
    /// tag each item so a delivered message comes back to `dispatch` rather
    /// than to whichever page happened to mount the subscription: the web hit
    /// exactly this and had to carry the destination per tagger. A failure is
    /// the caller's to report (MarSubscriptions.refresh).
    func subscriptions() throws -> MarValue {
        guard case .fn = subscriptionsFn else { return subscriptionsFn }
        return try Eval.apply(subscriptionsFn, model)
    }
}

/// Every store in the app, by key. A global because the stores outlive every
/// page and the app has exactly one of each: the same reason the web keeps a
/// module-level Map.
/// @MainActor because that is where this already ran, and now the compiler
/// knows it. Under Swift 6 an unprotected global was five errors here -- and
/// "it is safe because everything happens to be on one thread" is the kind of
/// claim this repository converts into a checked one rather than repeats. The
/// isolation is the check: a caller reaching this from anywhere else stops
/// compiling instead of racing.
@MainActor
enum MarSharedRegistry {
    private static var stores: [String: MarSharedStore] = [:]
    private static var nextIndex = 0

    /// Models kept across a program reload, keyed by DECLARATION ORDER rather
    /// than by store object. The web keeps them the same way, in the store
    /// under each key (sharedStores in runtime.js): a `mar dev` save should
    /// not empty your cart or sign you out, exactly as it does not reset a
    /// page model.
    private static var preservedModels: [String: MarValue] = [:]

    /// Cmds returned by a store's `init`, deferred until the first render, so
    /// the Service.call that fills the store dispatches into a live loop
    /// rather than into a dead one. Every store's, whether or not a page reads
    /// it. The web defers these the same way (`pendingSharedCmds`).
    private static var pendingInitEffects: [(key: String, effect: MarValue)] = []

    /// Mounted pages that want to hear about a shared change, keyed by the
    /// page runtime's identity. A SET rather than one slot, because every
    /// mounted page that reads a store is a function of its model, whichever
    /// is on top. Registered by `mount`, dropped by `unmount`:
    /// never by `init`, which SwiftUI runs on throwaway instances every time
    /// a parent view's body is re-evaluated.
    private static var observers: [ObjectIdentifier: () -> Void] = [:]

    /// Called before a program's top level is evaluated. The keys are minted
    /// in evaluation order, so the counter has to start over or the second
    /// run mints `shared:1` for the same def and every page ends up bound to
    /// a brand-new empty store. The MODELS survive: that is the whole point
    /// of keying them by declaration order. Mirrors `marReload` on the web.
    static func beginProgramLoad() {
        previous = (stores, keys, nextIndex, pendingInitEffects)
        stores = [:]
        keys = []
        nextIndex = 0
        pendingInitEffects = []
        madeByLoad = []
        loadingProgram = true
    }

    /// The program's top level has run. Once the app is past its first screen,
    /// a store this load made runs its init Cmd now, as the web runs a
    /// reload's after its first render.
    static func endProgramLoad() {
        loadingProgram = false
        previous = nil
        madeByLoad = []
        if initEffectsRan { drainInitEffects() }
    }

    /// The load threw, and the program already on screen keeps running: its
    /// stores come back as they were. A store the failed load made is
    /// forgotten, model and all, so the next load makes it afresh and runs
    /// its init Cmd.
    static func abortProgramLoad() {
        loadingProgram = false
        for key in madeByLoad { preservedModels.removeValue(forKey: key) }
        madeByLoad = []
        if let previous {
            stores = previous.stores
            keys = previous.keys
            nextIndex = previous.nextIndex
            pendingInitEffects = previous.pending
        }
        previous = nil
    }

    /// Between beginProgramLoad and its end or abort.
    private static var loadingProgram = false
    /// The registry as it was before the load, for abortProgramLoad.
    private static var previous: (stores: [String: MarSharedStore], keys: [String], nextIndex: Int,
                                  pending: [(key: String, effect: MarValue)])?
    /// Stores this load made with no model to keep.
    private static var madeByLoad: [String] = []
    /// The first screen ran the queued init Cmds.
    private static var initEffectsRan = false

    /// Every store's key, in the order the program declares them. Every store
    /// subscribes for as long as the app runs (MarSubscriptions.refresh).
    private(set) static var keys: [String] = []

    /// Mints the key for one `App.shared` call, in evaluation order.
    static func nextKey() -> String {
        defer { nextIndex += 1 }
        return "shared:\(nextIndex)"
    }

    /// The store for a key, created once per program load. A reload finds the
    /// preserved model and keeps it, which is what makes the key positional
    /// rather than a fresh UUID. Only a model with the shape this init
    /// produces is kept, as for a page model on the web (sameShape): adding
    /// or removing an App.shared moves the keys after it, and a model of
    /// another shape gives way to the new init, whose Cmd runs. Mirrors
    /// sharedStoreFor in runtime.js.
    static func store(
        key: String, initFn: MarValue, updateFn: MarValue, subscriptionsFn: MarValue
    ) -> MarSharedStore {
        if let existing = stores[key] { return existing }
        // `init` is a VALUE of `(model, Cmd)`, not a function: the same shape
        // Page.create uses, so the unwrap is the same too.
        var initial: MarValue = initFn
        var initEffect: MarValue?
        if case .tuple(let parts) = initFn, parts.count >= 1 {
            initial = parts[0]
            if parts.count >= 2 { initEffect = parts[1] }
        }
        let preserved = preservedModels[key].flatMap { sameShape($0, initial) ? $0 : nil }
        let made = MarSharedStore(
            key: key,
            model: preserved ?? initial,
            updateFn: updateFn,
            subscriptionsFn: subscriptionsFn)
        stores[key] = made
        if loadingProgram { keys.append(key) }
        if preserved == nil {
            preservedModels[key] = made.model
            if loadingProgram { madeByLoad.append(key) }
            if let initEffect { pendingInitEffects.append((key, initEffect)) }
        }
        return made
    }

    /// Whether a model kept across a program load fits the model the new
    /// init produces: records by field set, anything else by kind (every
    /// constructor is one kind). Mirrors sameShape in runtime.js.
    private static func sameShape(_ kept: MarValue, _ fresh: MarValue) -> Bool {
        switch (kept, fresh) {
        case (.record(let a, _), .record(let b, _)): return Set(a.keys) == Set(b.keys)
        case (.ctor, .ctor): return true
        default: return Eval.typeOf(kept) == Eval.typeOf(fresh)
        }
    }

    static func preserve(key: String, model: MarValue) {
        preservedModels[key] = model
    }

    static func lookup(_ key: String) -> MarSharedStore? { stores[key] }

    /// A page from `Page.withShared`, built against the stores' live models.
    /// Each layer's builder is applied to its store's model, outermost first,
    /// until a page ctor comes out: a page that reads several stores is a
    /// Page.withShared inside another. `keys` are the stores it read,
    /// outermost first. `presented` says whether Page.sheet marked any layer,
    /// the outside of a Page.withShared as well as the page inside it.
    static func resolve(_ wrapped: MarValue) throws -> (page: MarValue, keys: [String], presented: Bool) {
        var layer = wrapped
        var keys: [String] = []
        var presented = false
        while case .ctor("__SharedPage", let args) = layer, args.count >= 2,
              case .string(let key) = args[0] {
            if args.count >= 7, case .bool(true) = args[6] { presented = true }
            guard let store = lookup(key) else {
                throw MarRuntimeError.message("no store for \(key)")
            }
            keys.append(key)
            layer = try Eval.apply(args[1], store.model)
        }
        return (layer, keys, presented)
    }

    // MARK: - Observers

    static func addObserver(_ owner: ObjectIdentifier, _ handler: @escaping () -> Void) {
        observers[owner] = handler
    }

    static func removeObserver(_ owner: ObjectIdentifier) {
        observers.removeValue(forKey: owner)
    }

    /// A shared change changes what every mounted page IS, not merely what it
    /// shows: its builder is re-applied with the new value. So every observer
    /// hears about it, not just the top of the stack.
    static func notifyChanged() {
        for handler in observers.values { handler() }
        // A store's subscriptions are a function of its model, and so is a
        // page on top that reads it.
        MarSubscriptions.shared.refresh()
    }

    // MARK: - Effects

    /// Runs an effect a shared update returned. App-level on purpose: the
    /// store has no navigator and no HTTP client of its own, and handing it a
    /// page's would make whichever page happened to be on screen the owner of
    /// app-wide work. The web runs shared effects through its global
    /// `runEffect` for the same reason.
    ///
    /// Its async results come back to this store, by KEY: a program reload
    /// rebuilds the store object but keeps the key and the model, so a reply
    /// still in flight lands on the store that holds that model now.
    static func runEffect(_ v: MarValue, owner key: String) {
        guard case .effect(let eff) = v else { return }
        let reply: MarReply = { msg in MarSharedRegistry.lookup(key)?.dispatch(msg) }
        do {
            _ = try MarDispatcher.shared.issuing(reply) { try eff.run() }
        } catch {
            print("[mar] shared effect [\(eff.tag)] failed: \(error.localizedDescription)")
        }
    }

    /// Fires the queued `init` Cmds: after the first screen (the first page
    /// whose own init leaves it on top, PageRuntime.mount), or when the first
    /// screen waits on the session check; after that, when a program load
    /// made new stores (endProgramLoad). A no-op with nothing queued.
    static func drainInitEffects() {
        initEffectsRan = true
        let queued = pendingInitEffects
        pendingInitEffects = []
        for q in queued { runEffect(q.effect, owner: q.key) }
    }
}
