import Foundation

// A command-line driver for the iOS interpreter CORE: decode a program.json,
// evaluate a named top-level value, print it. The Swift equivalent of the
// browser's __marEvalValue, without a simulator.
//
// Foundation reads `-AppleLocale <id>` anywhere on the command line as the
// device's locale (and its calendar, `ja_JP@calendar=japanese`), which is how
// a test runs the core as a phone set to another locale. The pair is taken out
// of the arguments every mode below reads.
let args: [String] = {
    var out: [String] = []
    var skip = false
    for a in CommandLine.arguments {
        if skip { skip = false; continue }
        if a == "-AppleLocale" { skip = true; continue }
        out.append(a)
    }
    return out
}()

// Second mode: the failure wording a service call surfaces. It has no Go
// counterpart -- the server is what fails, the two CLIENTS are what have to
// agree about how it reads -- so this prints the phone's answer for the
// browser's test to compare against.
if args.count >= 4, args[1] == "--http-error" {
    let status = Int(args[2]) ?? 0
    let body = args[3]
    let data = body.data(using: .utf8) ?? Data()
    print(MarHTTP.decodeServerError(body: data, fallbackBody: body, status: status))
    exit(0)
}

// Third mode: the wire port itself. Bytes and a status in, a Mar value out --
// the same journey a real response makes, minus URLSession.
if args.count >= 4, args[1] == "--service-result" {
    let status = Int(args[2]) ?? 0
    let body = args[3]
    let data = body.data(using: .utf8) ?? Data()
    let response = HTTPURLResponse(url: URL(string: "https://example.invalid/api/ping")!,
                                   statusCode: status, httpVersion: nil, headerFields: nil)
    let v = MarHTTP.makeServiceResult(data: data, response: response, error: nil, responseShape: nil)
    // Print the Err's message, or "Ok <value>", so both clients are compared
    // on the sentence a program actually receives.
    if case .ctor(let tag, let cargs) = v {
        if tag == "Err", let inner = cargs.first, case .ctor(let etag, let eargs) = inner {
            if let m = eargs.first, case .string(let s) = m { print(s) } else { print(etag) }
        } else if let ok = cargs.first {
            print("Ok " + String(describing: ok))
        }
    }
    exit(0)
}

// Fourth mode: the AUTH port. Same journey as --service-result, through the
// sign-in endpoint's decoder, so the user record the app is handed is compared
// with the browser's for the same body.
if args.count >= 4, args[1] == "--auth-verify" {
    let status = Int(args[2]) ?? 0
    let body = args[3]
    let data = body.data(using: .utf8) ?? Data()
    let response = HTTPURLResponse(url: URL(string: "https://example.invalid/_auth/verify-code")!,
                                   statusCode: status, httpVersion: nil, headerFields: nil)
    // { id : Int, email : String }: the shape the probe program declares,
    // unless a fifth argument carries one, as the checker stamped it on a
    // program's Auth.verifyCode. Built through decode rather than by hand,
    // which is both the real path and the only one now that a shape's fields
    // are private(set) -- built once, then read, and the compiler keeps it
    // that way.
    // A fifth argument that is not a shape is refused, not replaced by the
    // default: a test that passed its program's shape and silently got
    // {id, email} would be checking nothing.
    var given: Any? = nil
    if args.count >= 5 {
        guard let obj = try? JSONSerialization.jsonObject(with: Data(args[4].utf8)),
              MarWireShape.decode(obj) != nil else {
            FileHandle.standardError.write(Data("error: --auth-verify: the fifth argument is not a wire shape\n".utf8))
            exit(2)
        }
        given = obj
    }
    let shape = MarWireShape.decode(given ?? [
        "kind": "Record",
        "fields": [
            ["name": "id", "shape": ["kind": "Int"]],
            ["name": "email", "shape": ["kind": "String"]],
        ],
    ])!
    let v = MarHTTP.makeAuthOutcomeResult(
        data: data, response: response, error: nil,
        okOutcome: { user in .ctor(tag: "SignedIn", args: [user]) },
        mapCode: MarHTTP.verifyCodeOutcome,
        userShape: shape)
    if case .ctor(let tag, let cargs) = v {
        if tag == "Err", let inner = cargs.first, case .ctor(let etag, let eargs) = inner {
            if let m = eargs.first, case .string(let s) = m { print(s) } else { print(etag) }
        } else if let ok = cargs.first {
            // An Ok carries either the SignedIn user or a domain outcome; the
            // outcome's TAG is what a program cases on, so print that alone
            // when it has no argument.
            if case .ctor(let otag, let oargs) = ok, oargs.isEmpty {
                print("Ok " + otag)
            } else if given != nil, case .ctor("SignedIn", let uargs) = ok, let user = uargs.first,
                      let json = try? MarJSONCodec.jsonText(user) {
                // With a program's shape, the user the app is handed, written
                // back in the wire format, so it can be compared with the body
                // it was read from field by field.
                print("SignedIn " + json)
            } else {
                print("Ok " + String(describing: ok))
            }
        }
    }
    exit(0)
}

