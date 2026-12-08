// Async HTTP for the runtime: fire-and-dispatch semantics. Mirrors
// the JS pattern in runtime.js where `fetch().then(toMsg → dispatch)`
// is the universal shape for Service.call / Http.get / Http.post.
//
// The Effect itself returns synchronously; the response (Ok body /
// Err message) is wrapped in a Result and turned into a Msg by the
// user-supplied `toMsg` function, which is then dispatched into the
// running page's update loop.

import Foundation

enum MarHTTP {

    /// Response header carrying the freshly-minted session token on a
    /// successful POST /_auth/verify-code. Mirror of the server-side
    /// `bearerTokenHeader` constant in internal/jsserve/auth.go. The
    /// runtime grabs it, stashes the value in Keychain, and attaches
    /// it as `Authorization: Bearer …` to the requests that go to the
    /// app's own server (attachBearer).
    static let bearerTokenHeader = "X-Mar-Auth-Token"

    /// Request header carrying the app's key for sign-in codes. Mirror of
    /// `SignInKeyHeader` in internal/jsserve/auth.go.
    static let signInKeyHeader = "X-Mar-Sign-In-Key"

    /// The cookie the server sets on sign-in for browsers. Mirror of
    /// `cookieName` in internal/jsserve/auth.go. The phone signs in with the
    /// Bearer only, so the name is here for forgetSessionCookies.
    static let sessionCookieName = "mar_session"

    /// The URLSession every request of the runtime goes through. It neither
    /// stores nor sends cookies. The phone's credential is the Bearer from the
    /// Keychain, which attachBearer gives to the app's own server only. A
    /// cookie jar would keep a second copy of the session: the server sets a
    /// mar_session cookie on sign-in and accepts it when no Bearer comes, and
    /// sign-out cannot count on removing it, because its POST is not awaited.
    static let session: URLSession = {
        let config = URLSessionConfiguration.default
        config.httpCookieStorage = nil
        config.httpShouldSetCookies = false
        return URLSession(configuration: config)
    }()

    /// Removes the session cookie from the shared cookie jar. `session` never
    /// puts one there, but a phone updated from a version of the app that sent
    /// its requests through URLSession.shared still has the one that version
    /// stored, and AsyncImage (UI.image) sends whatever the shared jar holds.
    /// Called at launch and on sign-out.
    static func forgetSessionCookies() {
        let jar = HTTPCookieStorage.shared
        for cookie in jar.cookies ?? [] where cookie.name == sessionCookieName {
            jar.deleteCookie(cookie)
        }
    }

    /// Attach the stored bearer to `req` when the request goes to the app's
    /// own server, and only then. That is the rule a browser applies to the
    /// web client's cookie (fetch sends credentials same-origin), so an
    /// Http.get to a third-party API, or to a URL taken from data, goes out
    /// without the session on both clients. No-op when there's no stored
    /// token: that's the pre-login state, the request goes out anonymous, and
    /// the server returns 401 if the route required auth. Called from every
    /// request site so the runtime never forgets a credential, and never
    /// sends it elsewhere.
    @MainActor
    private static func attachBearer(_ req: inout URLRequest) {
        guard let url = req.url, isServerOrigin(url, server: MarDispatcher.shared.baseURL) else {
            return
        }
        if let tok = MarKeychain.load(forKey: MarKeychain.sessionTokenKey) {
            req.setValue("Bearer \(tok)", forHTTPHeaderField: "Authorization")
        }
    }

    /// The app's key for sign-in codes, sent when a code is asked for and
    /// with every guess at it. A code answers only to the key it was asked
    /// for with (CheckCode in internal/auth), so someone who knows an
    /// address cannot spend its codes with wrong guesses. Kept in the
    /// Keychain, so a code asked for before the app was closed can be
    /// entered once it is reopened; where the Keychain refuses it, the key
    /// lasts as long as the process. Mirrors signInKey in runtime.js.
    @MainActor private static var signInKeyValue: String?

