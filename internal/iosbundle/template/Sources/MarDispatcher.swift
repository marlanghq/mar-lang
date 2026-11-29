// Runtime context shared between the interpreter and async effects.
//
// Where an async result goes: to whoever RAN the effect. A page runtime or a
// shared store opens `issuing` around `eff.run()`; every async builtin calls
// `replyTo()` synchronously inside its run and keeps that sink until the
// result arrives. Mirrors the JS effectIssuer, runEffectAs and deliverFrom in
// internal/jsserve/runtime.js. There is no "current page" slot any more: a slot answers
// "who is on screen when the response lands", which is the wrong question
// (a push, a sheet, a SwiftUI re-mount of a covered page all moved it).
//
// baseURL lets builtins build absolute URLs from the relative paths the
// user writes (`/services/Foo.bar`).

import Foundation

/// The destination of one async result. @Sendable because URLSession's
/// completion handlers carry it; @MainActor because it runs `update`.
typealias MarReply = @MainActor @Sendable (MarValue) -> Void

@MainActor
final class MarDispatcher {
    static let shared = MarDispatcher()

    /// Where the page running effects is: what it may do to the screen.
    enum Showing {
        /// On top, or not a page at all (a store, `main`): anything goes.
        case onTop
        /// The page a presented route sits over (ADR 0041): still on screen
        /// behind the sheet and still running, so its sound plays, but the
        /// person is looking at the sheet, so it does not navigate.
        case beneath
        /// Under a push, or a sheet under another sheet: its model is kept
        /// up to date, but it neither navigates nor plays sound behind the
        /// page the person is on.
        case covered
    }

    /// The owner of the effects running right now, or nil outside any
    /// page or store (running `main`). Stack discipline: Cmd.toShared runs
    /// a store's update, and so the store's effects, INSIDE a page's.
    private var issuer: MarReply?
    /// Where the page whose effects are running is. Mirrors the JS
    /// refusedFromCovered in runtime.js, where issuerIsCovered answers false,
    /// 'beneath' or true.
    private var issuerShowing: Showing = .onTop

    var baseURL: URL = URL(string: "http://localhost:3000")!

    private init() {}

    func issuing<T>(_ owner: @escaping MarReply, showing: Showing = .onTop, _ body: () throws -> T) rethrows -> T {
        let outer = issuer
        let outerShowing = issuerShowing
        issuer = owner
        issuerShowing = showing
        defer {
            issuer = outer
            issuerShowing = outerShowing
        }
        return try body()
    }

    #if DEBUG
    /// Every effect refused so far, by name, in order. For the lifecycle
    /// harness (AppViewModel.navLifecycle), which counts them as the web's
    /// test counts the warnings below; compiled out of Release builds.
    private(set) var refusals: [String] = []
    #endif

    /// For an effect that acts on the screen (navigation, a sound): true, and
    /// the effect does nothing, when the page running it is not the one the
    /// person is using. The page beneath a sheet plays its sound and nothing
    /// else gets through.
    func refusedFromCovered(_ what: String) -> Bool {
        switch issuerShowing {
        case .onTop:
            return false
        case .beneath where what == "Sound.play":
            return false
        case .beneath, .covered:
            #if DEBUG
            refusals.append(what)
            print("[mar] ignored \(what) from a page that is not on screen")
            #endif
            return true
        }
    }

    /// Captured by an async effect when it starts, called when it ends.
    func replyTo() -> MarReply {
        if let issuer { return issuer }
        return { _ in print("[mar] a result for an effect no page or store ran was dropped") }
    }

    func resolve(path: String) -> URL? {
        URL(string: path, relativeTo: baseURL)
    }
}
