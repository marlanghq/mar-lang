// Path-pattern parser + matcher + URL builder. Mirrors the JS
// runtime's IIFE-level helpers so the same `Path r` value behaves
// identically across the three runtimes.
//
// At runtime a `Path r` is just a String: the typechecker enforces
// the surface contract, and this helper lazily parses on demand
// (cached so repeat calls in a list render don't re-walk the same
// pattern N times).

import Foundation

enum MarPathSegment {
    case literal(String)
    case param(name: String, type: String)  // type ∈ { "String", "Int" }
}

struct MarPathPattern {
    let source: String
    let segments: [MarPathSegment]
}

enum MarPathError: Error, LocalizedError {
    case bareColon(path: String, name: String)
    case missingType(path: String, name: String)
    case unknownType(path: String, name: String, type: String)
    case duplicateParam(path: String, name: String)
    case malformed(path: String, segment: String)

    var errorDescription: String? {
        switch self {
        case .bareColon(let p, let n):
            return "path \"\(p)\": bare \":\(n)\" not supported. Use \"{\(n):Type}\"."
        case .missingType(let p, let n):
            return "path \"\(p)\": param \"{\(n)}\" requires a type, e.g. \"{\(n):String}\" or \"{\(n):Int}\"."
        case .unknownType(let p, let n, let t):
            return "path \"\(p)\": unknown type \"\(t)\" for param \"\(n)\". Allowed: String, Int."
        case .duplicateParam(let p, let n):
            return "path \"\(p)\": duplicate param \"\(n)\"."
        case .malformed(let p, let s):
            return "path \"\(p)\": malformed segment \"\(s)\" (use \"{name:Type}\")."
        }
    }
}

/// @MainActor for the same reason as MarSharedRegistry: the cache and the enum
/// table are global mutable state, they are only ever touched while a page is
/// being built or a link resolved, and Swift 6 turns "only ever" from a claim
/// into a rule.
@MainActor
enum MarPath {
    /// Cache parsed patterns by source string. Bounded only by the
    /// number of distinct Path values in the app: typically dozens.
    private static var cache: [String: MarPathPattern] = [:]

    /// Custom-enum registry. Populated by MarLoader on every
    /// CustomTypeDecl whose ctors are all zero-arg. Path patterns
    /// look up these names to decode `{role:Role}` segments.
    /// Mirrors internal/runtime/path.go's EnumTypes.
    private static var enumTypes: [String: [String]] = [:]

    /// Register a custom enum type for use in `{name:Type}` segments.
    /// Idempotent: re-registration overwrites (so hot reload picks
    /// up renames cleanly).
    #if DEBUG
    /// The ctor names registered for a path-enum type. Read by the route
    /// smoke so it can fill a `{role:Role}` segment with a value the matcher
    /// will actually accept.
    static func enumCtors(_ typeName: String) -> [String]? { enumTypes[typeName] }
    #endif

    static func registerEnumType(_ typeName: String, ctorNames: [String]) {
        enumTypes[typeName] = ctorNames
    }

    static func parse(_ source: String) -> MarPathPattern {
        if let hit = cache[source] { return hit }
        // tryParse always succeeds for inputs that passed the
        // typechecker; if a runtime-built path string slips through
        // malformed, we fall back to a single-literal-segment pattern
        // that just won't match anything (matchURL returns nil).
        let parsed = (try? tryParse(source)) ?? MarPathPattern(source: source, segments: [.literal(source)])
        cache[source] = parsed
        return parsed
    }

