package iosbundle

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"mar/internal/jsserve"
	"mar/internal/parser"
	"mar/internal/typecheck"
)

// The `width` and `height` attrs size a view on the phone as on the web
// (applyLayoutAttrs in runtime.js): on any view, `fill` takes the room its
// container offers, `width (chars N)` makes it N "0"s of its font wide and
// `height (lines N)` N of its lines tall (CSS's ch and lh); the inputs and
// the image size themselves, so on them only `fill` is a layout size. A
// button is its box, chrome included: the web's <button> takes the width
// itself, so on the phone the label stretches over the axes the button has
// a box on, and the bordered chrome around it fills the box. A box it counts
// is its own anywhere; a box it fills exists only where the container gives
// that axis, so each view is read twice: in a container that gives a width
// and a height, and in one that gives neither (a section's row).
//
// A text in a `chars` box keeps whole each run a line cannot break inside,
// as CSS does: the runs are read here by the core's marUnbreakableRuns.
//
// The rule is read by the real builtins and MarView.sizing in the Swift core;
// the SwiftUI side that lays it out is read from MarRenderer.swift, which the
// core tests do not compile (it imports SwiftUI).
func TestThePhoneSizesViewsAsTheWebDoes(t *testing.T) {
	swiftc, err := exec.LookPath("swiftc")
	if err != nil {
		t.Skip("swiftc is not installed")
	}
	if testing.Short() {
		t.Skip("compiles the Swift core; not for -short")
	}

	const src = `module Main exposing (..)


import UI exposing
    ( button, text, vstack, hstack, textField, textArea, picker, datePicker
    , image, toggle, centered, width, height, fill, chars, lines, size, px
    )


type Msg
    = Yes
    | Typed String
    | Picked String
    | PickedDay Date
    | Flipped Bool


fillButton : View Msg
fillButton =
    button [ width fill ] Yes "Yes"


charsButton : View Msg
charsButton =
    button [ width (chars 10) ] Yes "Yes"


heightFillButton : View Msg
heightFillButton =
    button [ height fill ] Yes "Yes"


linesButton : View Msg
linesButton =
    button [ height (lines 2) ] Yes "Yes"


plainButton : View Msg
plainButton =
    button [] Yes "Yes"


markCell : View Msg
markCell =
    text [ width (chars 2) ] "✅"


emptyCell : View Msg
emptyCell =
    text [ width (chars 2) ] ""


box : View Msg
box =
    text [ width (chars 12), height (lines 2) ] "Totals"


column : View Msg
column =
    vstack [ height (lines 3) ] []


row : View Msg
row =
    hstack [ width (chars 20), height fill ] []


firstWins : View Msg
firstWins =
    text [ width fill, width (chars 3) ] "x"


negative : View Msg
negative =
    text [ width (chars (0 - 1)) ] "x"


toggleChars : View Msg
toggleChars =
    toggle [ width (chars 16) ] "Notify" True Flipped


centeredPlain : View Msg
centeredPlain =
    centered (text [] "loading")


fieldChars : View Msg
fieldChars =
    textField [ width (chars 6) ] "Code" "" Typed


fieldFill : View Msg
fieldFill =
    textField [ width fill ] "Code" "" Typed


areaLines : View Msg
areaLines =
    textArea [ height (lines 5) ] "Notes" "" Typed


pickerChars : View Msg
pickerChars =
    picker [ width (chars 8) ] "a" [ "a", "b" ] (\s -> s) Picked


dayChars : View Msg
dayChars =
    datePicker [ width (chars 10) ] (Date.fromYMD 2026 12 4) PickedDay


imageFill : View Msg
imageFill =
    image [ size (px 64) (px 64), width fill, height fill ] { src = "/a.png", alt = "" }
`
	// name: width, height, box with a height given / without.
	want := map[string]string{
		"fillButton":       "fill - w/-",
		"charsButton":      "chars 10 - w/w",
		"heightFillButton": "- fill h/-",
		"linesButton":      "- lines 2 h/h",
		"plainButton":      "- - -/-",
		"markCell":         "chars 2 - w/w",
		"emptyCell":        "chars 2 - w/w",
		"box":              "chars 12 lines 2 wh/wh",
		"column":           "- lines 3 h/h",
		"row":              "chars 20 fill wh/w",
		"firstWins":        "fill - w/-",
		"negative":         "- - -/-",
		"toggleChars":      "chars 16 - w/w",
		"centeredPlain":    "- - -/-",
		// The inputs and the image size themselves: chars and lines are
		// theirs (a cap, the rows, the frame), fill is the layout's.
		"fieldChars":  "- - -/-",
		"fieldFill":   "fill - w/-",
		"areaLines":   "- - -/-",
		"pickerChars": "- - -/-",
		"dayChars":    "- - -/-",
		"imageFill":   "fill fill wh/-",
	}

	mod, err := parser.Parse(src)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := typecheck.CheckModule(mod); err != nil {
		t.Fatalf("check: %v", err)
	}
	pj, err := json.Marshal(map[string]any{"modules": []any{jsserve.SerializeModule(mod)}})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := assembleSwiftCore(t, dir); err != nil {
		t.Fatalf("assembling the core: %v", err)
	}
	bin := filepath.Join(dir, "driver")
	build := exec.Command(swiftc, "-o", bin)
	sources, _ := filepath.Glob(filepath.Join(dir, "*.swift"))
	build.Args = append(build.Args, sources...)
	build.Dir = dir
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("swiftc: %v\n%s", err, out)
	}
	progPath := filepath.Join(dir, "program.json")
	if err := os.WriteFile(progPath, pj, 0o644); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(want))
	for n := range want {
		names = append(names, n)
	}
	sort.Strings(names)
	args := []string{"--view-sizing", progPath}
	for _, n := range names {
		args = append(args, "Main."+n)
	}
	out, err := exec.Command(bin, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("driver: %v\n%s", err, out)
	}
	got := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		name, rest, _ := strings.Cut(line, " ")
		got[strings.TrimPrefix(name, "Main.")] = rest
	}
	for _, n := range names {
		if got[n] != want[n] {
			t.Errorf("%s: the phone sizes it %q, want %q", n, got[n], want[n])
		}
	}

	// The runs a line cannot break inside, by Unicode's line-breaking rules
	// (the browser's): between words, after a hyphen, between two CJK
	// characters; the spaces that end a run are not part of it.
	runs := []struct{ text, want string }{
		{"100", "100"},
		{"hello world", "hello|world"},
		{"well-known fact", "well-|known|fact"},
		{"日本語", "日|本|語"},
		{"a   b ", "a|b"},
		{"", ""},
	}
	runArgs := []string{"--unbreakable-runs"}
	for _, r := range runs {
		runArgs = append(runArgs, r.text)
	}
	out, err = exec.Command(bin, runArgs...).CombinedOutput()
	if err != nil {
		t.Fatalf("driver --unbreakable-runs: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(lines) != len(runs) {
		t.Fatalf("driver --unbreakable-runs printed %d lines for %d texts:\n%s", len(lines), len(runs), out)
	}
	for i, r := range runs {
		if lines[i] != r.want {
			t.Errorf("the runs of %q a line cannot break inside are %q, want %q", r.text, lines[i], r.want)
		}
	}
}

