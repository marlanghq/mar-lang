package iosbundle

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"mar/internal/jsserve"
)

// A view the web makes inert under `disabled` is inert on the phone too. The
// web's createDOM applies the flag per view kind (applyDisabledAttr on a
// button, a field, a picker, a date field and a toggle's checkbox,
// applyAnchorDisabled on a navigation link, applyTextInput on the text
// inputs), and a disabled control there neither takes the tap nor sends its
// message. On iOS the same is SwiftUI's .disabled modifier, which keeps a
// control from acting and so keeps its binding or action from dispatching.
//
// The view kinds come from runtime.js, so a kind the web learns to disable is
// held to the phone without this test being edited. The SwiftUI side is read
// from MarRenderer.swift and MarRendererInputs.swift: the renderer imports SwiftUI, which the Swift core
// tests do not compile, so the modifier is checked where the view is built,
// either in the tag's case or in the view struct the case hands it to.
func TestEveryViewTheWebDisablesIsDisabledOnIOS(t *testing.T) {
	web := webDisabledTags(t, jsserve.RuntimeJS())
	// Sanity: the web disables at least these; an empty or short set means
	// the scan stopped matching, and would pass vacuously.
	for _, tag := range []string{"button", "navigationLink", "textField", "toggle"} {
		if !web[tag] {
			t.Fatalf("the scan of runtime.js does not see the web disable %q; the scan is broken", tag)
		}
	}

	src, err := os.ReadFile(filepath.Join("template", "Sources", "MarRenderer.swift"))
	if err != nil {
		t.Fatal(err)
	}
	renderer := string(src)
	// The text, picker and date inputs live in a file of their own.
	inputs, err := os.ReadFile(filepath.Join("template", "Sources", "MarRendererInputs.swift"))
	if err != nil {
		t.Fatal(err)
	}
	tags := make([]string, 0, len(web))
	for tag := range web {
		tags = append(tags, tag)
	}
	sort.Strings(tags)
	for _, tag := range tags {
		body, ok := swiftCaseBody(renderer, tag)
		if !ok {
			t.Errorf("MarRenderer.swift has no case for %q, which the web disables", tag)
			continue
		}
		if strings.Contains(body, ".disabled(") {
			continue
		}
		m := reViewStruct.FindStringSubmatch(body)
		if m == nil {
			t.Errorf("%s: the web disables it, and the iOS case neither applies .disabled nor hands the view to a view struct:\n%s", tag, body)
			continue
		}
		structBody, ok := swiftStructBody(renderer, m[1])
		if !ok {
			structBody, ok = swiftStructBody(string(inputs), m[1])
		}
		if !ok {
			t.Errorf("%s: the case renders %s, which is not in MarRenderer.swift nor MarRendererInputs.swift", tag, m[1])
			continue
		}
		if !strings.Contains(structBody, ".disabled(isDisabled(view))") {
			t.Errorf("%s: the web disables it, and %s never applies .disabled(isDisabled(view)), so a disabled %s still acts on iOS",
				tag, m[1], tag)
		}
	}
}

var (
	// A case of createDOM's switch on view.tag, at its indentation.
	reWebCase    = regexp.MustCompile(`(?m)^      case '([a-zA-Z]+)':`)
	reWebDefault = regexp.MustCompile(`(?m)^      default:`)
	// The view struct a renderer case hands its view to.
	reViewStruct = regexp.MustCompile(`\b(MarUI[A-Za-z]+)\(view: view`)
)

// webDisabledTags reads createDOM in runtime.js and returns the view tags
// whose case applies the disabled flag.
func webDisabledTags(t *testing.T, js string) map[string]bool {
	t.Helper()
	start := strings.Index(js, "  function createDOM(view) {")
	if start < 0 {
		t.Fatal("createDOM not found in runtime.js")
	}
	end := strings.Index(js[start:], "\n  function ")
	if end < 0 {
		t.Fatal("the end of createDOM not found in runtime.js")
	}
	body := js[start : start+end]
	if loc := reWebDefault.FindStringIndex(body); loc != nil {
		body = body[:loc[0]]
	}
	out := map[string]bool{}
	locs := reWebCase.FindAllStringSubmatchIndex(body, -1)
	for i, loc := range locs {
		stop := len(body)
		if i+1 < len(locs) {
			stop = locs[i+1][0]
		}
		block := body[loc[1]:stop]
		// `case 'uiSection': case 'uiKeyedList': {` shares one block: the
		// empty block of the first takes the next one's.
		for j := i + 1; strings.TrimSpace(block) == "" && j < len(locs); j++ {
			next := len(body)
			if j+1 < len(locs) {
				next = locs[j+1][0]
			}
			block = body[locs[j][1]:next]
		}
		for _, helper := range []string{"applyDisabledAttr(", "applyAnchorDisabled(", "applyTextInput("} {
			if strings.Contains(block, helper) {
				out[body[loc[2]:loc[3]]] = true
			}
		}
	}
	return out
}

// swiftCaseBody returns the body of `case "tag":` (or a case listing it) in
// MarRenderer's switch on view.tag: from the case line to the next case or
// default at the same indentation.
func swiftCaseBody(src, tag string) (string, bool) {
	lines := strings.Split(src, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "case ") || !strings.HasSuffix(trimmed, ":") ||
			!strings.Contains(trimmed, `"`+tag+`"`) {
			continue
		}
		indent := line[:len(line)-len(strings.TrimLeft(line, " "))]
		var b strings.Builder
		for _, next := range lines[i+1:] {
			if strings.HasPrefix(next, indent+"case ") || strings.HasPrefix(next, indent+"default:") ||
				strings.HasPrefix(next, indent+"}") {
				break
			}
			b.WriteString(next)
			b.WriteString("\n")
		}
		return b.String(), true
	}
	return "", false
}

// swiftStructBody returns the source of `struct name` in MarRenderer.swift,
// up to the next top-level declaration.
func swiftStructBody(src, name string) (string, bool) {
	start := strings.Index(src, "struct "+name+":")
	if start < 0 {
		return "", false
	}
	rest := src[start:]
	if end := strings.Index(rest, "\n}\n"); end >= 0 {
		rest = rest[:end]
	}
	return rest, true
}
