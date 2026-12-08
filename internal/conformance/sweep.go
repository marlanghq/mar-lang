package conformance

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// The sweep asks every runtime about every Unicode scalar, for the stdlib
// answers that depend on what kind of character a scalar is: the four Char
// predicates, the whitespace String.trim removes and String.toInt and
// Decimal.fromString read past, and the digits the two parsers accept. The
// corpus pins a handful of scalars; a host library that disagrees with the
// others on a few thousand of them (Foundation's CharacterSet.letters counts
// the combining marks as letters and leaves out the Tangut ideographs) is
// only found by asking about all of them.
//
// Each answer is the scalars a filter keeps over one String holding every
// scalar, written as decimal code points so the text survives every runtime's
// rendering. The surrogates are not scalars: Char.fromCode answers U+FFFD for
// them, which no set holds.

// SweepEntry is the value each runtime renders.
const SweepEntry = "Sweep.results"

// SweepSource is the sweep program.
const SweepSource = `module Sweep exposing (..)


everyScalar : String
everyScalar =
    String.fromList (List.map Char.fromCode (List.range 0 1114111))


codes : String -> String
codes s =
    String.join "," (List.map (\c -> String.fromInt (Char.toCode c)) (String.toList s))


results : String
results =
    String.join "\n"
        [ "alpha=" ++ codes (String.filter Char.isAlpha everyScalar)
        , "upper=" ++ codes (String.filter Char.isUpper everyScalar)
        , "lower=" ++ codes (String.filter Char.isLower everyScalar)
        , "digit=" ++ codes (String.filter Char.isDigit everyScalar)
        , "trim=" ++ codes (String.filter (\c -> String.trim (String.fromList [ c, 'a', c ]) == "a") everyScalar)
        , "toInt=" ++ codes (String.filter (\c -> String.toInt (String.fromList [ c, '5', c ]) == Just 5) everyScalar)
        , "decimal=" ++ codes (String.filter (\c -> Decimal.fromString (String.fromList [ c, '5', c ]) /= Nothing) everyScalar)
        , "intDigit=" ++ codes (String.filter (\c -> String.toInt (String.fromList [ c ]) /= Nothing) everyScalar)
        ]
`

// sweepSpace is ECMAScript's WhiteSpace and LineTerminator, the one set of
// whitespace every runtime trims.
func sweepSpace(r rune) bool {
	switch {
	case r >= 0x09 && r <= 0x0D, r == 0x20, r == 0xA0, r == 0x1680,
		r >= 0x2000 && r <= 0x200A, r == 0x2028, r == 0x2029, r == 0x202F,
		r == 0x205F, r == 0x3000, r == 0xFEFF:
		return true
	}
	return false
}

func asciiDigit(r rune) bool { return r >= '0' && r <= '9' }

// sweepSet is one line of the answer: the rule it is held to, and whether the
// rule reads the host's Unicode tables. A rule written out here holds for
// every scalar; a General_Category rule only for scalars both Unicode editions
// assign (see CheckSweep).
type sweepSet struct {
	name     string
	want     func(rune) bool
	category bool
}

var sweepSets = []sweepSet{
	{"alpha", func(r rune) bool { return unicode.In(r, unicode.Lu, unicode.Ll, unicode.Lt, unicode.Lm, unicode.Lo) }, true},
	{"upper", func(r rune) bool { return unicode.In(r, unicode.Lu) }, true},
	{"lower", func(r rune) bool { return unicode.In(r, unicode.Ll) }, true},
	{"digit", func(r rune) bool { return unicode.In(r, unicode.Nd) }, true},
	// The ends of [c, 'a', c] and [c, '5', c] are only c, so a scalar is kept
	// exactly when it is whitespace.
	{"trim", sweepSpace, false},
	{"toInt", sweepSpace, false},
	// "5" between two ASCII digits is still a Decimal.
	{"decimal", func(r rune) bool { return sweepSpace(r) || asciiDigit(r) }, false},
	{"intDigit", asciiDigit, false},
}

// goAssigns reports whether Go's Unicode edition (unicode.Version) assigns r,
// that is, whether its General_Category is anything but Cn. A Go release
// without a Cn table counts the scalars in every other category instead.
func goAssigns(r rune) bool {
	if cn, ok := unicode.Categories["Cn"]; ok {
		return !unicode.Is(cn, r)
	}
	return unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S, unicode.Z, unicode.C)
}

