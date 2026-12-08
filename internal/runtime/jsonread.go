package runtime

import (
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// readJSON reads JSON text into the tree encoding/json builds for an `any`
// with UseNumber (map[string]any, []any, json.Number, string, bool, nil),
// which convertJSON then turns into Mar values.
//
// Given the declared shape of what it reads, it does not build what the
// shape does not declare. A member of a closed record that the record does
// not name, or of an object where the shape is not a record, is read only to
// check that it is JSON: its value is never built, and the key stays with a
// nil value, so the object has the same keys it arrived with. The tag
// members convertJSON reads (wireTagKeys) are always built. A request
// carries whatever its sender chose, and members nobody declared, built in
// full and then dropped by the check, would cost their size many times over:
// 1 MiB of small objects under an undeclared key takes 100 MB that way.
//
// With a nil shape it skips nothing. JSON.decode reads that way, as the
// browser and the phone do, so the three agree on what a document decodes
// to; skipping is for service requests, which only the server reads.
//
// Unlike encoding/json's Decoder, text after the value is refused, as
// JSON.parse and JSONSerialization refuse it.
func readJSON(text string, shape *WireShape) (any, error) {
	r := &jsonReader{s: text}
	r.space()
	v, err := r.value(shape, map[string]WireShape{}, false)
	if err != nil {
		return nil, err
	}
	r.space()
	if r.i != len(r.s) {
		return nil, errNotJSON
	}
	return v, nil
}

// maxJSONDepth is encoding/json's nesting limit, kept so the same documents
// are refused.
const maxJSONDepth = 10000

// wireTagKeys are the members convertJSON reads as a tagged value. An object
// keeps them whatever its shape says, so a tagged value decodes as it did.
var wireTagKeys = map[string]bool{
	"__dec": true, "__ctor": true, "__args": true, "__dict": true, "__set": true,
	"__char": true, "__angle": true, "__duration": true, "__time": true, "__date": true,
}

type jsonReader struct {
	s     string
	i     int
	depth int
}

func (r *jsonReader) space() {
	for r.i < len(r.s) {
		switch r.s[r.i] {
		case ' ', '\t', '\n', '\r':
			r.i++
		default:
			return
		}
	}
}

// resolveShape is the shape a value is read against: a Ref is followed to
// the type it re-enters, and a named Ctor is remembered for the Refs below
// it, as checkWireIn does. nil means "read everything".
func resolveShape(s *WireShape, seen map[string]WireShape) (*WireShape, map[string]WireShape) {
	if s == nil {
		return nil, seen
	}
	switch s.Kind {
	case WireAny:
		return nil, seen
	case WireRef:
		target, ok := seen[s.Name]
		if !ok {
			return nil, seen
		}
		s = &target
	}
	if s.Kind == WireCtor && s.Name != "" {
		next := make(map[string]WireShape, len(seen)+1)
		for k, v := range seen {
			next[k] = v
		}
		next[s.Name] = *s
		seen = next
	}
	return s, seen
}

// value reads one value. With skip, it only checks the text and builds
// nothing.
func (r *jsonReader) value(shape *WireShape, seen map[string]WireShape, skip bool) (any, error) {
	if r.i >= len(r.s) {
		return nil, errNotJSON
	}
	switch c := r.s[r.i]; {
	case c == '{' || c == '[':
		read := r.object
		if c == '[' {
			read = r.array
		}
		v, err := read(shape, seen, skip)
		if skip || err != nil {
			return nil, err
		}
		return v, nil
	case c == '"':
		return r.str(skip)
	case c == '-' || (c >= '0' && c <= '9'):
		return r.number(skip)
	case strings.HasPrefix(r.s[r.i:], "true"):
		r.i += 4
		return true, nil
	case strings.HasPrefix(r.s[r.i:], "false"):
		r.i += 5
		return false, nil
	case strings.HasPrefix(r.s[r.i:], "null"):
		r.i += 4
		return nil, nil
	}
	return nil, errNotJSON
}

func (r *jsonReader) enter() error {
	r.depth++
	if r.depth > maxJSONDepth {
		return errNotJSON
	}
	r.i++
	r.space()
	return nil
}

// memberShape answers how an object read against shape treats the member
// key: the shape to read it against, and whether to skip it. tag is the
// object's `__ctor`, when that member came first.
func memberShape(shape *WireShape, key, tag string) (*WireShape, bool) {
	if shape == nil {
		return nil, false
	}
	if wireTagKeys[key] {
		switch {
		case key == "__args" && tag != "" && (shape.Kind == WireCtor || shape.Kind == WireMaybe):
			// A constructor's arguments, position by position: the shape
			// of a tuple of them.
			if args, ok := ctorArgShapes(shape, tag); ok {
				return &WireShape{Kind: WireTuple, Members: args}, false
			}
		case key == "__set" && shape.Kind == WireSet:
			return &WireShape{Kind: WireList, Elem: shape.Elem}, false
		case key == "__dict" && shape.Kind == WireDict && len(shape.Members) == 2:
			pair := WireShape{Kind: WireTuple, Members: shape.Members}
			return &WireShape{Kind: WireList, Elem: &pair}, false
		}
		return nil, false
	}
	if shape.Kind == WireRecord {
		for i := range shape.Fields {
			if shape.Fields[i].Name == key {
				return &shape.Fields[i].Shape, false
			}
		}
		return nil, !shape.Open
	}
	// No other shape names a member. `()` drops every field it is sent;
	// an object fits any other shape only as a tagged value, whose other
	// members convertJSON does not read; and an object that fits nothing
	// is refused naming its keys, which stay.
	return nil, true
}

// ctorArgShapes is the argument shapes the tag carries under shape.
func ctorArgShapes(shape *WireShape, tag string) ([]WireShape, bool) {
	if shape.Kind == WireMaybe {
		if tag == "Just" && shape.Elem != nil {
			return []WireShape{*shape.Elem}, true
		}
		return nil, false
	}
	for i, t := range shape.Tags {
		if t == tag && i < len(shape.Args) {
			return shape.Args[i], true
		}
	}
	return nil, false
}

func (r *jsonReader) object(shape *WireShape, seen map[string]WireShape, skip bool) (any, error) {
	if err := r.enter(); err != nil {
		return nil, err
	}
	shape, seen = resolveShape(shape, seen)
	var obj map[string]any
	if !skip {
		obj = map[string]any{}
	}
	tag := ""
	if r.i < len(r.s) && r.s[r.i] == '}' {
		r.i++
		r.depth--
		return obj, nil
	}
	for {
		if r.i >= len(r.s) || r.s[r.i] != '"' {
			return nil, errNotJSON
		}
		k, err := r.str(false)
		if err != nil {
			return nil, err
		}
		key := k.(string)
		r.space()
		if r.i >= len(r.s) || r.s[r.i] != ':' {
			return nil, errNotJSON
		}
		r.i++
		r.space()
		sub, skipMember := memberShape(shape, key, tag)
		v, err := r.value(sub, seen, skip || skipMember)
		if err != nil {
			return nil, err
		}
		if key == "__ctor" {
			if t, ok := v.(string); ok {
				tag = t
			}
		}
		if !skip {
			obj[key] = v
		}
		r.space()
		if r.i >= len(r.s) {
			return nil, errNotJSON
		}
		switch r.s[r.i] {
		case ',':
			r.i++
			r.space()
		case '}':
			r.i++
			r.depth--
			return obj, nil
		default:
			return nil, errNotJSON
		}
	}
}

func (r *jsonReader) array(shape *WireShape, seen map[string]WireShape, skip bool) (any, error) {
	if err := r.enter(); err != nil {
		return nil, err
	}
	shape, seen = resolveShape(shape, seen)
	var arr []any
	if !skip {
		arr = []any{}
	}
	if r.i < len(r.s) && r.s[r.i] == ']' {
		r.i++
		r.depth--
		return arr, nil
	}
	for n := 0; ; n++ {
		var elem *WireShape
		if shape != nil {
			switch shape.Kind {
			case WireList:
				elem = shape.Elem
			case WireTuple:
				if n < len(shape.Members) {
					elem = &shape.Members[n]
				}
			}
		}
		v, err := r.value(elem, seen, skip)
		if err != nil {
			return nil, err
		}
		if !skip {
			arr = append(arr, v)
		}
		r.space()
		if r.i >= len(r.s) {
			return nil, errNotJSON
		}
		switch r.s[r.i] {
		case ',':
			r.i++
			r.space()
		case ']':
			r.i++
			r.depth--
			return arr, nil
		default:
			return nil, errNotJSON
		}
	}
}

// number reads the JSON number grammar and keeps the text, as UseNumber
// does.
func (r *jsonReader) number(skip bool) (any, error) {
	start := r.i
	if r.s[r.i] == '-' {
		r.i++
	}
	digits := func() int {
		n := 0
		for r.i < len(r.s) && r.s[r.i] >= '0' && r.s[r.i] <= '9' {
			r.i++
			n++
		}
		return n
	}
	switch {
	case r.i < len(r.s) && r.s[r.i] == '0':
		r.i++
	case digits() == 0:
		return nil, errNotJSON
	}
	if r.i < len(r.s) && r.s[r.i] == '.' {
		r.i++
		if digits() == 0 {
			return nil, errNotJSON
		}
	}
	if r.i < len(r.s) && (r.s[r.i] == 'e' || r.s[r.i] == 'E') {
		r.i++
		if r.i < len(r.s) && (r.s[r.i] == '+' || r.s[r.i] == '-') {
			r.i++
		}
		if digits() == 0 {
			return nil, errNotJSON
		}
	}
	if skip {
		return nil, nil
	}
	return json.Number(strings.Clone(r.s[start:r.i])), nil
}

// str reads a string the way encoding/json unquotes one: the escapes JSON
// has, a lone surrogate and each byte that is not UTF-8 read as U+FFFD, and
// a control character refused.
func (r *jsonReader) str(skip bool) (any, error) {
	r.i++ // the opening quote
	start := r.i
	plain := true
	for r.i < len(r.s) {
		c := r.s[r.i]
		switch {
		case c == '"':
			text := r.s[start:r.i]
			r.i++
			if skip {
				return nil, nil
			}
			if plain {
				return strings.Clone(text), nil
			}
			return unquoteJSON(text), nil
		case c == '\\':
			plain = false
			r.i++
			if r.i >= len(r.s) {
				return nil, errNotJSON
			}
			switch r.s[r.i] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				r.i++
			case 'u':
				if r.i+5 > len(r.s) || !isHex4(r.s[r.i+1:r.i+5]) {
					return nil, errNotJSON
				}
				r.i += 5
			default:
				return nil, errNotJSON
			}
		case c < ' ':
			return nil, errNotJSON
		case c < utf8.RuneSelf:
			r.i++
		default:
			rr, size := utf8.DecodeRuneInString(r.s[r.i:])
			if rr == utf8.RuneError && size == 1 {
				plain = false
			}
			r.i += size
		}
	}
	return nil, errNotJSON
}

