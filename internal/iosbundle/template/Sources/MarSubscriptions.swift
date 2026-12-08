// The app's subscriptions: one reconciler for every source the app listens
// to, as on the web (reconcileSubs and subSources in
// internal/jsserve/runtime.js). Three kinds of subscriber share it:
//
//  - the page on top of the stack. A page a push covers, or a sheet under
//    another sheet, stops listening, and when it is shown again it listens
//    again, handed the state of a state source only if it changed meanwhile
//    (PageRuntime.stateSeen).
//  - the page the presented routes on top of the stack sit over (ADR 0041,
//    AppContext.beneathEntry). It is on screen behind the sheet and keeps
//    listening, to everything but the keyboard and the gamepad: input goes
//    to the screen the person is using. When the sheet closes it is on top,
//    already holding the state it was handed.
//  - every store (App.shared), from the first screen for as long as the app
//    runs, whatever page is on screen.
//
// Sources are merged by key, so a page and a store asking for the same one
// share it, and each message goes to the subscriber whose tagger made it.

import Foundation

@MainActor
final class MarSubscriptions {
    static let shared = MarSubscriptions()

    /// A live subscription source. Different kinds (timer, keyboard, gamepad,
    /// device, sound) hold different native handles behind `stop`; all carry
    /// the current taggers, refreshed on reconcile without a restart (identity
    /// is the item content, never the tagger). Mirrors the JS `subSources`
    /// records + activeSubs map in internal/jsserve/runtime.js.
    final class LiveSub {
        var taggers: [MarValue]
        /// Who each tagger belongs to, index for index: a showing of the page
        /// on top or of the page beneath a sheet ("page:" and its number), or
        /// a store ("shared:" and its key).
        /// Taggers are fresh closures on every reconcile, so only the owner
        /// says that a subscriber is new rather than the same one again.
        var owners: [String] = []
        let stop: () -> Void
        /// Optional live-retarget hook, called with the item's payload when
        /// the SAME key survives a reconcile. Sound.voice / Sound.glide use it to slide
        /// the held bed to a new pitch/volume (the JS `update:` on the
        /// ambient subSource); sources without live state leave it nil.
        var update: ((MarValue) -> Void)?
        /// A source that reports a state (Device, Keyboard, Gamepad): each
        /// owner that starts listening, when the source starts or by joining
        /// it, is handed the current state (see seedOwners).
        var reportsState = false
        /// Owners waiting for their seed, delivered as one dispatch on the
        /// main actor. Nil when nothing is pending.
        var seedFor: Set<String>?
        /// The record each owner was last handed, for a source that can
        /// report one it already has (the device).
        var handed: [String: MarValue] = [:]
        init(taggers: [MarValue], stop: @escaping () -> Void) { self.taggers = taggers; self.stop = stop }
    }

    private var activeSubs: [String: LiveSub] = [:]

    /// The content key of each Sound.loop / Sound.once worked out in the last
    /// reconcile, by the voice list it came from. A Sound handed back
    /// unchanged (a top-level song, one kept in the model) is the same list,
    /// so it is keyed once rather than on every reconcile: MarSound.contentKey
    /// formats every field of every voice.
    private var soundKeys: [(voices: [MarValue], key: String)] = []

    /// The pages SwiftUI has mounted, oldest first. Weak: a page whose host
    /// went away without an unmount must not be taken for the page on top.
    private struct Mounted { weak var page: PageRuntime? }
    private var mounted: [Mounted] = []

    /// The page on top whose subscriptions run now, and its owner. A page is
    /// a new subscriber each time it is shown, so each showing has an owner
    /// of its own: the web's pageSubOwner. Compared by the object itself: a
    /// page's identifier can be handed to a new page once it is freed.
    private weak var subPageRuntime: PageRuntime?
    private var subPageOwner = ""
    /// The page beneath a sheet whose subscriptions run now, and its owner:
    /// the web's baseSubOwner. Its own showing, numbered from the same count,
    /// so moving between the two places is a new showing either way, and a
    /// state source hands it only what it has not seen (stateSeen).
    private weak var subBaseRuntime: PageRuntime?
    private var subBaseOwner = ""
    private var subPageShowing = 0

    /// Nothing subscribes before the first page mounts: on the web the first
    /// render that reaches a page starts the subscriptions, the stores' too,
    /// and a first screen waiting on the session check does not.
    private var started = false