// Fifth mode: what a 401 decides. Three facts in, three answers out.
if args.count >= 5, args[1] == "--auth-expiry" {
    let d = MarHTTP.decideAuthExpiry(signInPath: args[2],
                                     alreadyRedirecting: args[3] == "true",
                                     currentPath: args[4])
    print("\(d.handled)|\(d.navigate)|\(d.capture ?? "")")
    exit(0)
}

// The date picker: each label is picked in the picker's zone for a device in
// the given time zone (noon of that day, as the picker's calendar names it),
// turned into the Date the program receives, and shown back. Prints
// "label days shownLabel" per label, or "label refused -" for a day the
// picker has no such label for or does not hand back.
func pickerZone(_ name: String) -> TimeZone {
    guard let device = TimeZone(identifier: name) else {
        print("unknown time zone \(name)")
        exit(1)
    }
    return MarCivil.pickerZone(device)
}

func pickerLabel(_ d: Date, _ cal: Calendar) -> String {
    let c = cal.dateComponents([.year, .month, .day], from: d)
    return String(format: "%04d-%02d-%02d", c.year ?? 0, c.month ?? 0, c.day ?? 0)
}

if args.count >= 4, args[1] == "--picker" {
    let tz = pickerZone(args[2])
    let cal = MarCivil.pickerCalendar(tz)
    for text in args[3...] {
        let p = text.split(separator: "-").compactMap { Int($0) }
        guard p.count == 3,
              let picked = cal.date(from: DateComponents(year: p[0], month: p[1], day: p[2], hour: 12)),
              pickerLabel(picked, cal) == text,
              let days = MarCivil.pickedDay(picked, tz) else {
            print("\(text) refused -")
            continue
        }
        print("\(text) \(days) \(pickerLabel(MarCivil.pickerDate(days, tz), cal))")
    }
    exit(0)
}

// The date picker's display: the label the picker shows for each Date (a day
// count), for a device in the given time zone. Prints "days shownLabel".
if args.count >= 4, args[1] == "--picker-show" {
    let tz = pickerZone(args[2])
    let cal = MarCivil.pickerCalendar(tz)
    for text in args[3...] {
        guard let days = Int(text) else {
            print("\(text) not-a-day")
            continue
        }
        print("\(text) \(pickerLabel(MarCivil.pickerDate(days, tz), cal))")
    }
    exit(0)
}

// Date.today itself, the effect a program runs, in the process's time zone
// (TZ). Prints "beforeMs days afterMs".
if args.count >= 2, args[1] == "--today-now" {
    MainActor.assumeIsolated {
        let before = Int((Date().timeIntervalSince1970 * 1000).rounded(.down))
        guard case .effect(let today)? = MarBuiltins.makeEnv().lookup("Date.today"),
              case .date(let days)? = try? today.run() else {
            print("Date.today is not an effect that gives a Date")
            exit(1)
        }
        let after = Int((Date().timeIntervalSince1970 * 1000).rounded(.down))
        print("\(before) \(days) \(after)")
    }
    exit(0)
}

