package runtime

import (
	"encoding/json"
	"math/rand"
	"reflect"
	"strings"
	"testing"
)

// readJSON replaces encoding/json for every JSON text the server decodes, and
// convertJSON reads its tree. With no shape the tree has to be the one
// encoding/json builds, for every document: these compare the two.

// stdTree is what encoding/json makes of text, and whether text holds
// anything but whitespace after the value. readJSON refuses that; the
// Decoder reads the first value and stops.
func stdTree(text string) (tree any, ok bool, trailing bool) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	if err := dec.Decode(&tree); err != nil {
		return nil, false, false
	}
	rest := text[dec.InputOffset():]
	return tree, true, strings.TrimLeft(rest, " \t\n\r") != ""
}

func checkAgainstStd(t *testing.T, text string) {
	t.Helper()
	want, ok, trailing := stdTree(text)
	got, err := readJSON(text, nil)
	switch {
	case !ok || trailing:
		if err == nil {
			t.Errorf("%q: readJSON accepted it as %#v; encoding/json refused it (or it has text after the value)", clip(text), got)
		}
	case err != nil:
		t.Errorf("%q: readJSON refused it (%v); encoding/json read %#v", clip(text), err, want)
	case !reflect.DeepEqual(got, want):
		t.Errorf("%q:\n readJSON      %#v\n encoding/json %#v", clip(text), got, want)
	}
}

func clip(s string) string {
	if len(s) > 120 {
		return s[:120] + "..."
	}
	return s
}

func TestReadJSONBuildsWhatEncodingJSONBuilds(t *testing.T) {
	cases := []string{
		`0`, `-0`, `1`, `-1`, `0.5`, `-0.5`, `1e5`, `1E+5`, `1e-5`, `-1.5e-3`, `123456789012345678901234567890`,
		`01`, `1.`, `.5`, `-`, `+1`, `1e`, `1e+`, `--1`, `0x10`, `1.5.5`, `Infinity`, `NaN`,
		`true`, `false`, `null`, `tru`, `nul`, `truex`, `nullnull`, `True`,
		`""`, `"a"`, `"\""`, `"\\"`, `"\/"`, `"\b\f\n\r\t"`, `"\u0041"`, `"\u00e9"`, `"\uD83D\uDE00"`,
		`"\uD83D"`, `"\uDE00"`, `"\uD83Dx"`, `"\uD83D\u0041"`, `"\uD83D\uD83D\uDE00"`, `"\u12"`, `"\u12G4"`, `"\x"`, `"\'"`,
		"\"a\tb\"", "\"a\nb\"", "\"\x00\"", "\"\x1f\"", "\"\x7f\"", "\"\xff\"", "\"a\xc3\"", "\"\xc3\xa9\"", "\"\xe2\x82\"", "\"\xed\xa0\x80\"",
		`"unterminated`, `"`, `"\`, `"\u`,
		`[]`, `[ ]`, `[1]`, `[1,2]`, `[1,]`, `[,1]`, `[1 2]`, `[`, `]`, `[[[]]]`, `[{}]`,
		`{}`, `{ }`, `{"a":1}`, `{"a":1,"b":[true,null]}`, `{"a":1,}`, `{"a" 1}`, `{a:1}`, `{"a":1 "b":2}`, `{"a":1,"a":2}`, `{"":0}`, `{"\u00e9":1}`, "{\"\xff\":1}",
		` 1 `, "\t\n\r 1", `1 2`, `{} {}`, `[] x`, ``, ` `, "\v1", "\u00a01",
		`{"__ctor":"Just","__args":[1]}`, `{"__dict":[[1,"a"]]}`, `{"__set":[1,2]}`, `{"__time":"2026-01-01T00:00:00Z"}`,
	}
	for _, c := range cases {
		checkAgainstStd(t, c)
	}
}

func TestReadJSONRefusesNestingEncodingJSONRefuses(t *testing.T) {
	for _, depth := range []int{maxJSONDepth, maxJSONDepth + 1} {
		checkAgainstStd(t, strings.Repeat("[", depth)+strings.Repeat("]", depth))
		checkAgainstStd(t, strings.Repeat(`{"a":`, depth)+"1"+strings.Repeat("}", depth))
	}
}