// The views that size themselves are the same set on both clients: the web's
// applyLayoutAttrs leaves chars and lines to their own pipelines, and the
// phone's MarView.sizesItself does.
func TestThePhoneAndTheWebAgreeOnWhichViewsSizeThemselves(t *testing.T) {
	js := jsserve.RuntimeJS()
	start := strings.Index(js, "function applyLayoutAttrs(node, view) {")
	if start < 0 {
		t.Fatal("applyLayoutAttrs not found in runtime.js")
	}
	body := js[start:]
	own := strings.Index(body, "const ownSizing =")
	end := strings.Index(body, "if (ownSizing) return;")
	if own < 0 || end < own {
		t.Fatal("the ownSizing list of applyLayoutAttrs is not where this test reads it")
	}
	web := map[string]bool{}
	for _, m := range regexp.MustCompile(`view\.tag === '([a-zA-Z]+)'`).FindAllStringSubmatch(body[own:end], -1) {
		web[m[1]] = true
	}

	swiftSrc, err := os.ReadFile(filepath.Join("template", "Sources", "MarValue.swift"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`static let sizesItself: Set<String> = \[([^\]]*)\]`).FindSubmatch(swiftSrc)
	if m == nil {
		t.Fatal("MarView.sizesItself not found in MarValue.swift")
	}
	phone := map[string]bool{}
	for _, q := range reQuotedWord.FindAllSubmatch(m[1], -1) {
		phone[string(q[1])] = true
	}
	if len(web) < 3 || len(phone) < 3 {
		t.Fatalf("the scans found web %v and phone %v; a scan is broken", web, phone)
	}
	for tag := range web {
		if !phone[tag] {
			t.Errorf("the web sizes %q itself and the phone lays it out by chars / lines", tag)
		}
	}
	for tag := range phone {
		if !web[tag] {
			t.Errorf("the phone sizes %q itself and the web lays it out by chars / lines", tag)
		}
	}
}

// The renderer lays out what MarView.sizing reads: every view goes through
// MarViewSizing, in debug and release builds, which turns chars and lines
// into a box of the view's own font metrics, measured only for a view that
// counts them, and lays a text whose widest unbreakable run is wider than the
// box out at that run's width; the button's label stretches over the
// button's box; a stack that counts its lines gives its children that
// height; the picker and the date picker take the width cap the web's
// applySizing gives them, read from the first `width`.
func TestThePhoneRendererLaysOutTheSizing(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("template", "Sources", "MarRenderer.swift"))
	if err != nil {
		t.Fatal(err)
	}
	renderer := string(src)
	if n := strings.Count(renderer, "content.modifier(MarViewSizing(view: view))"); n != 2 {
		t.Errorf("MarRenderer's body applies MarViewSizing %d times, want 2 (the debug and the release build)", n)
	}
	sizing, ok := swiftStructBody(renderer, "MarViewSizing")
	if !ok {
		t.Fatal("MarViewSizing not found in MarRenderer.swift")
	}
	for _, want := range []string{
		"let sizing = view.sizing",
		"guard chars != nil || lines != nil else { return nil }",
		"chars.map { CGFloat($0) * metrics.ch }",
		"lines.map { CGFloat($0) * metrics.lh }",
		"let font = marBodyFont(dynamicTypeSize)",
		"marFontMetrics(font)",
		`if let width, view.tag == "text" {`,
		"marUnbreakableRuns(view.text)",
		".frame(width: box.overrun, alignment: .topLeading)",
		".frame(width: box.width, height: box.height, alignment: .topLeading)",
		"heightGiven && sizing.height == .fill",
		"content.frame(maxWidth: .infinity, alignment: .leading)",
	} {
		if !strings.Contains(sizing, want) {
			t.Errorf("MarViewSizing does not have %q", want)
		}
	}
	for _, want := range []string{
		`("0" as NSString).size(withAttributes: [.font: font]).width`,
		"font.lineHeight",
	} {
		if !strings.Contains(renderer, want) {
			t.Errorf("marFontMetrics does not have %q", want)
		}
	}
	button, ok := swiftCaseBody(renderer, "button")
	if !ok {
		t.Fatal(`case "button" not found in MarRenderer.swift`)
	}
	for _, want := range []string{
		"let box = view.sizing.box(widthGiven: widthGiven, heightGiven: heightGiven)",
		".frame(maxWidth: box.width ? .infinity : nil,",
		"maxHeight: box.height ? .infinity : nil)",
		".buttonStyle(.bordered)",
	} {
		if !strings.Contains(button, want) {
			t.Errorf("the button case does not have %q", want)
		}
	}
	own := strings.Index(renderer, "private var ownHeightGiven: Bool {")
	if own < 0 {
		t.Fatal("ownHeightGiven not found in MarRenderer.swift")
	}
	if end := strings.Index(renderer[own:], "\n    }\n"); end < 0 ||
		!strings.Contains(renderer[own:own+end], "if case .lines? = view.sizing.height {") {
		t.Error("a stack that counts its lines does not give its children that height, as a web stack of `Nlh` does")
	}
	// The inputs read their own `chars` and `lines` by the same first-attr
	// rule as the layout (MarView.lengthAttr, the web's readLengthAttr).
	for _, fn := range []struct{ name, reads string }{
		{"widthInPoints", `view.lengthAttr("width")`},
		{"heightInLines", `view.lengthAttr("height")`},
	} {
		start := strings.Index(renderer, "func "+fn.name+"(")
		if start < 0 {
			t.Fatalf("%s not found in MarRenderer.swift", fn.name)
		}
		end := strings.Index(renderer[start:], "\n}\n")
		if end < 0 || !strings.Contains(renderer[start:start+end], fn.reads) {
			t.Errorf("%s does not read %s, the first attr of its axis, as the web does", fn.name, fn.reads)
		}
	}
	inputsSrc, err := os.ReadFile(filepath.Join("template", "Sources", "MarRendererInputs.swift"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"MarUIPicker", "MarUIDatePicker", "MarUITextField", "MarUITextArea"} {
		body, ok := swiftStructBody(string(inputsSrc), name)
		if !ok {
			t.Fatalf("%s not found in MarRendererInputs.swift", name)
		}
		if !strings.Contains(body, ".frame(maxWidth: widthInPoints(view))") {
			t.Errorf("%s does not cap its width by `width (chars N)`, as the web's applySizing does", name)
		}
	}
}

// A button with `width fill` spans its container where the web stretches a
// `width fill` <button>, and keeps its label's width where the web's does.
// The web stretches one in its rows and columns: an hstack, a navigation
// link and a vstack by their .mar-w-fill rules, and the page body, a form
// and a list, columns that stretch every child. It leaves one at its
// label's width in a section's rows and a sheet, which lay out their
// children as blocks, and in `centered`, a column that centers its child.
// On the phone each container says which it is through marWidthGiven, which
// the button's box reads.
func TestThePhoneStretchesAFillButtonWhereTheWebDoes(t *testing.T) {
	js := jsserve.RuntimeJS()
	for _, rule := range []string{
		`'.mar-hstack > .mar-w-fill,'`,
		`'a.mar-navigation-link > .mar-w-fill { flex: 1 1 0; min-width: 0; }'`,
		`'.mar-vstack > .mar-w-fill { align-self: stretch; }'`,
	} {
		if !strings.Contains(js, rule) {
			t.Errorf("runtime.js has no %s, which the phone's marWidthGiven mirrors", rule)
		}
	}
	cssBlock := func(selector string) string {
		start := strings.Index(js, "'"+selector+" {',")
		if start < 0 {
			t.Fatalf("runtime.js has no %s rule", selector)
		}
		end := strings.Index(js[start:], "'}',")
		if end < 0 {
			t.Fatalf("the %s rule in runtime.js does not end", selector)
		}
		return js[start : start+end]
	}
	for _, c := range []struct{ selector, has, why string }{
		{".mar-form, .mar-list, .mar-nav-body", "display: flex; flex-direction: column;", "a column that stretches its children"},
		{".mar-section-body > *", "display: block;", "a block, where a <button> keeps its label's width"},
		{".mar-centered", "align-items: center;", "a column that centers its child"},
	} {
		if !strings.Contains(cssBlock(c.selector), c.has) {
			t.Errorf("%s on the web is not %s (%q)", c.selector, c.why, c.has)
		}
	}
	if strings.Contains(cssBlock(".mar-sheet-panel"), "display: flex") {
		t.Error("the web's sheet panel lays out its children as a flex box, not as blocks")
	}
	for _, sel := range []string{".mar-section-body > .mar-w-fill", ".mar-centered > .mar-w-fill", ".mar-sheet-panel > .mar-w-fill"} {
		if strings.Contains(js, sel) {
			t.Errorf("runtime.js stretches %s, which the phone's marWidthGiven does not", sel)
		}
	}

	src, err := os.ReadFile(filepath.Join("template", "Sources", "MarRenderer.swift"))
	if err != nil {
		t.Fatal(err)
	}
	renderer := string(src)
	const gives, givesNone = `.environment(\.marWidthGiven, true)`, `.environment(\.marWidthGiven, false)`
	for _, c := range []struct {
		where, body, write string
		count              int
	}{
		{"hstack", "case hstack", gives, 1},
		{"vstack, aligned and not", "case vstack", gives, 2},
		{"navigationLink, as an in-app and an external link", "case navigationLink", gives, 2},
		{"the page body", "struct MarNavigationStack", gives, 1},
		{"the loose rows of a form or a list", "struct MarSectionedRows", gives, 1},
		{"a section's rows", "struct MarUISection", givesNone, 1},
		{"a sheet's children", "struct MarUISheet", givesNone, 1},
		{"centered", "case centered", givesNone, 1},
	} {
		var body string
		var ok bool
		if name, isCase := strings.CutPrefix(c.body, "case "); isCase {
			body, ok = swiftCaseBody(renderer, name)
		} else {
			body, ok = swiftStructBody(renderer, strings.TrimPrefix(c.body, "struct "))
		}
		if !ok {
			t.Fatalf("%s not found in MarRenderer.swift", c.body)
		}
		if n := strings.Count(body, c.write); n != c.count {
			t.Errorf("%s writes %s %d times, want %d", c.where, c.write, n, c.count)
		}
	}
	if !strings.Contains(renderer, "private struct MarWidthGivenKey: EnvironmentKey {\n    static let defaultValue = true\n}") {
		t.Error("marWidthGiven does not default to true, the page's, which stretches a `width fill` child")
	}
}