    @MainActor
    static func signInKey() -> String {
        if let key = signInKeyValue {
            return key
        }
        if let kept = MarKeychain.load(forKey: MarKeychain.signInKeyKey), isSignInKey(kept) {
            signInKeyValue = kept
            return kept
        }
        // 32 bytes from the system's generator, which is cryptographically
        // secure on Apple platforms, in base64url as the browser writes it.
        let bytes = (0..<32).map { _ in UInt8.random(in: .min ... .max) }
        let key = Data(bytes).base64EncodedString()
            .replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "=", with: "")
        MarKeychain.save(key, forKey: MarKeychain.signInKeyKey)
        signInKeyValue = key
        return key
    }

    /// A key as signInKey makes one: 43 characters of base64url.
    private static func isSignInKey(_ s: String) -> Bool {
        s.utf8.count == 43 && s.utf8.allSatisfy { c in
            (c >= 0x41 && c <= 0x5A) || (c >= 0x61 && c <= 0x7A) || (c >= 0x30 && c <= 0x39)
                || c == 0x2D || c == 0x5F
        }
    }

    /// A request to one of the server's sign-in endpoints: appRequest, with
    /// the session when there is one (attachBearer), and the app's sign-in
    /// key.
    @MainActor
    static func signInRequest(url: URL, body: Data?) -> URLRequest {
        var req = appRequest(method: "POST", url: url, body: body)
        attachBearer(&req)
        req.setValue(signInKey(), forHTTPHeaderField: signInKeyHeader)
        return req
    }

    /// A request to the app's own server. One that can change something
    /// (any method but GET and HEAD) says it is JSON, with a body or without
    /// one (sign-out, a DELETE): the server refuses a write that does not,
    /// because that is a request any web page's form could send
    /// (refuseUnsafeWrite in internal/jsserve). Mirrors the browser's
    /// Service.call and Auth requests in runtime.js.
    static func appRequest(method: String, url: URL, body: Data?) -> URLRequest {
        var req = URLRequest(url: url)
        req.httpMethod = method
        req.httpBody = body
        if method != "GET" && method != "HEAD" {
            req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        }
        return req
    }

    /// Whether `url` has the origin of `server`: the same scheme and host,
    /// without regard to case, and the same port, a missing one being the
    /// scheme's default. A relative URL is read as resolved, so a path that
    /// resolves to another host (`//other.example`) is another origin.
    ///
    /// Not private: internal/iosbundle drives it through the core harness.
    static func isServerOrigin(_ url: URL, server: URL) -> Bool {
        let a = url.absoluteURL
        let b = server.absoluteURL
        guard let scheme = a.scheme?.lowercased(), scheme == b.scheme?.lowercased(),
              let host = a.host?.lowercased(), !host.isEmpty, host == b.host?.lowercased() else {
            return false
        }
        return (a.port ?? defaultPort(scheme)) == (b.port ?? defaultPort(scheme))
    }

    private static func defaultPort(_ scheme: String) -> Int? {
        switch scheme {
        case "http": return 80
        case "https": return 443
        default: return nil
        }
    }

    /// Wipe the local credential. Called on Auth.logout and any time
    /// the server tells us the session is invalid (401 on a Service
    /// call, /_auth/whoami returning null). Idempotent: Keychain delete
    /// of a missing key is a no-op.
    @MainActor
    static func clearStoredToken() {
        MarKeychain.delete(forKey: MarKeychain.sessionTokenKey)
    }

    /// Auth.logout's network half. POSTs /_auth/logout with the Bearer, so
    /// the server deletes that session row, without waiting for the answer,
    /// then removes every copy of the credential the phone holds: the
    /// Keychain token (read into the request first) and any session cookie
    /// in the shared jar. So the phone is signed out whether or not the POST
    /// lands. One that does not leaves the row on the server until it
    /// expires, with nothing on the phone that can use it.
    @MainActor
    static func fireLogout() {
        if let url = MarDispatcher.shared.resolve(path: "/_auth/logout") {
            var req = appRequest(method: "POST", url: url, body: nil)
            attachBearer(&req)
            session.dataTask(with: req) { _, _, _ in }.resume()
        }
        clearStoredToken()
        forgetSessionCookies()
    }

    /// Generic HTTP fire (used by Http.get / Http.post). `url` is resolved
    /// relative to the app's server, as the browser resolves it relative
    /// to the page: an absolute URL stays as written, a root-relative one
    /// ("/levels.json", a file in public/) goes to the server, and a
    /// scheme-relative one ("//host/x") to that host. Read bare, a relative
    /// URL has no scheme and no host, and URLSession refuses it. The session
    /// goes with the request when it lands on the server's origin, which a
    /// root-relative URL always does (attachBearer). `body` is sent as-is
    /// (already JSON-encoded by caller); when nil the request goes out
    /// without a body.
    @MainActor
    static func fire(method: String, url: String, body: String?, toMsg: MarValue, reply: @escaping MarReply) {
        guard let u = MarDispatcher.shared.resolve(path: url) else {
            dispatchErr(toMsg, message: "invalid URL: \(url)", reply: reply)
            return
        }
        send(method: method, url: u, body: body, toMsg: toMsg, reply: reply)
    }

    /// Service.call variant: `method` is the contract's HTTP verb and
    /// `built` what buildServiceRequest built: its `url` (typed path
    /// params substituted in, the rest in the `q` query param for GET /
    /// DELETE), relative to the discovered / configured baseURL (resolved
    /// by MarDispatcher), and its `body`, the JSON-encoded payload for POST
    /// / PUT / PATCH, or nil when there's nothing to send. Response is
    /// parsed as JSON before being wrapped in `Ok` so user code gets a
    /// typed value back instead of a raw string. A request it refused (a
    /// path param that cannot fill its segment) sends nothing and delivers
    /// `Err (ServerError message)`, as the browser does.
    static func fireService(
        method: String,
        request built: Result<MarBuiltins.ServiceRequest, MarBuiltins.ServicePathRefusal>,
        toMsg: MarValue,
        responseShape: MarWireShape? = nil,
        reply: @escaping MarReply
    ) {
        let request: MarBuiltins.ServiceRequest
        switch built {
        case .success(let r):
            request = r
        case .failure(let refusal):
            dispatchServiceErr(toMsg, message: refusal.message, reply: reply)
            return
        }
        Task { @MainActor in
            guard let url = MarDispatcher.shared.resolve(path: request.url) else {
                dispatchServiceErr(toMsg, message: "invalid service path: \(request.url)", reply: reply)
                return
            }
            var req = appRequest(method: method, url: url, body: request.body.map { Data($0.utf8) })
            attachBearer(&req)
            sendService(req, toMsg: toMsg, responseShape: responseShape, reply: reply)
        }
    }

    /// @MainActor: the wire shape is a mutable class built at load, so it is
    /// not Sendable, and this hands it to a main-actor continuation. Saying
    /// the function is main-actor is the truth -- it is called from a builtin
    /// -- and it is the alternative to claiming the shape is Sendable, which
    /// it is not.
    @MainActor
    private static func send(method: String, url: URL, body: String?, toMsg: MarValue, reply: @escaping MarReply) {
        var req = URLRequest(url: url)
        req.httpMethod = method
        if let body, method != "GET", method != "DELETE" {
            req.httpBody = body.data(using: .utf8)
            req.setValue("application/json", forHTTPHeaderField: "Content-Type")
        }
        attachBearer(&req)
        session.dataTask(with: req) { data, response, error in
            let result = makeStringResult(data: data, response: response, error: error)
            Task { @MainActor in
                deliverMsg(result: result, toMsg: toMsg, reply: reply)
            }
        }.resume()
    }

    private static func sendService(
        _ req: URLRequest, toMsg: MarValue, responseShape: MarWireShape?, reply: @escaping MarReply
    ) {
        session.dataTask(with: req) { data, response, error in
            // Auth-expiry interceptor: 401 from a Service.call means
            // the session is gone. Route to signInPath instead of
            // surfacing the Err to user code. Mirrors the JS runtime's
            // handleAuthExpired so app code looks identical on both
            // platforms (no per-update auth-checks anywhere).
            let status = (response as? HTTPURLResponse)?.statusCode ?? 0
            if status == 401 {
                Task { @MainActor in
                    MarSharedRegistry.followSession(nil, answer: false)
                    // Token's no good: wipe it so the sign-in screen
                    // doesn't keep re-trying the same dead credential
                    // and so the next cold start lands on sign-in
                    // cleanly instead of bouncing through a 401.
                    clearStoredToken()
                    if AppContext.shared.handleAuthExpired() {
                        return
                    }
                    // No signInPath configured: fall through and
                    // surface Err Unauthorized so the app at least
                    // sees something.
                    let r = makeServiceResult(data: data, response: response, error: error, responseShape: responseShape)
                    deliverServiceResult(r, toMsg: toMsg, reply: reply)
                }
                return
            }
            let r = makeServiceResult(data: data, response: response, error: error, responseShape: responseShape)
            Task { @MainActor in
                deliverServiceResult(r, toMsg: toMsg, reply: reply)
            }
        }.resume()
    }

    /// GET /_auth/whoami as an async function (no dispatcher dependency).
    ///
    /// The path is the server's: /_auth/whoami is what internal/jsserve
    /// mounts and what the browser asks. This asked /_auth/me, a path no
    /// server ever served; the server answered it with the app's HTML
    /// shell and a 200, which does not parse as JSON, so it read as "no
    /// user" and every Page.protected sent a signed-in person back to
    /// sign-in. TestEveryAuthPathAClientAsksForIsServed (internal/jsserve)
    /// holds both clients' auth paths to the server's routes.
    /// Used by the gating layer (LoadedShell) to bootstrap auth before
    /// any page is mounted. Returns:
    ///   .ctor("Just", [user]): logged in
    ///   .ctor("Nothing", [])  - not logged in
    ///   nil                   - network error (caller decides how to surface)
    static func fetchAuthMe() async -> MarValue? {
        let built: URLRequest? = await MainActor.run {
            guard let url = MarDispatcher.shared.resolve(path: "/_auth/whoami") else { return nil }
            var req = URLRequest(url: url)
            attachBearer(&req)
            return req
        }
        guard let req = built else { return nil }
        do {
            let (data, response) = try await session.data(for: req)
            if let http = response as? HTTPURLResponse, !(200..<300).contains(http.statusCode) {
                if http.statusCode == 401 {
                    await MainActor.run { clearStoredToken() }
                }
                return nil
            }
            let any = try? MarJSONCodec.parse(data)
            // A body that will not decode is "no user", which is the
            // failure this function already has a shape for.
            if let any, !(any is NSNull), let user = try? MarJSONCodec.jsonToMar(any) {
                return .ctor(tag: "Just", args: [user])
            }
            return .ctor(tag: "Nothing", args: [])
        } catch {
            return nil
        }
    }

    /// GET /_auth/whoami. Body is either a JSON user record or `null`.
    /// Resolves to `Ok (Just user)` or `Ok Nothing`. Network errors
    /// resolve to `Err message`.
    /// @MainActor: the wire shape is a mutable class built at load, so it is
    /// not Sendable, and this hands it to a main-actor continuation. Saying
    /// the function is main-actor is the truth -- it is called from a builtin
    /// -- and it is the alternative to claiming the shape is Sendable, which
    /// it is not.
    @MainActor
    static func fireAuthMe(toMsg: MarValue, userShape: MarWireShape? = nil, reply: @escaping MarReply) {
        Task { @MainActor in
            guard let url = MarDispatcher.shared.resolve(path: "/_auth/whoami") else {
                dispatchErr(toMsg, message: "invalid auth path: /_auth/whoami", reply: reply)
                return
            }
            var req = URLRequest(url: url)
            attachBearer(&req)
            session.dataTask(with: req) { data, response, error in
                let outcome: FetchOutcome
                if let error {
                    outcome = .err(transportMessage(error))
                } else if let http = response as? HTTPURLResponse,
                          !(200..<300).contains(http.statusCode) {
                    let body = data.flatMap { String(data: $0, encoding: .utf8) } ?? ""
                    outcome = .err(body.isEmpty ? "HTTP \(http.statusCode)" : body)
                } else {
                    let raw = data ?? Data()
                    let any = try? MarJSONCodec.parse(raw)
                    // `null` is a signed-out answer. Anything else is supposed
                    // to be the app's own user, and used to become `Nothing`
                    // when it was not — so a server that had moved on made the
                    // phone report the person as signed out, silently, while
                    // the browser said the response did not match.
                    if any == nil {
                        outcome = .err(notJSONMessage)
                    } else if any is NSNull {
                        outcome = .okJSON(.ctor(tag: "Nothing", args: []))
                    } else if let user = try? MarJSONCodec.jsonToMar(any!) {
                        if let shape = userShape, let err = MarWire.check(user, shape) {
                            outcome = .err(wireMismatchMessage(err))
                        } else {
                            let checked = userShape.map { MarWire.coerce(user, $0) } ?? user
                            outcome = .okJSON(.ctor(tag: "Just", args: [checked]))
                        }
                    } else {
                        outcome = .err(notJSONMessage)
                    }
                }
                Task { @MainActor in
                    if case .okJSON(let found) = outcome {
                        MarSharedRegistry.followSession(MarStoreSession.key(ofAnswer: found), answer: true)
                    }
                    deliverMsg(result: outcome, toMsg: toMsg, reply: reply)
                }
            }.resume()
        }
    }

    /// Extract a stable error code from an HTTP error response body.
    ///
    /// Mar's framework endpoints (auth, rate-limit middleware, admin)
    /// consistently shape error bodies as `{"error": "snake_case_code", ...}`.
    /// When that shape is present, return just the code so user code
    /// can `case` on it cleanly. Otherwise fall back to the raw body
    /// or, if even the body is empty, to "HTTP <status>".
    ///
    /// Mirrors the JS runtime's `decodeServerError`. Without this,
    /// a 429 from the gateway limiter would surface in a Result.Err
    /// as the literal JSON string `{"error":"rate_limited",...}`,
    /// defeating the point of having stable codes server-side.
    ///
    /// Not private: internal/iosbundle/swift_core_test.go calls this directly.
    /// The wording a failed call surfaces is the only thing a user sees when a
    /// service is down, and it used to be compared on no runtime at all.
    static func decodeServerError(body data: Data, fallbackBody: String, status: Int) -> String {
        var decoded = fallbackBody
        if let any = try? MarJSONCodec.parse(data) as? [String: Any],
           let code = any["error"] as? String {
            // Even when the code is EMPTY. An empty code is no code, and the
            // envelope was still understood, so the raw JSON is not what to
            // show a user. Refusing empty here and falling back to the body
            // was how `{"error":""}` reached the phone as the literal
            // `{"error":""}` while the browser said `HTTP 500`.
            decoded = code
        }
        return decoded.isEmpty ? "HTTP \(status)" : decoded
    }

    // MARK: - Result builders

    private enum FetchOutcome {
        case ok(String)
        case okJSON(MarValue)
        case err(String)
    }

    private static func makeStringResult(data: Data?, response: URLResponse?, error: Error?) -> FetchOutcome {
        if let error { return .err(transportMessage(error)) }
        let raw = data ?? Data()
        let body = String(data: raw, encoding: .utf8) ?? ""
        if let http = response as? HTTPURLResponse, !(200..<300).contains(http.statusCode) {
            return .err(decodeServerError(body: raw, fallbackBody: body, status: http.statusCode))
        }
        return .ok(body)
    }

    @MainActor
    private static func deliverMsg(result: FetchOutcome, toMsg: MarValue, reply: MarReply) {
        let resultValue: MarValue
        switch result {
        case .ok(let s):
            resultValue = .ctor(tag: "Ok", args: [.string(s)])
        case .okJSON(let v):
            resultValue = .ctor(tag: "Ok", args: [v])
        case .err(let m):
            resultValue = .ctor(tag: "Err", args: [.string(m)])
        }
        do {
            let msg = try Eval.apply(toMsg, resultValue)
            reply(msg)
        } catch {
            // toMsg failed to apply: surface it as a console
            // diagnostic. There's nowhere good to dispatch this since
            // the failure is in the message-construction itself.
            print("[mar] toMsg failed: \(error.localizedDescription)")
        }
    }

    // MARK: Auth outcome boundary (Auth.RequestOutcome / Auth.VerifyOutcome)

    /// How an auth endpoint's answer becomes an outcome: the constructor a
    /// success carries (`ok`, given the user record) and the domain codes the
    /// endpoint is known to emit (`code`). @Sendable: both are captured by
    /// URLSession's @Sendable completion handler. They only build ctors from
    /// their arguments (no shared state), so the annotation is free.
    struct AuthOutcomes: Sendable {
        let ok: @Sendable (MarValue) -> MarValue
        let code: @Sendable (String) -> MarValue?
    }

    /// Auth.requestCode: CodeSent, which never reveals whether the email has
    /// an account.
    static let requestCodeOutcomes = AuthOutcomes(ok: { _ in .ctor(tag: "CodeSent", args: []) }, code: requestCodeOutcome)

    /// Auth.verifyCode: SignedIn with the user.
    static let verifyCodeOutcomes = AuthOutcomes(ok: { user in .ctor(tag: "SignedIn", args: [user]) }, code: verifyCodeOutcome)

    /// Drives Auth.requestCode / Auth.verifyCode: domain codes the endpoint
    /// is known to emit become typed outcome constructors in the Ok (the
    /// screen cases on them); everything else is transport and becomes a
    /// Service.Error in the Err, exactly like Service.call. Mirrors the JS
    /// runtime's authOutcomePost. Still captures the X-Mar-Auth-Token
    /// header on success so the Bearer credential lands in the Keychain.
    static func fireAuthOutcome(
        path: String,
        body: MarValue?,
        outcomes: AuthOutcomes,
        toMsg: MarValue,
        userShape: MarWireShape? = nil,
        reply: @escaping MarReply
    ) {
        Task { @MainActor in
            guard let url = MarDispatcher.shared.resolve(path: path) else {
                dispatchServiceErr(toMsg, message: "invalid auth path: \(path)", reply: reply)
                return
            }
            let payload = body.flatMap { (try? MarJSONCodec.jsonText($0)).map { Data($0.utf8) } }
            let req = signInRequest(url: url, body: payload)
            session.dataTask(with: req) { data, response, error in
                if let http = response as? HTTPURLResponse,
                   (200..<300).contains(http.statusCode),
                   let headerToken = http.value(forHTTPHeaderField: bearerTokenHeader),
                   !headerToken.isEmpty {
                    MarKeychain.save(headerToken, forKey: MarKeychain.sessionTokenKey)
                }
                let resultValue = makeAuthOutcomeResult(
                    data: data, response: response, error: error,
                    okOutcome: outcomes.ok, mapCode: outcomes.code, userShape: userShape
                )
                Task { @MainActor in
                    // A sign-in starts a session, the stores' first news of it.
                    if case .ctor("Ok", let ok) = resultValue,
                       case .ctor("SignedIn", let signed)? = ok.first, let user = signed.first {
                        MarSharedRegistry.followSession(MarStoreSession.key(of: user), answer: false)
                    }
                    deliverServiceResult(resultValue, toMsg: toMsg, reply: reply)
                }
            }.resume()
        }
    }

    // Not private: internal/iosbundle drives it, so the auth port is compared
    // with the browser's without a real request.
    static func makeAuthOutcomeResult(
        data: Data?, response: URLResponse?, error: Error?,
        okOutcome: (MarValue) -> MarValue,
        mapCode: (String) -> MarValue?,
        userShape: MarWireShape? = nil
    ) -> MarValue {
        if error != nil {
            return .ctor(tag: "Err", args: [serviceErrorOffline()])
        }
        let bodyData = data ?? Data()
        let bodyString = String(data: bodyData, encoding: .utf8) ?? ""
        if let http = response as? HTTPURLResponse, !(200..<300).contains(http.statusCode) {
            let code = decodeServerError(body: bodyData, fallbackBody: bodyString, status: http.statusCode)
            if let domain = mapCode(code) {
                return .ctor(tag: "Ok", args: [domain])
            }
            let se = serviceErrorFromResponse(status: http.statusCode, body: bodyData, fallbackBody: bodyString)
            return .ctor(tag: "Err", args: [se])
        }
        // What the endpoint answered is supposed to be the app's own user.
        // Before the auth port had a shape, a body that would not parse became
        // `()` and `Auth.SignedIn ()` reached code typed as a user record; a
        // body of the WRONG shape reached it just as intact.
        guard let any = try? MarJSONCodec.parse(bodyData),
              let decoded = try? MarJSONCodec.jsonToMar(any) else {
            return .ctor(tag: "Err",
                         args: [.ctor(tag: "ServerError", args: [.string(notJSONMessage)])])
        }
        if let shape = userShape, let err = MarWire.check(decoded, shape) {
            return .ctor(tag: "Err",
                         args: [.ctor(tag: "ServerError",
                                      args: [.string(wireMismatchMessage(err))])])
        }
        let checked = userShape.map { MarWire.coerce(decoded, $0) } ?? decoded
        return .ctor(tag: "Ok", args: [okOutcome(checked)])
    }

    // MARK: Service.call result (Service.Error union)
    //
    // A Service.call delivers `Result Service.Error resp`: the Err is a
    // union (Offline / Unauthorized / RateLimited / ServerError String), not
    // a string, so transport failure is a value the app cases on. Mirrors
    // the JS runtime's serviceErrorFromResponse / serviceErrorOffline and the
    // Go serviceErrorString.

    static func serviceErrorOffline() -> MarValue {
        .ctor(tag: "Offline", args: [])
    }

    static func serviceErrorFromResponse(status: Int, body: Data, fallbackBody: String) -> MarValue {
        if status == 401 { return .ctor(tag: "Unauthorized", args: []) }
        if status == 429 { return .ctor(tag: "RateLimited", args: []) }
        let msg = decodeServerError(body: body, fallbackBody: fallbackBody, status: status)
        return .ctor(tag: "ServerError", args: [.string(msg)])
    }

    /// What a 401 from a Service.call decides, as a function of three facts.
    ///
    /// The decision used to live inside MarAppContext, reading instance fields
    /// and calling navigate, which put it out of reach of any harness that
    /// cannot build an @Observable object. Both clients agreed when read side
    /// by side -- and four readings this same day turned out to be wrong, so
    /// reading is not the same as checking. Here it is a function, and
    /// internal/parityfixture holds it to the browser's answers.
    ///
    /// What stays on the platform: WHERE the remembered path is kept, and the
    /// filtering of it. The browser's ?next= comes from a URL a person can
    /// type and needs isSafeReturnPath; the phone's comes from its own nav
    /// stack and does not. That is chrome. The lifecycle is this:
    struct AuthExpiry: Equatable {
        /// The runtime took over, and the caller must not surface the Err.
        let handled: Bool
        /// It should navigate to the sign-in path now. False when a redirect
        /// is already under way: the second 401 of a burst must not re-navigate.
        let navigate: Bool
        /// Remember this path to return to, or nil for none. Nil when the user
        /// is already on the sign-in page, because ?next=/sign-in is a loop.
        let capture: String?
    }

    static func decideAuthExpiry(signInPath: String, alreadyRedirecting: Bool,
                                 currentPath: String) -> AuthExpiry {
        // No sign-in page configured: nothing to take over with, so the Err
        // reaches the app and it at least sees something.
        if signInPath.isEmpty {
            return AuthExpiry(handled: false, navigate: false, capture: nil)
        }
        if alreadyRedirecting {
            return AuthExpiry(handled: true, navigate: false, capture: nil)
        }
        return AuthExpiry(handled: true, navigate: true,
                          capture: currentPath == signInPath ? nil : currentPath)
    }

    /// The domain codes /_auth/verify-code is known to emit, and the outcome
    /// each becomes. A code here is a SCREEN the app has a case for; anything
    /// else is transport and becomes a Service.Error.
    ///
    /// One definition, because there were three: the builtin, the shaped
    /// builtin, and the offline driver each carried a copy, so sabotaging the
    /// real one did not fail the test that compares it. Keep it identical to
    /// authVerifyCode's mapCode in internal/jsserve/runtime.js.
    static func verifyCodeOutcome(_ code: String) -> MarValue? {
        switch code {
        case "invalid_code":      return .ctor(tag: "WrongCode", args: [])
        case "too_many_attempts": return .ctor(tag: "TooManyAttempts", args: [])
        default:                  return nil
        }
    }

    /// The codes /_auth/request-code is known to emit.
    static func requestCodeOutcome(_ code: String) -> MarValue? {
        switch code {
        case "rate_limited":  return .ctor(tag: "RateLimited", args: [])
        case "invalid_email": return .ctor(tag: "InvalidEmail", args: [])
        default:              return nil
        }
    }

    /// The sentence a TRANSPORT failure gets.
    ///
    /// Foundation's `localizedDescription` is the host's wording and it is
    /// LOCALIZED: the same dropped connection read one way on an English
    /// phone and another way on a Portuguese one, while the browser answered
    /// with one of two fixed sentences either way. These are those two
    /// sentences; friendlyFetchError in internal/jsserve/runtime.js is the
    /// other half, and internal/parityfixture holds them both.
    static func transportMessage(_ error: Error) -> String {
        // navigator.onLine === false is what the browser branches on, and
        // notConnectedToInternet is the same condition: no route at all,
        // rather than a request that started and failed.
        if (error as NSError).code == NSURLErrorNotConnectedToInternet {
            return "You appear to be offline. Check your connection and try again."
        }
        return "Couldn't reach the server. Try again in a moment."
    }

    /// The sentence a response of the wrong shape gets, the same one
    /// Service.call gives. Keep it identical to the browser's.
    static func wireMismatchMessage(_ detail: String) -> String {
        "the response does not match what this app expects: \(detail)"
    }

    /// The sentence a body that is not JSON gets, on every runtime.
    static let notJSONMessage = "decode failed: the document is not valid JSON"

    // Not private: this is the phone's WIRE PORT — where bytes off the network
    // become a Mar value — and internal/iosbundle drives it directly so the
    // port is compared with the browser's without needing a real request.
    /// Builds the Result a Service.call delivers: Ok decoded-value, or Err
    /// carrying a Service.Error. The String variant (makeStringResult) stays
    /// for Http.get/post, whose Err is still a bare String.
    static func makeServiceResult(data: Data?, response: URLResponse?, error: Error?, responseShape: MarWireShape?) -> MarValue {
        if error != nil {
            return .ctor(tag: "Err", args: [serviceErrorOffline()])
        }
        let bodyData = data ?? Data()
        let bodyString = String(data: bodyData, encoding: .utf8) ?? ""
        if let http = response as? HTTPURLResponse, !(200..<300).contains(http.statusCode) {
            let se = serviceErrorFromResponse(status: http.statusCode, body: bodyData, fallbackBody: bodyString)
            return .ctor(tag: "Err", args: [se])
        }
        // Two failures live here and they are not the same failure. A body
        // that is not JSON is Mar's own sentence, identical on every runtime;
        // anything after that keeps its own words. Foundation's message is
        // neither: it is LOCALIZED, so the same broken response read
        // differently depending on the language the phone was set to. Fixed
        // once already in MarWire; it was alive here too.
        let any: Any
        do {
            any = try MarJSONCodec.parse(bodyData)
        } catch {
            let se: MarValue = .ctor(tag: "ServerError",
                args: [.string(notJSONMessage)])
            return .ctor(tag: "Err", args: [se])
        }
        do {
            let decoded = try MarJSONCodec.jsonToMar(any)
            // The response was not produced by the type system either. It
            // comes from this app's own server, so the realistic mismatch is
            // version skew: a phone still running an embedded snapshot
            // against a server whose response type has moved. It goes where
            // a body that would not decode already goes.
            if let shape = responseShape {
                if let err = MarWire.check(decoded, shape) {
                    let se: MarValue = .ctor(tag: "ServerError",
                        args: [.string("the response does not match what this app expects: \(err)")])
                    return .ctor(tag: "Err", args: [se])
                }
                return .ctor(tag: "Ok", args: [MarWire.coerce(decoded, shape)])
            }
            return .ctor(tag: "Ok", args: [decoded])
        } catch {
            let se: MarValue = .ctor(tag: "ServerError", args: [.string(notJSONMessage)])
            return .ctor(tag: "Err", args: [se])
        }
    }

    @MainActor
    private static func deliverServiceResult(_ resultValue: MarValue, toMsg: MarValue, reply: MarReply) {
        do {
            let msg = try Eval.apply(toMsg, resultValue)
            reply(msg)
        } catch {
            print("[mar] toMsg failed: \(error.localizedDescription)")
        }
    }

    /// Service-path variant of dispatchErr: an internal failure (bad path)
    /// surfaces as Err (ServerError msg) so the value matches the
    /// Result Service.Error type user code expects.
    private static func dispatchServiceErr(_ toMsg: MarValue, message: String, reply: @escaping MarReply) {
        Task { @MainActor in
            let se: MarValue = .ctor(tag: "ServerError", args: [.string(message)])
            do {
                let msg = try Eval.apply(toMsg, .ctor(tag: "Err", args: [se]))
                reply(msg)
            } catch {
                print("[mar] error dispatch failed: \(error.localizedDescription)")
            }
        }
    }

    private static func dispatchErr(_ toMsg: MarValue, message: String, reply: @escaping MarReply) {
        Task { @MainActor in
            do {
                let msg = try Eval.apply(toMsg, .ctor(tag: "Err", args: [.string(message)]))
                reply(msg)
            } catch {
                print("[mar] error dispatch failed: \(error.localizedDescription)")
            }
        }
    }
}