    /// What the page on top last asked for, with its owner, and that page.
    /// Kept while the next page on top has not mounted yet (a push, a sheet,
    /// Back) and that page is still mounted: the sources both ask for keep
    /// running across the change, as they do on the web, where the next page
    /// renders in the same turn. Its messages meanwhile go nowhere (deliver),
    /// since that page is no longer on top. A page a sheet opens over
    /// listens from beneath it under an owner of its own (beneathItems), so
    /// it hears nothing through these. Once it unmounts with nothing on top
    /// (a route with no page), they stop.
    private var pageItems: [(item: MarValue, owner: String)] = []
    private weak var pageItemsOwner: PageRuntime?

    /// What each store was last handed by each state source, by owner and
    /// source key. A store keeps its model for as long as the app runs, so a
    /// store that starts listening again (its sources stopped while a page
    /// that failed to draw was on top, or its own subscriptions asked for the
    /// source again) is handed the state only if it changed meanwhile, as a
    /// page shown again is (PageRuntime.stateSeen). Mirrors storeStateSeen in
    /// runtime.js.
    private var storeStateSeen: [String: MarValue] = [:]
    private static func seenKey(_ owner: String, _ key: String) -> String { owner + "\u{0}" + key }

    /// Moves on with every restart: the state a page was handed before it
    /// belongs to the program the restart replaced (PageRuntime.stateSeen).
    private(set) var epoch = 0

    private static let pageOwnerPrefix = "page:"
    static let storeOwnerPrefix = "shared:"
    private static func isPageOwner(_ owner: String) -> Bool { owner.hasPrefix(pageOwnerPrefix) }

    func pageMounted(_ page: PageRuntime) {
        mounted.append(Mounted(page: page))
        started = true
        refresh()
    }

    func pageUnmounted(_ page: PageRuntime) {
        mounted.removeAll { $0.page == nil || $0.page === page }
        refresh()
    }

    /// A program load started this page over from its init (PageRuntime.adopt):
    /// its next turn on top is a new showing, handed the state of every
    /// source it listens to, as a page shown for the first time is.
    func pageStartedOver(_ page: PageRuntime) {
        if subPageRuntime === page { subPageRuntime = nil }
        if subBaseRuntime === page { subBaseRuntime = nil }
    }

    /// A store went back to its init model (MarSharedRegistry.followSession):
    /// what each state source handed it belongs to the model it had, so each
    /// hands the new one the state as it is. Mirrors restartStores in
    /// runtime.js.
    func storeStartedOver(_ key: String) {
        let owner = Self.storeOwnerPrefix + key
        storeStateSeen = storeStateSeen.filter { !$0.key.hasPrefix(owner + "\u{0}") }
        for (sourceKey, live) in activeSubs where live.owners.contains(owner) {
            live.handed[owner] = nil
            seedOwners(sourceKey, live, [owner])
        }
    }

    /// A new showing's owner, numbered from the count both places share.
    private func newShowing() -> String {
        subPageShowing += 1
        return Self.pageOwnerPrefix + String(subPageShowing)
    }

    /// The page on top: the mounted page built for the entry on top of the
    /// stack, or, with no such page, one built for no entry (the one-page
    /// shell). Nil while the page on top has not mounted yet (see pageItems).
    private func pageOnTop() -> PageRuntime? {
        mounted.removeAll { $0.page == nil }
        if let top = AppContext.shared.stack.last?.id,
           let page = mounted.last(where: { $0.page?.entry == top })?.page {
            return page
        }
        return mounted.last(where: { $0.page?.entry == nil })?.page
    }

    /// The page beneath the presented routes on top of the stack, when one is
    /// presented and that page is mounted (SwiftUI keeps the screen under a
    /// sheet mounted). Nil otherwise.
    private func pageBeneath() -> PageRuntime? {
        guard let under = AppContext.shared.beneathEntry else { return nil }
        return mounted.last(where: { $0.page?.entry == under })?.page
    }

    /// Sources that carry the person's input. They go to the screen the
    /// person is using, never to the page beneath a sheet: typing a name in
    /// the sheet must not also press keys in the game behind it. The web
    /// marks the same two sources `input` (subSources in runtime.js).
    private static func isInput(_ item: MarValue) -> Bool {
        guard case .ctor(let tag, _) = item else { return false }
        return tag == "__SubKeyboard" || tag == "__SubGamepad"
    }

