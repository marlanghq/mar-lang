package runtime

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// PathSegment is one piece of a parsed URL pattern. Either a literal
// segment (`PathLit{"notes"}`) that must match the URL byte-for-byte,
// or a typed parameter (`PathParam{"id", "Int"}`) that captures a
// URL segment and decodes it.
type PathSegment struct {
	IsParam bool
	Lit     string // when !IsParam
	Name    string // when IsParam
	Type    string // when IsParam: "String", "Int", see ValidPathTypes
}

// ValidPathTypes is the closed set of BUILT-IN types accepted in
// `{name:Type}` segments. Custom enum types (zero-arg ctors) are
// also accepted but resolve through the EnumTypes registry, not
// this map.
var ValidPathTypes = map[string]bool{
	"String": true,
	"Int":    true,
}

// EnumTypes is the runtime registry for custom enum types used in
// path patterns. Maps "Role" -> ["Member", "Admin"] so the matcher
// can decode `/users/admin` into VCtor("Admin"), and BuildURL can
// emit `/users/admin` from VCtor("Admin").
//
// Populated by the project loader (project.loadIntoEnv), and by
// the test-only LoadModule path, when a CustomTypeDecl with all
// zero-arg ctors is encountered. Lookups are case-sensitive on the
// type name
// (matches Mar's PascalCase convention) but URL ↔ ctor mapping
// uses lowercased ctor names so URLs read idiomatically.
//
// Concurrency: writes happen during module load (single-threaded);
// reads happen during request handling (potentially concurrent).
// The map is read-only after load, so no locking, but if hot-reload
// ever swaps modules at runtime we'd need to wrap with a sync.RWMutex.
var EnumTypes = map[string][]string{}

// RegisterEnumType records a custom type's ctors so path patterns
// can reference it. Only zero-arg ctors are registered: types with
// payload aren't valid in paths and the typechecker already rejects
// them, so this is a defensive filter.
func RegisterEnumType(typeName string, ctorNames []string, ctorArities map[string]int) {
	for _, n := range ctorNames {
		if ctorArities[n] != 0 {
			return // not a path-eligible enum type
		}
	}
	EnumTypes[typeName] = ctorNames
}

// ResetEnumTypes clears the registry. Called by the dev-server's
// compile() on every hot reload: without this, types renamed or
// removed between reloads keep ghost entries in the map. Companion
// to ResetRegisteredEntities + ResetMigrationCache.
func ResetEnumTypes() {
	EnumTypes = map[string][]string{}
}

// VPath is a parsed URL pattern with typed params. Carries both the
// raw source (for diagnostics) and the segment list (for matching +
// link-building). It is host-side only: a program holds a Path as the
// String it was written as, and ParsePathPattern turns that String into
// a VPath where a route is matched or a link is built. It is not a Value.
type VPath struct {
	Source   string        // the original "/notes/{id:Int}" string, for display
	Segments []PathSegment // parsed by ParsePathPattern
}

