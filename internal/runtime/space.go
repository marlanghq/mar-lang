package runtime

import "strings"

// isMarSpace is the whitespace String.trim removes and String.toInt and
// Decimal.fromString read past at either end of their text: ECMAScript's
// WhiteSpace and LineTerminator, which is what JavaScript's String.trim strips
// and so what Elm's String.trim strips.
//
// The set is written out rather than taken from a library because each host
// has its own idea of whitespace: Go's unicode.IsSpace counts U+0085 and not
// U+FEFF, and Swift's whitespacesAndNewlines counts U+0085 and U+200B and not
// U+FEFF. The same list lives in runtime.js (isMarSpaceCode) and in
// MarChar.swift (MarSpace), and the conformance sweep holds all three to it.
func isMarSpace(r rune) bool {
	switch {
	case r >= 0x09 && r <= 0x0D, r == 0x20, r == 0xA0, r == 0x1680,
		r >= 0x2000 && r <= 0x200A, r == 0x2028, r == 0x2029, r == 0x202F,
		r == 0x205F, r == 0x3000, r == 0xFEFF:
		return true
	}
	return false
}

// trimMarSpace removes isMarSpace from both ends of s.
func trimMarSpace(s string) string {
	return strings.TrimFunc(s, isMarSpace)
}