// The first day of the week in the picker's calendar, for a device in the
// given time zone and the process's locale: 1 is Sunday, 2 Monday.
if args.count >= 3, args[1] == "--picker-week" {
    print(MarCivil.pickerCalendar(pickerZone(args[2])).firstWeekday)
    exit(0)
}

// Date.today: the day the device's wall clock shows at each instant (ms), in
// the given time zone. Prints "ms days".
if args.count >= 4, args[1] == "--today" {
    guard let tz = TimeZone(identifier: args[2]) else {
        print("unknown time zone \(args[2])")
        exit(1)
    }
    for text in args[3...] {
        guard let ms = Int(text) else {
            print("\(text) not-a-millisecond")
            continue
        }
        print("\(text) \(MarCivil.localDay(ms, tz))")
    }
    exit(0)
}

// The box UI.image takes on the phone, for each case
// "sizeW,sizeH,naturalW,naturalH,fills,availableW,availableH": a `size` or
// natural side of 0 is none, fills is "w" for `width fill`, "h" for `height
// fill`, "wh" for both and "-" for neither, and an available side of "-" is
// a container that does not say. Prints "w h", the numbers MarImageBox lays
// the picture out in (parityfixture.ImageBoxes holds the web's for the same
// cases).
if args.count >= 3, args[1] == "--image-box" {
    for text in args[2...] {
        let f = text.split(separator: ",", omittingEmptySubsequences: false).map(String.init)
        guard f.count == 7, let sw = Double(f[0]), let sh = Double(f[1]),
              let nw = Double(f[2]), let nh = Double(f[3]) else {
            print("\(text) malformed")
            continue
        }
        let box = MarBuiltins.imageBox(
            declared: sw == 0 && sh == 0 ? nil : (sw, sh),
            natural: nw == 0 && nh == 0 ? nil : (nw, nh),
            fills: (f[4].contains("w"), f[4].contains("h")),
            offered: (f[5] == "-" ? nil : Double(f[5]), f[6] == "-" ? nil : Double(f[6])))
        print("\(box.w) \(box.h)")
    }
    exit(0)
}

// The layout size of views built by the real builtins (MarView.sizing, which
// MarViewSizing and the button's label lay out): for each named value of the
// program, a View, prints "name width height box", where width is "-",
// "fill" or "chars N", height "-", "fill" or "lines N", and box the axes the
// view has a box of its own on, with its container giving it a width and a
// height and giving it neither, as "wh/w" ("-" for none).
if args.count >= 4, args[1] == "--view-sizing" {
    MainActor.assumeIsolated {
        do {
            let program = try MarJSONCodec.decodeProgram(try Data(contentsOf: URL(fileURLWithPath: args[2])))
            let env = MarBuiltins.makeEnv()
            for module in program.modules { try MarLoader.load(module: module, into: env) }
            func axes(_ b: (width: Bool, height: Bool)) -> String {
                let s = (b.width ? "w" : "") + (b.height ? "h" : "")
                return s.isEmpty ? "-" : s
            }
            for name in args[3...] {
                guard case .view(let view)? = env.lookup(name) else {
                    print("\(name) not-a-view")
                    continue
                }
                let sizing = view.sizing
                let width: String
                switch sizing.width {
                case .fill?: width = "fill"
                case .chars(let n)?: width = "chars \(n)"
                case nil: width = "-"
                }
                let height: String
                switch sizing.height {
                case .fill?: height = "fill"
                case .lines(let n)?: height = "lines \(n)"
                case nil: height = "-"
                }
                print("\(name) \(width) \(height) "
                      + axes(sizing.box(widthGiven: true, heightGiven: true)) + "/"
                      + axes(sizing.box(widthGiven: false, heightGiven: false)))
            }
        } catch {
            FileHandle.standardError.write(Data("error: \(error)\n".utf8))
            exit(1)
        }
    }
    exit(0)
}