// ParsePathPattern splits a URL pattern into segments and validates
// `{name:Type}` syntax. Errors out on:
//   - bare ":id" (the old syntax, must be `{id:Type}` now)
//   - unclosed braces
//   - missing type (`{id}`: type is mandatory)
//   - unknown type (must be in ValidPathTypes)
//   - duplicate param names within the same path
//
// Empty segments from leading/trailing slashes are dropped, so "/" parses
// to zero segments and "/notes/" matches "/notes" (trailing slash is not
// significant).
func ParsePathPattern(src string) (VPath, error) {
	parts := strings.Split(src, "/")
	segs := make([]PathSegment, 0, len(parts))
	seen := map[string]bool{}
	for _, p := range parts {
		if p == "" {
			continue
		}
		if strings.HasPrefix(p, ":") {
			// Old syntax: error with a helpful message pointing at
			// the new one. The runtime won't accept this, so we
			// surface it loudly rather than silently treating it
			// as a literal segment.
			return VPath{}, fmt.Errorf("path %q: bare `:%s` is not supported. Use `{%s:Type}` (e.g. `{%s:String}` or `{%s:Int}`)",
				src, p[1:], p[1:], p[1:], p[1:])
		}
		if strings.HasPrefix(p, "{") && strings.HasSuffix(p, "}") {
			inner := p[1 : len(p)-1]
			colon := strings.IndexByte(inner, ':')
			if colon < 0 {
				return VPath{}, fmt.Errorf("path %q: param `{%s}` requires a type. Use `{%s:String}` or `{%s:Int}`",
					src, inner, inner, inner)
			}
			name := strings.TrimSpace(inner[:colon])
			ty := strings.TrimSpace(inner[colon+1:])
			if name == "" {
				return VPath{}, fmt.Errorf("path %q: empty param name in `{%s}`", src, inner)
			}
			// Accept built-ins outright; everything else has to be
			// a registered enum type. We can't validate enum types
			// at parse time on cold paths (the registry might be
			// empty during early bootstrap), so the decoder/encoder
			// re-check at use time. A truly unknown type produces
			// a runtime decode failure (matcher returns nil): the
			// typechecker should have caught it earlier anyway.
			if !ValidPathTypes[ty] {
				if _, isEnum := EnumTypes[ty]; !isEnum {
					return VPath{}, fmt.Errorf("path %q: unknown type `%s` for param `%s`. Allowed: String, Int, or a registered zero-arg enum type",
						src, ty, name)
				}
			}
			if seen[name] {
				return VPath{}, fmt.Errorf("path %q: duplicate param `%s`", src, name)
			}
			seen[name] = true
			segs = append(segs, PathSegment{IsParam: true, Name: name, Type: ty})
			continue
		}
		if strings.ContainsAny(p, "{}") {
			return VPath{}, fmt.Errorf("path %q: malformed segment `%s` (use `{name:Type}`)", src, p)
		}
		segs = append(segs, PathSegment{Lit: p})
	}
	return VPath{Source: src, Segments: segs}, nil
}

// MatchURL tries to align `urlPath` against the path pattern. `urlPath` is
// the path as it travels, still percent-encoded: it is split on `/` first and
// each segment is decoded after, so a String value holding a `/` (sent as
// `%2F` by linkTo and Service.call) stays one segment, as both clients read
// it. On success returns a VRecord with one field per param (typed via the
// per-param decoder). On failure returns nil, and a typed segment that does
// not decode (`my-open` against `{id:Int}`) is a failure like a literal that
// differs: the caller moves on to the next route.
func (p VPath) MatchURL(urlPath string) Value {
	rec, ok := p.match(urlPath, true)
	if !ok {
		return nil
	}
	return rec
}

// match is MatchURL's one loop. With keep false it decodes every param the
// same way and only skips building the record, for a caller that asks
// whether a route takes a URL and not what it reads from it. It walks the
// URL in place rather than splitting it, because the dispatcher asks this of
// every route on every request. Empty segments are skipped, as the pattern
// parser skips them, so "/notes/" and "/notes" match the same pattern.
func (p VPath) match(urlPath string, keep bool) (VRecord, bool) {
	var rec VRecord
	if keep {
		rec = VRecord{Fields: map[string]Value{}, Order: make([]string, 0, len(p.Segments))}
	}
	n := 0
	rest := urlPath
	for {
		for rest != "" && rest[0] == '/' {
			rest = rest[1:]
		}
		if rest == "" {
			break
		}
		raw := rest
		if end := strings.IndexByte(rest, '/'); end >= 0 {
			raw, rest = rest[:end], rest[end:]
		} else {
			rest = ""
		}
		if n == len(p.Segments) {
			return VRecord{}, false
		}
		seg := p.Segments[n]
		n++
		part := unescapeSegment(raw)
		if !seg.IsParam {
			if seg.Lit != part {
				return VRecord{}, false
			}
			continue
		}
		decoded, ok := decodePathSegment(part, seg.Type)
		if !ok {
			return VRecord{}, false
		}
		if keep {
			rec.Fields[seg.Name] = decoded
			rec.Order = append(rec.Order, seg.Name)
		}
	}
	if n != len(p.Segments) {
		return VRecord{}, false
	}
	return rec, true
}