    static func tryParse(_ source: String) throws -> MarPathPattern {
        let parts = segments(source, omittingEmpty: true)
        var segs: [MarPathSegment] = []
        var seen = Set<String>()
        for part in parts {
            if part.hasPrefix(":") {
                throw MarPathError.bareColon(path: source, name: String(part.dropFirst()))
            }
            if part.hasPrefix("{") && part.hasSuffix("}") {
                let inner = String(part.dropFirst().dropLast())
                guard let colonIdx = inner.firstIndex(of: ":") else {
                    throw MarPathError.missingType(path: source, name: inner)
                }
                let name = inner[..<colonIdx].trimmingCharacters(in: .whitespaces)
                let type = inner[inner.index(after: colonIdx)...].trimmingCharacters(in: .whitespaces)
                if type != "String" && type != "Int" && enumTypes[type] == nil {
                    throw MarPathError.unknownType(path: source, name: name, type: type)
                }
                if seen.contains(name) {
                    throw MarPathError.duplicateParam(path: source, name: name)
                }
                seen.insert(name)
                segs.append(.param(name: name, type: type))
                continue
            }
            if part.contains("{") || part.contains("}") {
                throw MarPathError.malformed(path: source, segment: part)
            }
            segs.append(.literal(part))
        }
        return MarPathPattern(source: source, segments: segs)
    }

    /// The segments of a path, cut at every "/" scalar, as the server cuts
    /// its bytes and the browser its UTF-16 units. Splitting the String
    /// itself would cut at Characters, and a "/" followed by a combining
    /// mark is one Character, so that slash would stay inside a segment.
    static func segments(_ path: String, omittingEmpty: Bool) -> [String] {
        path.unicodeScalars
            .split(separator: "/", omittingEmptySubsequences: omittingEmpty)
            .map { String(Substring($0)) }
    }

    /// The text of one URL segment: percent-decoded, or as it came when it
    /// does not decode to UTF-8. A literal in a route is compared with this,
    /// and a param is read from it, so `/café` and `/caf%C3%A9` are one URL.
    /// The browser (segmentText in runtime.js) and the server
    /// (unescapeSegment) read a segment by the same rule.
    static func segmentText(_ raw: String) -> String {
        raw.removingPercentEncoding ?? raw
    }

    /// Two texts are one when their bytes are, as on the server and in the
    /// browser. Swift's `==` on String also equates canonically equivalent
    /// text (a precomposed "é" and "e" with a combining accent), which the
    /// other two runtimes keep apart.
    private static func sameText(_ a: String, _ b: String) -> Bool {
        a.utf8.elementsEqual(b.utf8)
    }

    /// Whether `url` names the static page at `path`: the page's path equals
    /// the URL with each segment read by segmentText. Only segments are
    /// decoded, and the slashes between them stay where they are: a segment
    /// that decodes to a slash ("a%2Fb") is one segment, so no static path
    /// equals that URL, and "/notes/" is not "/notes". Mirrors staticPageAt
    /// in runtime.js.
    static func namesStaticPage(_ url: String, path: String) -> Bool {
        var parts: [String] = []
        for raw in segments(url, omittingEmpty: false) {
            let text = segmentText(raw)
            if text.unicodeScalars.contains("/") { return false }
            parts.append(text)
        }
        return sameText(parts.joined(separator: "/"), path)
    }

    /// Match a URL path against a parsed pattern. Returns the typed
    /// params record on success, nil on miss (count mismatch, literal
    /// mismatch, or type-decode failure). A literal is compared with the
    /// decoded segment (segmentText).
    static func match(_ urlPath: String, pattern: MarPathPattern) -> MarValue? {
        let urlSegs = segments(urlPath, omittingEmpty: true)
        guard urlSegs.count == pattern.segments.count else { return nil }
        var fields: [String: MarValue] = [:]
        var order: [String] = []
        for (seg, raw) in zip(pattern.segments, urlSegs) {
            switch seg {
            case .literal(let lit):
                if !sameText(lit, segmentText(raw)) { return nil }
            case .param(let name, let type):
                guard let v = decode(raw, type: type) else { return nil }
                fields[name] = v
                order.append(name)
            }
        }
        return .record(fields: fields, order: order)
    }