// The runs of each argument a line cannot break inside (marUnbreakableRuns),
// which a text sized in `chars` keeps whole: one line per argument, the runs
// joined by "|".
if args.count >= 2, args[1] == "--unbreakable-runs" {
    for text in args[2...] {
        print(marUnbreakableRuns(text).joined(separator: "|"))
    }
    exit(0)
}

// A UI.confirm dialog's showings (MarConfirmShowing): each argument is one
// showing, a comma-separated list of what SwiftUI reports, in order:
// "confirm" and "cancel" are its buttons' actions, "dismiss" the answer the
// isPresented write makes a turn later, "withdraw" the program taking the
// dialog away. Prints the messages sent, comma-separated, or "-".
if args.count >= 3, args[1] == "--confirm" {
    MainActor.assumeIsolated {
        for text in args[2...] {
            let showing = MarConfirmShowing()
            var sent: [String] = []
            for event in text.split(separator: ",") {
                var msg: MarValue?
                switch event {
                case "confirm": msg = showing.answer(.ctor(tag: "Confirmed", args: []))
                case "cancel", "dismiss": msg = showing.answer(.ctor(tag: "Cancelled", args: []))
                case "withdraw": showing.withdraw()
                default:
                    print("\(text) unknown-event \(event)")
                    exit(2)
                }
                if case .ctor(let tag, _)? = msg { sent.append(tag) }
            }
            print("\(text) \(sent.isEmpty ? "-" : sent.joined(separator: ","))")
        }
    }
    exit(0)
}

// Sixth mode: the REQUEST a Service.call sends, built by the phone's own
// buildServiceRequest from a value in a program. The server's guard is what
// has to accept these bytes, so the test hands them to the server.
if args.count >= 6, args[1] == "--service-request" {
    MainActor.assumeIsolated {
        do {
            let data = try Data(contentsOf: URL(fileURLWithPath: args[2]))
            let program = try MarJSONCodec.decodeProgram(data)
            let env = MarBuiltins.makeEnv()
            for module in program.modules {
                try MarLoader.load(module: module, into: env)
            }
            guard let v = env.lookup(args[5]) else {
                FileHandle.standardError.write("value not found: \(args[5])\n".data(using: .utf8)!)
                exit(1)
            }
            let built = try MarBuiltins.buildServiceRequest(verb: args[3], pattern: args[4], req: v).get()
            print(built.url)
            print(built.body ?? "")
        } catch {
            FileHandle.standardError.write("error: \(error)\n".data(using: .utf8)!)
            exit(1)
        }
    }
    exit(0)
}

// The request the phone sends its own server, as URLSession is handed it:
// MarHTTP.appRequest, which Service.call, the Auth commands and sign-out all
// build theirs with. Prints the method, the Content-Type header and the body,
// one per line, for a method, a URL and an optional body. The server's write
// gate is what has to accept them.
if args.count >= 4, args[1] == "--app-request" {
    guard let url = URL(string: args[3]) else {
        FileHandle.standardError.write("error: --app-request: not a URL: \(args[3])\n".data(using: .utf8)!)
        exit(2)
    }
    let body = args.count >= 5 ? Data(args[4].utf8) : nil
    let req = MarHTTP.appRequest(method: args[2], url: url, body: body)
    print(req.httpMethod ?? "")
    print(req.value(forHTTPHeaderField: "Content-Type") ?? "")
    print(req.httpBody.map { String(decoding: $0, as: UTF8.self) } ?? "")
    exit(0)
}