// CheckSweep holds one runtime's rendering of SweepEntry to the rules above
// and returns a line per disagreement, empty when the runtime is right.
// hostUnassigned reports the scalars the runtime's own Unicode edition leaves
// unassigned, or is nil when that edition is Go's.
//
// A General_Category rule is checked only where both editions assign the
// scalar. Each runtime reads its host's Unicode tables (Go's unicode package,
// the JavaScript engine's ICU, the Swift standard library), and a newer
// edition assigns scalars an older one leaves unassigned. Every scalar both
// editions assign is compared, so a runtime reading the wrong property shows
// up here. skipped counts the scalars left out.
func CheckSweep(who, out string, hostUnassigned func(rune) bool) (skipped int, problems []string) {
	got, err := parseSweep(out)
	if err != nil {
		return 0, []string{fmt.Sprintf("%s: %v", who, err)}
	}
	skip := make([]bool, unicode.MaxRune+1)
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if r >= 0xD800 && r <= 0xDFFF {
			continue
		}
		if !goAssigns(r) || (hostUnassigned != nil && hostUnassigned(r)) {
			skip[r] = true
			skipped++
		}
	}
	for _, set := range sweepSets {
		have, ok := got[set.name]
		if !ok {
			problems = append(problems, fmt.Sprintf("%s: the sweep has no %q line", who, set.name))
			continue
		}
		var extra, missing []rune
		for r := rune(0); r <= unicode.MaxRune; r++ {
			if r >= 0xD800 && r <= 0xDFFF || set.category && skip[r] {
				continue
			}
			switch want := set.want(r); {
			case have[r] && !want:
				extra = append(extra, r)
			case !have[r] && want:
				missing = append(missing, r)
			}
		}
		if len(extra) > 0 {
			problems = append(problems, fmt.Sprintf("%s: %s keeps %d scalars the rule does not: %s", set.name, who, len(extra), runRanges(extra)))
		}
		if len(missing) > 0 {
			problems = append(problems, fmt.Sprintf("%s: %s leaves out %d scalars the rule keeps: %s", set.name, who, len(missing), runRanges(missing)))
		}
	}
	return skipped, problems
}

// parseSweep reads the sweep's lines into sets. A runtime that renders the
// String with its newlines escaped hands back `\n`; one that prints it raw
// hands back a newline. Both are read.
func parseSweep(out string) (map[string]map[rune]bool, error) {
	out = strings.Trim(strings.TrimSpace(out), `"`)
	sets := map[string]map[rune]bool{}
	for _, line := range strings.Split(strings.ReplaceAll(out, `\n`, "\n"), "\n") {
		name, list, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("sweep line %.40q is not name=codes", line)
		}
		set := map[rune]bool{}
		if list != "" {
			for _, field := range strings.Split(list, ",") {
				n, err := strconv.Atoi(field)
				if err != nil {
					return nil, fmt.Errorf("sweep line %s: %q is not a code point", name, field)
				}
				set[rune(n)] = true
			}
		}
		sets[name] = set
	}
	return sets, nil
}

// ParseCodeRanges reads "lo-hi,lo-hi,..." (decimal code points, both ends
// included) into a membership test: the shape the test drivers use to report
// the scalars their host leaves unassigned.
func ParseCodeRanges(text string) (func(rune) bool, error) {
	var lo, hi []rune
	text = strings.TrimSpace(text)
	if text != "" {
		for _, part := range strings.Split(text, ",") {
			a, b, ok := strings.Cut(part, "-")
			if !ok {
				b = a
			}
			x, err1 := strconv.Atoi(a)
			y, err2 := strconv.Atoi(b)
			if err1 != nil || err2 != nil || y < x {
				return nil, fmt.Errorf("%q is not a code point range", part)
			}
			lo, hi = append(lo, rune(x)), append(hi, rune(y))
		}
	}
	return func(r rune) bool {
		i := sort.Search(len(hi), func(i int) bool { return hi[i] >= r })
		return i < len(lo) && lo[i] <= r
	}, nil
}

// runRanges writes ascending scalars as U+ ranges, the first few only.
func runRanges(rs []rune) string {
	var parts []string
	for i := 0; i < len(rs); {
		j := i
		for j+1 < len(rs) && rs[j+1] == rs[j]+1 {
			j++
		}
		if i == j {
			parts = append(parts, fmt.Sprintf("U+%04X", rs[i]))
		} else {
			parts = append(parts, fmt.Sprintf("U+%04X-U+%04X", rs[i], rs[j]))
		}
		i = j + 1
		if len(parts) == 12 && i < len(rs) {
			parts = append(parts, "...")
			break
		}
	}
	return strings.Join(parts, " ")
}