    /// Build a URL string from a parsed pattern + a params record.
    /// Used by linkTo / Nav.pushTo / Nav.replaceTo. Throws on
    /// missing or wrong-type fields so user code surfaces the
    /// problem at the call site instead of producing a silently
    /// malformed URL.
    static func build(_ pattern: MarPathPattern, params: MarValue) throws -> String {
        guard case .record(let fs, _) = params else {
            throw MarRuntimeError.typeMismatch(expected: "record", got: "non-record")
        }
        var out = ""
        for seg in pattern.segments {
            out += "/"
            switch seg {
            case .literal(let lit):
                out += lit
            case .param(let name, let type):
                guard let v = fs[name] else {
                    throw MarRuntimeError.message("linkTo \(pattern.source): missing param \"\(name)\"")
                }
                out += try encode(v, type: type, paramName: name, pathSource: pattern.source)
            }
        }
        return out.isEmpty ? "/" : out
    }

    // MARK: - Per-type codec

    private static func decode(_ raw: String, type: String) -> MarValue? {
        let decoded = segmentText(raw)
        switch type {
        case "String":
            return .string(decoded)
        case "Int":
            // Int(_:) reads an optional sign and ASCII digits and nothing
            // else (no spaces, no `_`): the text Elm's Url.Parser.int reads,
            // and what the server (strconv.ParseInt) and the browser
            // (`/^[+-]?\d+$/`) accept, so `/notes/05` and `/notes/+5` land on
            // the same route on all three.
            // 53 bits, the range a Mar Int has (ADR 0021). Swift's Int is
            // 64 bits and parsed the whole of it, so the phone bound a
            // value the browser cannot hold (it rounds) and the server
            // returned it intact. One URL anyone can type, three answers.
            guard let n = Int(decoded), MarInt.inRange(n) else { return nil }
            return .int(n)
        default:
            // Custom enum: case-insensitive match against the
            // registered ctors. URLs are typically lowercased
            // (`/users/admin`), ctors are PascalCase (`Admin`).
            if let ctors = enumTypes[type] {
                let want = decoded.lowercased()
                for c in ctors where c.lowercased() == want {
                    return .ctor(tag: c, args: [])
                }
            }
            return nil
        }
    }

    /// encodePathComponent percent-encodes one path SEGMENT, keeping only
    /// the unreserved set of RFC 3986 (`A-Za-z0-9-._~`).
    ///
    /// Spelled out rather than borrowed from the platform: `.urlPathAllowed`
    /// leaves a SLASH alone — true of a path, false of a segment — while
    /// JavaScript's encodeURIComponent leaves `! \' ( ) * ~` and Go left
    /// everything. The three runtimes have to build the same URL from the
    /// same value. Pinned by the corpus.
    static func encodePathComponent(_ s: String) -> String {
        let hex = Array("0123456789ABCDEF")
        var out = ""
        for byte in Array(s.utf8) {
            let c = Character(UnicodeScalar(byte))
            if c.isLetter && c.isASCII || c.isNumber && c.isASCII
                || c == "-" || c == "." || c == "_" || c == "~" {
                out.append(c)
                continue
            }
            out.append("%")
            out.append(hex[Int(byte >> 4)])
            out.append(hex[Int(byte & 0x0F)])
        }
        return out
    }

    private static func encode(_ v: MarValue, type: String, paramName: String, pathSource: String) throws -> String {
        switch type {
        case "String":
            guard case .string(let s) = v else {
                throw MarRuntimeError.message("linkTo \(pathSource): param \"\(paramName)\": expected String")
            }
            return encodePathComponent(s)
        case "Int":
            guard case .int(let n) = v else {
                throw MarRuntimeError.message("linkTo \(pathSource): param \"\(paramName)\": expected Int")
            }
            return String(n)
        default:
            if let ctors = enumTypes[type] {
                guard case .ctor(let tag, _) = v else {
                    throw MarRuntimeError.message("linkTo \(pathSource): param \"\(paramName)\": expected \(type)")
                }
                // Defensive: confirm the ctor is a member of this
                // enum. The typechecker already enforces this; the
                // runtime check protects against handwritten VCtors.
                guard ctors.contains(tag) else {
                    throw MarRuntimeError.message("linkTo \(pathSource): ctor \"\(tag)\" is not a member of \(type)")
                }
                return tag.lowercased()
            }
            throw MarRuntimeError.message("linkTo \(pathSource): unknown type \"\(type)\"")
        }
    }
}