// unescapeSegment percent-decodes one path segment. A segment that does not
// decode, or decodes to bytes that are not UTF-8, is kept as it came, which
// is what the browser (`decodeURIComponent` in a try) and the phone
// (`removingPercentEncoding ?? raw`) do with it.
func unescapeSegment(raw string) string {
	if !strings.Contains(raw, "%") {
		return raw
	}
	s, err := url.PathUnescape(raw)
	if err != nil || !utf8.ValidString(s) {
		return raw
	}
	return s
}

// parsedPaths caches ParsePathPattern by source for MatchPath. A service
// route is matched against every request, and its pattern never changes.
// Only patterns that parsed are kept: a parse can fail on an enum type that
// is not registered yet, and the next attempt has to see the registry as it
// is then. A cached pattern still reads EnumTypes when it decodes, so a
// reload that drops an enum makes its segments stop matching.
var parsedPaths sync.Map // string -> VPath

// MatchPath reports whether `urlPath`, still percent-encoded, is a URL the
// pattern names: same number of segments, every literal equal, every typed
// param decoded by its type. It is the one test that decides which service a
// request goes to, and it runs MatchURL's own loop, which the service then
// reads its params with, so a route that is chosen can always read them. A
// pattern that does not parse matches nothing.
func MatchPath(pattern, urlPath string) bool {
	cached, ok := parsedPaths.Load(pattern)
	if !ok {
		p, err := ParsePathPattern(pattern)
		if err != nil {
			return false
		}
		parsedPaths.Store(pattern, p)
		cached = p
	}
	_, ok = cached.(VPath).match(urlPath, false)
	return ok
}

// PathSegmentAccepts reports whether a `{name:Type}` segment of type `ty`
// matches the URL segment `text` (already decoded). The route table check
// asks it whether a param swallows a literal, so the answer comes from the
// decoder the router itself uses.
func PathSegmentAccepts(ty, text string) bool {
	_, ok := decodePathSegment(text, ty)
	return ok
}

// BuildURL renders a Path back to a URL string using the values from
// `params`. Any missing or wrong-type field surfaces as an error so
// link-builder bugs are loud rather than producing malformed URLs.
func (p VPath) BuildURL(params VRecord) (string, error) {
	var b strings.Builder
	for _, seg := range p.Segments {
		b.WriteByte('/')
		if !seg.IsParam {
			b.WriteString(seg.Lit)
			continue
		}
		v, ok := params.Fields[seg.Name]
		if !ok {
			return "", fmt.Errorf("linkTo %s: missing param `%s`", p.Source, seg.Name)
		}
		s, err := encodePathSegment(v, seg.Type)
		if err != nil {
			return "", fmt.Errorf("linkTo %s: param `%s`: %w", p.Source, seg.Name, err)
		}
		b.WriteString(s)
	}
	if b.Len() == 0 {
		return "/", nil
	}
	return b.String(), nil
}

// decodePathSegment runs the type-specific decoder. Failure means the
// URL doesn't match this pattern: the matcher tries the next one.
func decodePathSegment(raw, ty string) (Value, bool) {
	switch ty {
	case "String":
		// Caller is responsible for percent-decoding; the matchers
		// above hand us pre-decoded segments.
		return VString{V: raw}, true
	case "Int":
		// Base 10 reads an optional `+` or `-` and then ASCII digits, and
		// nothing else: the text Elm's `Url.Parser.int` accepts. The
		// browser (decodePathSegment in runtime.js) and the phone
		// (MarPath.decode) accept the same text, so one URL lands on one
		// route everywhere.
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return nil, false
		}
		// 64 bits parsed, 53 bits admitted. `inIntRange` is the single
		// predicate for "is this a Mar Int" (ADR 0021), and this door
		// skipped it: measured, `/api/item/9007199254740993` answered 200
		// with the value intact on the server — a number the browser
		// cannot hold, which reads it back as 9007199254740992. A URL
		// anyone can type, and the two runtimes disagree about what it
		// says.
		//
		// Returning false makes the segment not match, so the route falls
		// through like any other unmatched path rather than admitting a
		// value Mar has no way to represent.
		if !inIntRange(n) {
			return nil, false
		}
		return VInt{V: n}, true
	}
	// Custom enum type: lookup ctor by lowercased name. The URL
	// segment is canonical-lowercase ("admin", "member"); the
	// matched ctor is whatever the user declared (typically
	// PascalCase: "Admin", "Member").
	if ctors, ok := EnumTypes[ty]; ok {
		for _, c := range ctors {
			if strings.EqualFold(c, raw) {
				return VCtor{Tag: c}, true
			}
		}
	}
	return nil, false
}