    /// What the page beneath a sheet asks for now, input left out, with its
    /// owner. Its items come after the page on top's and before the stores',
    /// the web's order, which decides whose levels a held sound they share
    /// starts with. A page beneath that cannot be shown (ADR 0028) takes no
    /// messages, so it asks for nothing.
    private func beneathItems() -> [(item: MarValue, owner: String)] {
        guard let page = pageBeneath(), !page.halted else {
            subBaseRuntime = nil
            subBaseOwner = ""
            return []
        }
        if subBaseRuntime !== page {
            subBaseRuntime = page
            subBaseOwner = newShowing()
        }
        let owner = subBaseOwner
        let wanted = page.subscriptionItems()
        // Its subscriptions failing is its failure to draw, whose record has
        // refreshed this already, without it.
        if page.halted { return [] }
        return wanted.filter { !Self.isInput($0) }.map { ($0, owner) }
    }

    /// The page a page owner names, while it is still where that showing put
    /// it: on top, or beneath a sheet. Nil for any other owner, a showing that
    /// ended, or a page that has moved since: a page no longer listening is
    /// handed nothing.
    private func listening(_ owner: String) -> PageRuntime? {
        if owner == subPageOwner, let page = subPageRuntime, page.isOnTop { return page }
        if owner == subBaseOwner, let page = subBaseRuntime, page.isBeneath { return page }
        return nil
    }

    /// A developer's reload: every source starts again, and every subscriber,
    /// page or store, is handed its state again, so the new update runs on
    /// the state as it is. The web's hot reload does the same
    /// (teardownAllSubs in runtime.js).
    func restart() {
        for live in activeSubs.values { live.stop() }
        activeSubs = [:]
        storeStateSeen = [:]
        epoch += 1
        refresh()
    }

    /// Brings the sources up to what the page on top, the page beneath a
    /// sheet and every store ask for right now. Called whenever one of those
    /// can have changed: a page mounts or unmounts, the top of the stack
    /// moves, one of those pages or a store takes a message, a program loads.
    func refresh() {
        guard started else { return }
        var items: [(item: MarValue, owner: String)] = []
        let onTop = pageOnTop()
        // ADR 0028: a page that failed to draw will fail the same way for the
        // same model, so while it is on screen the program is quiet, the
        // stores included, as on the web (renderPage reconciles nothing while
        // the page that failed is on top). A working page on top starts them
        // again, and each subscriber is handed only the state that changed
        // meanwhile (stateSeen, storeStateSeen).
        if let onTop, onTop.halted {
            pageItems = []
            reconcileSubs([])
            return
        }
        if let page = onTop {
            if subPageRuntime !== page {
                subPageRuntime = page
                subPageOwner = newShowing()
            }
            let owner = subPageOwner
            let pageSubs = page.subscriptionItems()
            // Its subscriptions failing is its failure to draw, whose record
            // has already quieted the program.
            if page.halted { return }
            pageItems = pageSubs.map { ($0, owner) }
            pageItemsOwner = page
        } else {
            // The page that was on top is not any more, so when it is again
            // it is a new showing, handed what changed meanwhile.
            subPageRuntime = nil
            subPageOwner = ""
            if !mounted.contains(where: { $0.page != nil && $0.page === pageItemsOwner }) {
                pageItems = []
            }
        }
        items += pageItems
        items += beneathItems()
        for key in MarSharedRegistry.keys {
            guard let store = MarSharedRegistry.lookup(key) else { continue }
            let storeSub: MarValue
            do {
                storeSub = try store.subscriptions()
            } catch {
                // Every screen is drawn with every store's subscriptions, and
                // they fail the same way for the same store model: the page
                // on top could not be shown (ADR 0020), and the program stops
                // while it is on top (ADR 0028), as on the web, where the
                // throw ends the render. Its failure refreshes this, quietly.
                if let onTop {
                    onTop.reportFailedToDraw("subscriptions of a shared store", error)
                    return
                }
                continue
            }
            guard case .ctor("__Sub", let storeItems) = storeSub else { continue }
            items += storeItems.map { ($0, Self.storeOwnerPrefix + key) }
        }
        reconcileSubs(items)
    }