// The sign-in key: `--sign-in-requests <url>` builds two sign-in requests, as
// Auth.requestCode and Auth.verifyCode build theirs, and prints the header
// the key goes in, then the key each request carries, one per line.
if args.count >= 3, args[1] == "--sign-in-requests" {
    guard let url = URL(string: args[2]) else {
        FileHandle.standardError.write("error: --sign-in-requests: not a URL: \(args[2])\n".data(using: .utf8)!)
        exit(2)
    }
    MainActor.assumeIsolated {
        print(MarHTTP.signInKeyHeader)
        for _ in 0..<2 {
            let req = MarHTTP.signInRequest(url: url, body: Data("{}".utf8))
            print(req.value(forHTTPHeaderField: MarHTTP.signInKeyHeader) ?? "")
        }
    }
    exit(0)
}

// Seventh mode: the wire round trip (parityfixture.WireCases). One process for
// the whole table, because it is a few hundred probes:
//
//   values     each named value, rendered by wireDump
//   requests   the URL and body the phone's Service.call writes for a
//              contract and a request value: buildServiceRequest, the function
//              both Service.call builtins call before handing the bytes to
//              URLSession unchanged
//   responses  a body the SERVER wrote, through makeServiceResult with the
//              shape the call site's Service.call carries, rendered by wireDump
//
// wireDump has to render exactly what wireparity.Dump renders in Go and `dump`
// renders in the browser test: it is the one thing the three sides share.
func wireDump(_ v: MarValue) -> String {
    func all(_ xs: [MarValue]) -> String { "[" + xs.map(wireDump).joined(separator: ",") + "]" }
    switch v {
    case .int(let n): return "I\(n)"
    case .decimal(let d): return "D" + DecMath.decString(d)
    case .string(let s): return "S[" + s.unicodeScalars.map { String($0.value) }.joined(separator: ",") + "]"
    case .bool(let b): return b ? "B1" : "B0"
    case .unit: return "U"
    case .char(let c): return "Ch\(c.value)"
    case .time(let ms): return "Tm\(ms)"
    case .date(let days): return "Dt\(days)"
    case .angle(let d): return "A\(d)"
    case .duration(let ms): return "Du\(ms)"
    case .list(let xs): return "L" + all(xs)
    case .tuple(let xs): return "Tu" + all(xs)
    case .record(let fs, _):
        return "R{" + fs.keys.sorted().map { "\($0)=" + wireDump(fs[$0]!) }.joined(separator: ",") + "}"
    case .ctor(let tag, let cargs): return "K" + tag + all(cargs.items)
    case .dict(let pairs):
        return "Di[" + pairs.map { "(" + wireDump($0.key) + ">" + wireDump($0.value) + ")" }.joined(separator: ",") + "]"
    case .set(let items): return "Se" + all(items)
    default: return "?"
    }
}

if args.count >= 4, args[1] == "--wire-batch" {
    MainActor.assumeIsolated {
        do {
            let program = try MarJSONCodec.decodeProgram(try Data(contentsOf: URL(fileURLWithPath: args[2])))
            let env = MarBuiltins.makeEnv()
            for module in program.modules { try MarLoader.load(module: module, into: env) }
            let plan = try JSONSerialization.jsonObject(with: try Data(contentsOf: URL(fileURLWithPath: args[3]))) as! [String: Any]
            func lookup(_ n: String) throws -> MarValue {
                guard let v = env.lookup("Main." + n) else {
                    throw MarRuntimeError.message("value not found: Main.\(n)")
                }
                return v
            }
            var values: [String: String] = [:]
            for n in plan["values"] as? [String] ?? [] {
                do { values[n] = wireDump(try lookup(n)) } catch { values[n] = "THREW \(error)" }
            }
            var requests: [String: Any] = [:]
            for r in plan["requests"] as? [[String: Any]] ?? [] {
                let name = r["name"] as! String
                do {
                    guard case .ctor("__Service", let sargs) = try lookup(r["service"] as! String),
                          sargs.count == 2, case .string(let verb) = sargs[0], case .string(let pattern) = sargs[1] else {
                        throw MarRuntimeError.message("not a service contract")
                    }
                    // The value Service.call is handed: the case's value,
                    // whole or as the `v` field of the request record.
                    let v = try lookup(r["value"] as! String)
                    let req: MarValue = (r["whole"] as? Bool ?? false) ? v : .record(fields: ["v": v], order: ["v"])
                    let built = try MarBuiltins.buildServiceRequest(verb: verb, pattern: pattern, req: req).get()
                    requests[name] = ["url": built.url, "method": verb, "body": built.body as Any? ?? NSNull()]
                } catch {
                    requests[name] = ["threw": "\(error)"]
                }
            }
            var responses: [String: String] = [:]
            for r in plan["responses"] as? [[String: Any]] ?? [] {
                let name = r["name"] as! String
                let shape = MarWireShape.decode(r["shape"])
                if shape == nil {
                    responses[name] = "NO SHAPE"
                    continue
                }
                let response = HTTPURLResponse(url: URL(string: "https://example.invalid/w")!,
                                               statusCode: 200, httpVersion: nil, headerFields: nil)
                let result = MarHTTP.makeServiceResult(data: Data((r["body"] as! String).utf8),
                                                       response: response, error: nil, responseShape: shape)
                responses[name] = wireDump(result)
            }
            let out = try JSONSerialization.data(withJSONObject: ["values": values, "requests": requests, "responses": responses],
                                                 options: [.sortedKeys])
            FileHandle.standardOutput.write(out)
            exit(0)
        } catch {
            FileHandle.standardError.write(Data("error: \(error)\n".utf8))
            exit(1)
        }
    }
}

