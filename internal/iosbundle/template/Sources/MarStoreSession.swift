import Foundation

/// The session the shared stores were made in (ADR 0053), and what news of the
/// session does to them. A store holds what its init and its messages fetched
/// for one person, so when the session changes every store starts over.
/// Mirrors storesFollowSession in runtime.js.
///
/// Foundation only, so the interpreter core (tools/swiftcore) runs it as the
/// app does.
struct MarStoreSession: Equatable {
    enum State: Equatable {
        /// The app has not learned it yet: it opened with whatever session the
        /// Keychain held.
        case unknown
        case nobody
        case user(String)
    }

    private(set) var state: State = .unknown

    /// The app learned who is signed in now: `next` is a key (`key(of:)`),
    /// or nil for nobody. A sign-in, a sign-out and a 401 change the session
    /// (answer false). A whoami answer only reports it (answer true): the
    /// first one says which session the stores were made in, and starts
    /// nothing over. Returns whether the stores start over.
    mutating func follow(_ next: String?, answer: Bool) -> Bool {
        let now: State = next.map { .user($0) } ?? .nobody
        if state == .unknown && answer {
            state = now
            return false
        }
        if state == now { return false }
        state = now
        return true
    }

    /// The key a signed-in user is told apart by: the row's id, or the whole
    /// record when it has none. Written as the browser writes it
    /// (sessionKeyOf in runtime.js), as JSON.
    static func key(of user: MarValue) -> String {
        if case .record(let fields, _) = user, let id = fields["id"] {
            return "id:" + ((try? MarJSONCodec.jsonText(id)) ?? String(describing: id))
        }
        return (try? MarJSONCodec.jsonText(user)) ?? String(describing: user)
    }

    /// The key a whoami answer names: `Just user` is that user's, `Nothing`
    /// is nobody's.
    static func key(ofAnswer answer: MarValue) -> String? {
        guard case .ctor("Just", let args) = answer, let user = args.first else { return nil }
        return key(of: user)
    }
}
