import Foundation

// Stand-ins for the parts of the app that need SwiftUI / Observation / Security,
// so the INTERPRETER core can be compiled and driven from the command line.
//
// Every one of them but the Keychain (below) TRAPS rather than answering. A
// stub that returns a plausible value is the same lie the fake browser told
// for months: the code runs, does nothing, and the test reads as a pass. If a
// probe reaches one of these, the probe is testing something outside the core
// and should say so.
enum MarStubTrap {
    static func hit(_ what: String) -> Never {
        fatalError("core-only harness: \(what) is outside the interpreter core")
    }
}

final class AppContextStub {
    static let shared = AppContextStub()
    var currentUser: MarValue? {
        get { MarStubTrap.hit("AppContext.currentUser") }
        set { MarStubTrap.hit("AppContext.currentUser=") }
    }
    var signInPath: String {
        get { MarStubTrap.hit("AppContext.signInPath") }
        set { MarStubTrap.hit("AppContext.signInPath=") }
    }
    var pendingReturnPath: String? {
        get { MarStubTrap.hit("AppContext.pendingReturnPath") }
        set { MarStubTrap.hit("AppContext.pendingReturnPath=") }
    }
    var redirectingToSignIn: Bool {
        get { MarStubTrap.hit("AppContext.redirectingToSignIn") }
        set { MarStubTrap.hit("AppContext.redirectingToSignIn=") }
    }
    func navigate(path: String, replace: Bool) { MarStubTrap.hit("AppContext.navigate") }
    func forgetUser() { MarStubTrap.hit("AppContext.forgetUser") }
    func dismissTop() { MarStubTrap.hit("AppContext.dismissTop") }
    func handleAuthExpired() -> Bool { MarStubTrap.hit("AppContext.handleAuthExpired") }
    func capturePages(_ v: MarValue) { MarStubTrap.hit("AppContext.capturePages") }
}
enum AppContext { static var shared: AppContextStub { AppContextStub.shared } }

final class SharedSlotStub { func dispatch(_ m: MarValue) { MarStubTrap.hit("shared.dispatch") } }
enum MarSharedRegistry {
    static func lookup(_ key: String) -> SharedSlotStub? { MarStubTrap.hit("MarSharedRegistry.lookup") }
    /// The loader hands every top-level definition to this, so it cannot trap
    /// outright: a value that is not a store comes back as it is, as from the
    /// real one. A store (an `App.shared` def) is outside the core.
    static func nameStore(_ value: MarValue, _ name: String) -> MarValue {
        guard case .ctor("__Shared", let args) = value, args.count == 3 else { return value }
        MarStubTrap.hit("MarSharedRegistry.nameStore of a store")
    }
    /// What the core told the stores about the session, in order: the key
    /// (or "nobody") and whether it was an answer. The stores themselves are
    /// outside the core; the driver's `session` step prints this.
    @MainActor static var sessionNews: [String] = []
    @MainActor static func followSession(_ next: String?, answer: Bool) {
        sessionNews.append((next ?? "nobody") + (answer ? " answer" : " change"))
    }
}

// The one stand-in that answers, because the Keychain is a store and the
// core's network path (MarHTTP) reads and writes it: it holds what was saved
// in this process and nothing else, so `load` is nil until a sign-in saved a
// token. The real one (MarKeychain.swift) needs Security and a signed app.
enum MarKeychain {
    static let sessionTokenKey = "mar.session"
    static let signInKeyKey = "mar.signInKey"
    private static let lock = NSLock()
    nonisolated(unsafe) private static var items: [String: String] = [:]
    static func save(_ v: String, forKey k: String) { lock.withLock { items[k] = v } }
    static func load(forKey k: String) -> String? { lock.withLock { items[k] } }
    static func delete(forKey k: String) { _ = lock.withLock { items.removeValue(forKey: k) } }
}

enum MarSound { static func register(_ env: Env) {} }
enum MarInput { static func register(_ env: Env) {} }
enum MarCanvas { static func register(_ env: Env) {} }