// The page router's matcher (parityfixture.PathMatchCases): for each pattern
// and URL pair after the flag, print one line with the params the router
// reads, as `id=I5;name=S[a b]`, or `no match`. A pattern with a `{name:Type}`
// segment is a dynamic page, matched by MarPath.match; one without is a static
// page, matched by MarPath.namesStaticPage, as DecodedPage.matchURL does.
if args.count >= 4, args[1] == "--path-match" {
    MainActor.assumeIsolated {
        var i = 2
        while i + 1 < args.count {
            let pattern = MarPath.parse(args[i])
            let matched: MarValue? = args[i].contains("{")
                ? MarPath.match(args[i + 1], pattern: pattern)
                : (MarPath.namesStaticPage(args[i + 1], path: args[i]) ? .record(fields: [:], order: []) : nil)
            if case .record(let fields, let order)? = matched {
                let parts = order.map { name -> String in
                    switch fields[name] {
                    case .int(let n)?: return "\(name)=I\(n)"
                    case .string(let s)?: return "\(name)=S[\(s)]"
                    default: return "\(name)=?"
                    }
                }
                print(parts.joined(separator: ";"))
            } else {
                print("no match")
            }
            i += 2
        }
    }
    exit(0)
}

// The order in which a page's Cmds hand their messages back
// (parityfixture.CmdOrderCases). A page's update loop over the real builtins
// and dispatcher, as MarPageRuntime.dispatch runs it: update, keep the model,
// run the Cmd with the page as the issuer. For each message after the update
// function, start from the empty log, and once nothing more is delivered
// print the log the page holds, one line per message.
@MainActor var orderUpdate: MarValue = .unit
@MainActor var orderModel: MarValue = .string("")
@MainActor var orderDelivered = 0

@MainActor
func orderDispatch(_ msg: MarValue) {
    do {
        let result = try Eval.apply(try Eval.apply(orderUpdate, msg), orderModel)
        guard case .tuple(let xs) = result, xs.count == 2 else {
            throw MarRuntimeError.message("update did not return (model, Cmd)")
        }
        orderModel = xs[0]
        orderDelivered += 1
        if case .effect(let eff) = xs[1] {
            _ = try MarDispatcher.shared.issuing({ m in orderDispatch(m) }) { try eff.run() }
        }
    } catch {
        FileHandle.standardError.write(Data("error: \(error)\n".utf8))
        exit(1)
    }
}