// Random documents, and random damage to them: whatever encoding/json makes
// of a text, readJSON makes the same, or refuses it alike.
func TestReadJSONAgreesOnRandomDocuments(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	pieces := []string{" ", "\n", ",", ":", "[", "]", "{", "}", `"`, `\`, "u", "0", "-", ".", "e", "x", "\xff", "\x01", "D8", "00"}
	for i := 0; i < 20000; i++ {
		doc := randomJSON(rng, 0)
		checkAgainstStd(t, doc)
		b := []byte(doc)
		for n := rng.Intn(3); n >= 0 && len(b) > 0; n-- {
			at := rng.Intn(len(b))
			switch rng.Intn(3) {
			case 0:
				b = append(b[:at], b[at+1:]...)
			case 1:
				p := pieces[rng.Intn(len(pieces))]
				b = append(b[:at], append([]byte(p), b[at:]...)...)
			default:
				b[at] = byte(rng.Intn(256))
			}
		}
		checkAgainstStd(t, string(b))
		if t.Failed() {
			return
		}
	}
}

func randomJSON(rng *rand.Rand, depth int) string {
	ws := func() string { return []string{"", "", " ", "\n", "\t", "\r\n "}[rng.Intn(6)] }
	pick := rng.Intn(10)
	if depth > 4 {
		pick = rng.Intn(5)
	}
	switch pick {
	case 0:
		return []string{"true", "false", "null"}[rng.Intn(3)]
	case 1, 2:
		return []string{"0", "-0", "7", "-12", "3.25", "1e3", "-2.5E-4", "18446744073709551616", "0.000001"}[rng.Intn(9)]
	case 3, 4:
		return randomJSONString(rng)
	case 5, 6:
		n := rng.Intn(4)
		parts := make([]string, n)
		for i := range parts {
			parts[i] = ws() + randomJSON(rng, depth+1) + ws()
		}
		return "[" + ws() + strings.Join(parts, ",") + "]"
	default:
		n := rng.Intn(4)
		parts := make([]string, n)
		for i := range parts {
			parts[i] = ws() + randomJSONString(rng) + ws() + ":" + ws() + randomJSON(rng, depth+1) + ws()
		}
		return "{" + ws() + strings.Join(parts, ",") + "}"
	}
}

func randomJSONString(rng *rand.Rand) string {
	atoms := []string{"a", "é", "日", "😀", `\"`, `\\`, `\/`, `\n`, `\t`, `\b`, `\u0041`, `\u00E9`, `\uD83D\uDE00`, `\uD800`, `\uDFFF`, `\uD83D\u0041`, "\xff", "\xc3", " ", "__ctor"}
	var b strings.Builder
	b.WriteByte('"')
	for n := rng.Intn(5); n > 0; n-- {
		b.WriteString(atoms[rng.Intn(len(atoms))])
	}
	b.WriteByte('"')
	return b.String()
}

// The members a closed record does not declare are not built, and their keys
// stay: the object reads as the same record, whose undeclared fields are
// nil, which convertJSON reads as ().
func TestReadJSONSkipsWhatTheShapeDoesNotDeclare(t *testing.T) {
	str := WireShape{Kind: WireString}
	s := WireShape{Kind: WireRecord, Fields: []WireField{{Name: "name", Shape: str}}}
	got, err := readJSON(`{"name":"x","pad":[{"a":1},{"b":[2,3]}],"__dec":"1.5"}`, &s)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"name": "x", "pad": nil, "__dec": "1.5"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v, want %#v", got, want)
	}
	// What is skipped is still read as JSON.
	if _, err := readJSON(`{"name":"x","pad":[1,}`, &s); err == nil {
		t.Error("a skipped member that is not JSON was accepted")
	}
	// An open record keeps what it does not name.
	open := s
	open.Open = true
	got, err = readJSON(`{"name":"x","extra":[1]}`, &open)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]any{"name": "x", "extra": []any{json.Number("1")}}; !reflect.DeepEqual(got, want) {
		t.Errorf("open record: got %#v, want %#v", got, want)
	}
}