    // Start newly asked-for sources, stop ones no longer asked for, refresh
    // taggers on survivors. Identity is the item content, never the tagger.
    // Mirrors reconcileSubs + subSources in internal/jsserve/runtime.js.
    // Handles Time.every plus Keyboard / Gamepad / Device (input and
    // capability) and Sound (loop / ambient / once).
    private func reconcileSubs(_ items: [(item: MarValue, owner: String)]) {
        var desired: [String: [MarValue]] = [:]      // key -> taggers
        var desiredOwners: [String: [String]] = [:]  // key -> owner of each tagger
        var makers: [String: () -> LiveSub] = [:]    // key -> native source factory
        var payloads: [String: MarValue] = [:]       // key -> live-retarget payload

        func want(_ key: String, _ tagger: MarValue?, _ owner: String, _ make: @escaping () -> LiveSub) {
            if desired[key] == nil { desired[key] = []; desiredOwners[key] = []; makers[key] = make }
            if let tagger { desired[key]!.append(tagger); desiredOwners[key]!.append(owner) }
        }

        var nextSoundKeys: [(voices: [MarValue], key: String)] = []
        let allItems = items.map(\.item)
        let itemOwners = items.map(\.owner)
        if !allItems.isEmpty {
            for (item, owner) in zip(allItems, itemOwners) {
                guard case .ctor(let itag, let a) = item else { continue }
                switch itag {
                case "__SubEvery":
                    guard a.count == 2, case .duration(let ms) = a[0] else { continue }
                    let key = "every:\(ms)"
                    let seconds = Double(ms) / 1000
                    want(key, a[1], owner) { [weak self] in self?.makeTimer(key, seconds) ?? LiveSub(taggers: []) {} }
                case "__SubKeyboard":
                    want("keyboard", a.first, owner) { [weak self] in self?.makeKeyboard() ?? LiveSub(taggers: []) {} }
                case "__SubGamepad":
                    want("gamepad", a.first, owner) { [weak self] in self?.makeGamepad() ?? LiveSub(taggers: []) {} }
                case "__SubDevice":
                    want("device", a.first, owner) { [weak self] in self?.makeDevice() ?? LiveSub(taggers: []) {} }
                case "__SubSound":
                    guard a.count == 2, case .string(let mode) = a[0] else { continue }
                    let snd = a[1]
                    // voice / glide are HELD sources (docs/proposals/sound.md):
                    // their identity is the structure without volume, and for
                    // glide without pitch either (MarSound.heldKey, the JS
                    // heldKey). Handing one back with only a live parameter
                    // changed must GLIDE the running node (the survivor's
                    // update hook below), never stop+restart it: restarting
                    // clicked AND, at 60 renders/sec, stalled the frame rate.
                    // loop / once keep the full content key so a genuine
                    // change swaps the track.
                    //
                    // Two subscribers holding the same key share one node,
                    // and the first item's levels and pitch are the ones it
                    // plays: the page on top before the stores, the stores in
                    // the order they are declared. It starts with them
                    // (makers) and glides to them; the web keeps the first
                    // item of a key the same way (reconcileSubs).
                    let held = mode == "voice" || mode == "glide"
                    let key = held
                        ? "sound:\(mode):\(MarSound.heldKey(snd, withFreq: mode == "voice"))"
                        : "sound:\(mode):\(soundContentKey(snd, into: &nextSoundKeys))"
                    if held && payloads[key] == nil { payloads[key] = snd }
                    want(key, nil, owner) { [weak self] in self?.makeSound(mode, snd) ?? LiveSub(taggers: []) {} }
                default:
                    continue
                }
            }
        }
        soundKeys = nextSoundKeys
        // Stop sources no longer desired (collect keys first, never mutate
        // while iterating).
        for key in activeSubs.keys.filter({ desired[$0] == nil }) {
            activeSubs[key]?.stop()
            activeSubs.removeValue(forKey: key)
        }
        // Start new sources; refresh taggers on survivors and let sources
        // with live state (the ambient bed) retarget to the new payload.
        for (key, taggers) in desired {
            let owners = desiredOwners[key] ?? []
            if let live = activeSubs[key] {
                let joined = live.reportsState ? owners.filter { !live.owners.contains($0) } : []
                live.taggers = taggers
                live.owners = owners
                live.handed = live.handed.filter { owners.contains($0.key) }
                if let p = payloads[key] { live.update?(p) }
                seedOwners(key, live, joined)
            } else {
                let live = makers[key]!()
                live.taggers = taggers
                live.owners = owners
                activeSubs[key] = live
                seedOwners(key, live, owners)
            }
        }
    }

    /// MarSound.contentKey of `snd`: the last reconcile's key when `snd` holds
    /// the same voice list (one array, so the same voices), otherwise worked
    /// out now. Either way it is kept in `next` for the next reconcile.
    private func soundContentKey(_ snd: MarValue, into next: inout [(voices: [MarValue], key: String)]) -> String {
        guard case .ctor("__Snd", let args) = snd, case .list(let voices)? = args.first else {
            return MarSound.contentKey(snd)
        }
        let key = soundKeys.first(where: { Self.sameStorage($0.voices, voices) })?.key ?? MarSound.contentKey(snd)
        next.append((voices, key))
        return key
    }