// encodePathSegment is the reverse: it stringifies a typed param for
// linkTo / Nav.pushTo. Type mismatches (passing a String where Int is
// expected, etc.) surface as user-facing errors.
// encodePathComponent percent-encodes one path SEGMENT, keeping only the
// unreserved set of RFC 3986 (`A-Za-z0-9-._~`).
//
// The rule is written out rather than borrowed from the host, because each
// host had a different one and the three runtimes have to build the same URL
// from the same value. Measured, on `linkTo` with `{slug:String}`:
//
//	value   Go            JS                    Swift
//	"a b"   /item/a b     /item/a%20b           /item/a%20b
//	"a/b"   /item/a/b     /item/a%2Fb           /item/a/b
//	"a?b"   /item/a?b     /item/a%3Fb           /item/a%3Fb
//
// The server did no encoding at all, so a slug with a slash became TWO
// segments and stopped matching its own pattern, and one with a `?` became a
// query string. Swift kept the slash, because `.urlPathAllowed` allows it in
// a path — true of a path, false of a segment. Go's own `url.PathEscape`
// would still have differed from `encodeURIComponent` on `& ' ( )`, which is
// why the set is spelled here instead.
func encodePathComponent(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
			c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0x0F])
	}
	return b.String()
}

func encodePathSegment(v Value, ty string) (string, error) {
	switch ty {
	case "String":
		s, ok := v.(VString)
		if !ok {
			return "", fmt.Errorf("expected String, got %T", v)
		}
		return encodePathComponent(s.V), nil
	case "Int":
		n, ok := v.(VInt)
		if !ok {
			return "", fmt.Errorf("expected Int, got %T", v)
		}
		return strconv.FormatInt(n.V, 10), nil
	}
	if ctors, ok := EnumTypes[ty]; ok {
		c, isCtor := v.(VCtor)
		if !isCtor {
			return "", fmt.Errorf("expected %s, got %T", ty, v)
		}
		// Defensive: ensure the ctor we got is actually a member
		// of this enum (typechecker should already guarantee this,
		// but a stray runtime construction would otherwise produce
		// a URL with arbitrary ctor names).
		for _, cn := range ctors {
			if cn == c.Tag {
				return strings.ToLower(c.Tag), nil
			}
		}
		return "", fmt.Errorf("ctor %q is not a member of %s", c.Tag, ty)
	}
	return "", fmt.Errorf("unknown path-param type %q", ty)
}

// buildPathURL is the shared back-end for linkTo / Nav.pushTo /
// Nav.replaceTo. Takes the typed Path (a VString at runtime: the
// typechecker enforces the Path-shaped surface contract) and the
// params record, and returns the rendered URL.
//
// `caller` is just a label for error messages so users see whether
// the failure came from a `linkTo` or `Nav.pushTo` site.
func buildPathURL(pathV Value, paramsV Value, caller string) (string, error) {
	src, ok := pathV.(VString)
	if !ok {
		return "", fmt.Errorf("%s: expected Path (got %T)", caller, pathV)
	}
	parsed, err := ParsePathPattern(src.V)
	if err != nil {
		return "", fmt.Errorf("%s: %w", caller, err)
	}
	params, ok := paramsV.(VRecord)
	if !ok {
		return "", fmt.Errorf("%s: expected record of params (got %T)", caller, paramsV)
	}
	return parsed.BuildURL(params)
}