if args.count >= 5, args[1] == "--update-order" {
    Task { @MainActor in
        do {
            let program = try MarJSONCodec.decodeProgram(try Data(contentsOf: URL(fileURLWithPath: args[2])))
            let env = MarBuiltins.makeEnv()
            for module in program.modules { try MarLoader.load(module: module, into: env) }
            guard let update = env.lookup(args[3]) else { throw MarRuntimeError.message("not bound: \(args[3])") }
            orderUpdate = update
            for name in args.dropFirst(4) {
                guard let msg = env.lookup(name) else { throw MarRuntimeError.message("not bound: \(name)") }
                orderModel = .string("")
                orderDispatch(msg)
                // Settled when several turns of the main actor go by with
                // nothing delivered.
                var quiet = 0
                while quiet < 5 {
                    let before = orderDelivered
                    try await Task.sleep(nanoseconds: 10_000_000)
                    quiet = orderDelivered == before ? quiet + 1 : 0
                }
                if case .string(let log) = orderModel { print(log) } else { print("\(orderModel)") }
            }
            exit(0)
        } catch {
            FileHandle.standardError.write(Data("error: \(error)\n".utf8))
            exit(1)
        }
    }
    dispatchMain()
}

// The rule for whom the phone gives its session: for a server URL and each
// URL after it, print "url true" when MarHTTP.isServerOrigin says the URL is
// the server's, "url false" otherwise.
if args.count >= 3, args[1] == "--server-origin" {
    guard let server = URL(string: args[2]) else { exit(2) }
    for u in args.dropFirst(3) {
        let same = URL(string: u).map { MarHTTP.isServerOrigin($0, server: server) } ?? false
        print("\(u) \(same)")
    }
    exit(0)
}

// The stores' session (MarStoreSession): each argument is one piece of news,
// "change:KEY", "change:nobody", "answer:KEY" or "answer:nobody"; prints
// "restart" or "keep" for each, in order.
if args.count >= 2, args[1] == "--store-session" {
    var session = MarStoreSession()
    var out: [String] = []
    for news in args.dropFirst(2) {
        let parts = news.split(separator: ":", maxSplits: 1).map(String.init)
        let who: String? = parts.count > 1 && parts[1] != "nobody" ? parts[1] : nil
        out.append(session.follow(who, answer: parts[0] == "answer") ? "restart" : "keep")
    }
    print(out.joined(separator: " "))
    exit(0)
}

// Eighth mode: the network, for real. The program's Cmds run through the real
// builtins and URLSession against servers the test started, with
// MarDispatcher's baseURL set to the app's server, so what reaches each server
// (the Authorization header, a cookie, the path) is what a phone sends. The
// steps run in order:
//
//   Main.name   run that Cmd; print "Main.name: s", where s is the String the
//               Msg it delivers carries
//   whoami      ask /_auth/whoami as the gate does (MarHTTP.fetchAuthMe);
//               print "whoami: Just", "whoami: Nothing" or "whoami: failed"
//   drop-token  delete the Keychain token, which is what sign-out does on the
//               phone whatever happens to its POST
//   old-cookie  put a mar_session cookie for the app's server in the shared
//               jar, as a version of the app that kept cookies left it
//   jar         print "jar: " and the names of the cookies in the shared jar
//   logout      MarHTTP.fireLogout, the network half of Auth.logout (the rest
//               of it is the app's), then wait until its POST is answered
//   forget      MarHTTP.forgetSessionCookies, as at launch
//   session     print "session: " and what the core told the stores about
//               the session since the last `session` (MarSharedRegistry in
//               HostStubs.swift)
//
// Run with HOME and CFFIXED_USER_HOME pointed at a scratch folder: the shared
// jar of a command-line process is a file under the home folder.
@MainActor var netReplies: [MarValue] = []

@MainActor
func netWait(_ done: @MainActor () -> Bool) async {
    let deadline = Date().addingTimeInterval(15)
    while !done() && Date() < deadline {
        try? await Task.sleep(nanoseconds: 10_000_000)
    }
}