    /// Whether two arrays share one storage. A kept array holds its storage
    /// alive and unchanged, so sharing it means holding the same elements.
    private static func sameStorage(_ a: [MarValue], _ b: [MarValue]) -> Bool {
        a.count == b.count && a.withUnsafeBufferPointer { pa in
            b.withUnsafeBufferPointer { pb in pa.baseAddress == pb.baseAddress }
        }
    }

    /// A message from a source, for the subscriber whose tagger made it: the
    /// page on top, the page beneath a sheet, or a store. Each page's message
    /// goes to its own update, never the other's. A page's message waits for
    /// nothing: when its page is no longer where it listened from it is
    /// dropped, as the page has stopped listening. A tagger that fails is
    /// reported on the page it belongs to.
    private func deliver(_ tagger: MarValue, owner: String, _ value: MarValue, _ site: String) {
        if owner.hasPrefix(Self.storeOwnerPrefix) {
            let key = String(owner.dropFirst(Self.storeOwnerPrefix.count))
            do {
                let msg = try Eval.apply(tagger, value)
                MarSharedRegistry.lookup(key)?.dispatch(msg)
            } catch {
                print("[mar] \(site) of a shared store failed: \(error.localizedDescription)")
            }
            return
        }
        guard let page = listening(owner) else { return }
        do {
            let msg = try Eval.apply(tagger, value)
            page.dispatch(msg)
        } catch {
            page.reportSubscriptionFailure(site, error)
        }
    }

    private func readState(_ key: String) -> MarValue? {
        switch key {
        case "device": return DeviceHub.shared.currentRecord()
        case "keyboard": return KeyboardHub.shared.currentRecord()
        case "gamepad": return GamepadHub.shared.currentRecord()
        default: return nil
        }
    }

    /// Every delivery of a state source goes through here: a change to every
    /// subscriber, or a seed to the ones that started listening. What a page
    /// is handed, on top or beneath a sheet, is remembered on that page
    /// (PageRuntime.stateSeen), so the page a sheet closes over is not handed
    /// again what it already has.
    private func deliverState(_ key: String, _ taggers: [MarValue], _ owners: [String], _ value: MarValue) {
        var taggers = taggers, owners = owners
        // The Device record is reported on events that do not always change
        // it (coming back to the foreground, launch among them); the web has
        // no such event and reports only a change. So each subscriber is
        // handed a record once, never the one it already has.
        if key == "device", let live = activeSubs[key] {
            let fresh = Set(owners.filter { !(live.handed[$0]?.equalsMar(value) ?? false) })
            let keep = owners.indices.filter { fresh.contains(owners[$0]) }
            taggers = keep.map { taggers[$0] }
            owners = keep.map { owners[$0] }
            for o in fresh { live.handed[o] = value }
        }
        // Seen only by a page that gets it: a page no longer listening is
        // handed nothing (deliver), so it is handed this when it is shown
        // again.
        for o in owners where Self.isPageOwner(o) { listening(o)?.noteStateSeen(key, value) }
        for o in owners where !Self.isPageOwner(o) { storeStateSeen[Self.seenKey(o, key)] = value }
        let site = "a \(key) subscription"
        for (t, o) in zip(taggers, owners) { deliver(t, owner: o, value, site) }
    }

    /// Each owner that starts listening to a state source, when the source
    /// starts or by joining one already running (a page that starts watching
    /// the device while its shared store already does), is handed the current
    /// state once, as one dispatch on the main actor. Who receives it is
    /// decided at delivery: an owner that left in between gets nothing, and an
    /// owner that started listening twice before it landed gets it once.
    /// Mirrors seedSub in runtime.js.
    private func seedOwners(_ key: String, _ live: LiveSub, _ owners: [String]) {
        guard live.reportsState, !owners.isEmpty else { return }
        if live.seedFor == nil {
            live.seedFor = []
            Task { @MainActor [weak self, weak live] in
                guard let self, let live else { return }
                let pending = live.seedFor ?? []
                live.seedFor = nil
                guard self.activeSubs[key] === live, let value = self.readState(key) else { return }
                var taggers: [MarValue] = []
                var who: [String] = []
                for (t, o) in zip(live.taggers, live.owners) where pending.contains(o) {
                    // A page shown again, or a store, that already has this
                    // state is not handed it, and for the device it counts
                    // as handed.
                    let seen = Self.isPageOwner(o)
                        ? self.listening(o)?.stateSeen(key)
                        : self.storeStateSeen[Self.seenKey(o, key)]
                    if seen?.equalsMar(value) ?? false {
                        if key == "device" { live.handed[o] = value }
                        continue
                    }
                    taggers.append(t)
                    who.append(o)
                }
                if !taggers.isEmpty { self.deliverState(key, taggers, who, value) }
            }
        }
        live.seedFor?.formUnion(owners)
    }