func isHex4(s string) bool {
	for i := 0; i < 4; i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

// unquoteJSON decodes the body of a string str has already checked.
func unquoteJSON(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '\\':
			switch s[i+1] {
			case '"', '\\', '/':
				b.WriteByte(s[i+1])
				i += 2
			case 'b':
				b.WriteByte('\b')
				i += 2
			case 'f':
				b.WriteByte('\f')
				i += 2
			case 'n':
				b.WriteByte('\n')
				i += 2
			case 'r':
				b.WriteByte('\r')
				i += 2
			case 't':
				b.WriteByte('\t')
				i += 2
			case 'u':
				rr := hex4(s[i+2 : i+6])
				i += 6
				if utf16.IsSurrogate(rr) {
					if i+6 <= len(s) && s[i] == '\\' && s[i+1] == 'u' {
						if dec := utf16.DecodeRune(rr, hex4(s[i+2:i+6])); dec != unicode.ReplacementChar {
							b.WriteRune(dec)
							i += 6
							continue
						}
					}
					rr = unicode.ReplacementChar
				}
				b.WriteRune(rr)
			}
		case c < utf8.RuneSelf:
			b.WriteByte(c)
			i++
		default:
			rr, size := utf8.DecodeRuneInString(s[i:])
			if rr == utf8.RuneError && size == 1 {
				b.WriteRune(unicode.ReplacementChar)
			} else {
				b.WriteString(s[i : i+size])
			}
			i += size
		}
	}
	return b.String()
}

func hex4(s string) rune {
	var r rune
	for i := 0; i < 4; i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			c -= '0'
		case c >= 'a' && c <= 'f':
			c = c - 'a' + 10
		default:
			c = c - 'A' + 10
		}
		r = r<<4 | rune(c)
	}
	return r
}