if args.count >= 4, args[1] == "--net" {
    Task { @MainActor in
        do {
            let program = try MarJSONCodec.decodeProgram(try Data(contentsOf: URL(fileURLWithPath: args[2])))
            let env = MarBuiltins.makeEnv()
            for module in program.modules { try MarLoader.load(module: module, into: env) }
            guard let server = URL(string: args[3]) else { throw MarRuntimeError.message("bad server URL") }
            MarDispatcher.shared.baseURL = server
            for step in args.dropFirst(4) {
                switch step {
                case "whoami":
                    let me = await MarHTTP.fetchAuthMe()
                    if case .ctor(let tag, _) = me { print("whoami: \(tag)") } else { print("whoami: failed") }
                case "drop-token":
                    MarHTTP.clearStoredToken()
                case "old-cookie":
                    let cookie = HTTPCookie(properties: [
                        .name: "mar_session", .value: "OLD-COOKIE-TOKEN", .path: "/",
                        .domain: server.host ?? "", .expires: Date().addingTimeInterval(86_400),
                    ])!
                    HTTPCookieStorage.shared.setCookie(cookie)
                case "jar":
                    print("jar: " + (HTTPCookieStorage.shared.cookies ?? []).map(\.name).sorted().joined(separator: ","))
                case "logout":
                    MarHTTP.fireLogout()
                    // Auth.logout does not await its POST; the driver waits
                    // for it to finish, so the server has seen it.
                    let deadline = Date().addingTimeInterval(15)
                    while await !MarHTTP.session.allTasks.isEmpty && Date() < deadline {
                        try await Task.sleep(nanoseconds: 10_000_000)
                    }
                case "forget":
                    MarHTTP.forgetSessionCookies()
                case "session":
                    print("session: " + MarSharedRegistry.sessionNews.joined(separator: ", "))
                    MarSharedRegistry.sessionNews = []
                default:
                    guard case .effect(let eff) = env.lookup(step) else {
                        throw MarRuntimeError.message("not a Cmd: \(step)")
                    }
                    netReplies = []
                    _ = try MarDispatcher.shared.issuing({ msg in netReplies.append(msg) }) { try eff.run() }
                    await netWait { !netReplies.isEmpty }
                    guard let msg = netReplies.first else {
                        print("\(step): (nothing delivered)")
                        continue
                    }
                    if case .ctor(_, let cargs) = msg, cargs.count == 1, case .string(let said) = cargs[0] {
                        print("\(step): \(said)")
                    } else {
                        print("\(step): \(msg)")
                    }
                }
            }
            exit(0)
        } catch {
            FileHandle.standardError.write(Data("error: \(error)\n".utf8))
            exit(1)
        }
    }
    dispatchMain()
}

guard args.count >= 3 else {
    FileHandle.standardError.write("usage: driver <program.json> <Module.value>\n".data(using: .utf8)!)
    exit(2)
}
// The interpreter is @MainActor now, and top-level code is not. This driver
// is single-threaded by construction, so assumeIsolated states that rather
// than hopping through an await the rest of the file would have to follow.
MainActor.assumeIsolated {
do {
    let data = try Data(contentsOf: URL(fileURLWithPath: args[1]))
    let program = try MarJSONCodec.decodeProgram(data)
    let env = MarBuiltins.makeEnv()
    for module in program.modules {
        try MarLoader.load(module: module, into: env)
    }
    guard let v = env.lookup(args[2]) else {
        FileHandle.standardError.write("value not found: \(args[2])\n".data(using: .utf8)!)
        exit(1)
    }
    switch v {
    case .string(let x): print(x)
    case .int(let x): print(x)
    case .bool(let x): print(x)
    default: print(String(describing: v))
    }
} catch {
    // The sentence a person would read, so a test can compare a RAISED error
    // with the other runtimes' (parityfixture.DecimalBoundCases does).
    let text = (error as? LocalizedError)?.errorDescription ?? "\(error)"
    FileHandle.standardError.write("error: \(text)\n".data(using: .utf8)!)
    exit(1)
}
}