    // MARK: source factories

    private func makeTimer(_ key: String, _ seconds: Double) -> LiveSub {
        // Game-rate ticks (<= ~40fps, e.g. Time.every (millis 16)) ride a
        // CADisplayLink: a vsync-aligned game clock (ADR-0003), locked 1:1
        // on a healthy display, capped catch-up when frames drop, never an
        // unbounded backlog. A 60Hz Timer both misaligns with vsync and
        // QUEUES ticks under load: a heavy game then spirals into
        // unplayability as the queue never drains. This mirrors the web
        // runtime's rAF tick source for Time.every ≤20ms.
        if seconds <= 0.025 {
            let proxy = DisplayLinkProxy(interval: seconds)
            proxy.onFrame = { [weak self] in self?.fireTime(key) }
            proxy.start()
            return LiveSub(taggers: []) { proxy.stop() }
        }
        // Slower clocks stay on a Timer (a display link can't do long
        // intervals and would freeze in a backgrounded tab). 1ms floor so
        // Time.millis can still drive sub-second ticks.
        let timer = Timer.scheduledTimer(withTimeInterval: max(seconds, 0.001), repeats: true) { [weak self] _ in
            Task { @MainActor in self?.fireTime(key) }
        }
        return LiveSub(taggers: []) { timer.invalidate() }
    }
    private func fireTime(_ key: String) {
        guard let live = activeSubs[key] else { return }
        guard let now = MarCivil.everyTick() else { return }
        for (t, o) in zip(live.taggers, live.owners) { deliver(t, owner: o, now, "a Time.every subscription") }
    }

    // Keyboard.watch / Gamepad.watch / Device.watch: state mirrors. Each
    // registers a change listener on its hub and delivers the whole record on
    // every change; a subscriber is handed the current record when it starts
    // listening (seedOwners). Mirrors subSources.keyboardWatch / gamepadWatch /
    // deviceWatch in runtime.js.
    private func makeKeyboard() -> LiveSub { makeStateSource("keyboard", KeyboardHub.shared.add, KeyboardHub.shared.remove) }
    private func makeGamepad() -> LiveSub { makeStateSource("gamepad", GamepadHub.shared.add, GamepadHub.shared.remove) }
    private func makeDevice() -> LiveSub { makeStateSource("device", DeviceHub.shared.add, DeviceHub.shared.remove) }

    /// A state source: its hub calls back on every change, which goes to every
    /// subscriber; the state a subscriber is handed when it starts listening
    /// comes from seedOwners, not from the hub.
    private func makeStateSource(_ key: String,
                                 _ add: (@escaping () -> Void) -> Int,
                                 _ remove: @escaping (Int) -> Void) -> LiveSub {
        let tok = add { [weak self] in
            guard let self, let live = self.activeSubs[key], let value = self.readState(key) else { return }
            self.deliverState(key, live.taggers, live.owners, value)
        }
        let live = LiveSub(taggers: []) { remove(tok) }
        live.reportsState = true
        return live
    }

    private func makeSound(_ mode: String, _ snd: MarValue) -> LiveSub {
        switch mode {
        case "loop":
            let handle = MarSound.shared.startLoop(snd)
            return LiveSub(taggers: []) { MarSound.shared.stop(handle) }
        case "voice", "glide":
            let handle = MarSound.shared.startHeld(snd)
            let live = LiveSub(taggers: []) { MarSound.shared.stop(handle) }
            // Same held key surviving a reconcile = slide the running node to
            // the new levels, and for glide to the new pitch as well (the
            // racer's engine note). What the key covers decides which.
            live.update = { MarSound.shared.glideTo(handle, $0, promptLevel: mode == "voice") }
            return live
        default:
            let handle = MarSound.shared.startOnce(snd)
            return LiveSub(taggers: []) { MarSound.shared.stop(handle) }
        }
    }
}
