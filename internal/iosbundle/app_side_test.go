package iosbundle

import (
	"regexp"
	"sort"
	"strings"
	"testing"
)

// appSideSwift answers which template sources are the APP around the
// interpreter, for a harness that compiles the rest on the host with
// stand-ins for what it leaves out.
//
// A file is the app when it imports one of appImports, or when it uses a type
// that an app file declares and the stand-ins do not supply. The import alone
// cannot see a file that imports nothing but Foundation and reaches the app
// through the app's OWN types. MarSubscriptions is that file: Foundation, and
// PageRuntime, the input hubs and the display link. Both harnesses compiled it,
// and neither build compiled, which took eighteen tests with it.
//
// A file pulled out this way can pull out another that uses it, so this runs
// until nothing moves. A stand-in stops the chain: MarSharedStore calls
// MarSubscriptions, and the stdlib harness supplies one so the store, and the
// builtins that use it, stay compiled.
//
// A file that extends a type an app file declares is the app too, stand-in or
// not. A stand-in replaces the type and the extensions written against it:
// MarSoundBuiltins extends MarSound with the Sound builtins, and compiled next
// to the stand-in MarSound, whose own register is a no-op, it declares register
// twice.
func appSideSwift(sources map[string]string, appImports []string, standIns string) map[string]bool {
	importsApp := regexp.MustCompile(`(?m)^import (` + strings.Join(appImports, "|") + `)\s*$`)
	app := map[string]bool{}
	for name, body := range sources {
		if importsApp.MatchString(body) {
			app[name] = true
		}
	}
	supplied := map[string]bool{}
	for _, t := range topLevelTypes(standIns) {
		supplied[t] = true
	}
	for {
		appTypes := map[string]bool{}
		for name, body := range sources {
			if app[name] {
				for _, t := range topLevelTypes(body) {
					appTypes[t] = true
				}
			}
		}
		extended := false
		for name, body := range sources {
			if app[name] {
				continue
			}
			for _, m := range topLevelExtension.FindAllStringSubmatch(swiftCode(body), -1) {
				if appTypes[m[1]] {
					app[name] = true
					extended = true
				}
			}
		}
		if extended {
			continue
		}
		var missing []string
		for name, body := range sources {
			if !app[name] {
				continue
			}
			for _, t := range topLevelTypes(body) {
				if !supplied[t] {
					missing = append(missing, regexp.QuoteMeta(t))
				}
			}
		}
		if len(missing) == 0 {
			return app
		}
		sort.Strings(missing)
		uses := regexp.MustCompile(`\b(` + strings.Join(missing, "|") + `)\b`)
		moved := false
		for name, body := range sources {
			if !app[name] && uses.MatchString(swiftCode(body)) {
				app[name] = true
				moved = true
			}
		}
		if !moved {
			return app
		}
	}
}

// Types only, at the top level, and visible to other files. A top-level
// function is left out on purpose: the renderer declares `isDisabled` and
// `rowIdentity`, and a lowercase name like that would pull an interpreter file
// out for using a word.
var topLevelType = regexp.MustCompile(`(?m)^(?:@\w+\s+)*(?:(?:final|public|internal|open|indirect|nonisolated)\s+)*` +
	`(?:class|struct|enum|actor|protocol|typealias)\s+([A-Za-z_]\w*)`)

// An extension at the top level, and the type it extends.
var topLevelExtension = regexp.MustCompile(`(?m)^(?:@\w+\s+)*(?:(?:public|internal|fileprivate|private|nonisolated)\s+)*extension\s+([A-Za-z_]\w*)`)

func topLevelTypes(body string) []string {
	var out []string
	for _, m := range topLevelType.FindAllStringSubmatch(swiftCode(body), -1) {
		out = append(out, m[1])
	}
	return out
}

var (
	blockComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	// After whitespace or at the start of a line, so `"https://..."` is code.
	lineComment = regexp.MustCompile(`(?m)(^|\s)//.*$`)
)

// swiftCode is body without its comments, so a doc comment that names an app
// type ("see MarSubscriptions.refresh") does not count as using it.
func swiftCode(body string) string {
	return lineComment.ReplaceAllString(blockComment.ReplaceAllString(body, ""), "$1")
}

func TestAppSideFollowsTheAppsOwnTypes(t *testing.T) {
	sources := map[string]string{
		"Screen.swift": "import SwiftUI\n\nfinal class PageRuntime {}\n",
		// Foundation only, and the app all the same.
		"Engine.swift": "import Foundation\n\n@MainActor\nfinal class Engine {\n    weak var page: PageRuntime?\n}\n",
		// Uses the engine, so it goes with it, unless a stand-in supplies one.
		"Store.swift": "import Foundation\n\nenum Store {\n    static func changed() { Engine() }\n}\n",
		// Names the app only in a comment.
		"Eval.swift": "import Foundation\n\n// See PageRuntime.\n/* and Engine */\nenum Eval {}\n",
		// Extends the engine: it goes with the engine even when a stand-in
		// supplies one, since the stand-in replaces what it extends.
		"EngineBuiltins.swift": "import Foundation\n\nextension Engine {\n    static func register() {}\n}\n",
	}
	got := func(standIns string) []string {
		var out []string
		for name := range appSideSwift(sources, []string{"SwiftUI", "UIKit"}, standIns) {
			out = append(out, name)
		}
		sort.Strings(out)
		return out
	}
	if g := strings.Join(got(""), " "); g != "Engine.swift EngineBuiltins.swift Screen.swift Store.swift" {
		t.Errorf("with no stand-ins, the app is %s", g)
	}
	if g := strings.Join(got("@MainActor final class Engine {}\n"), " "); g != "Engine.swift EngineBuiltins.swift Screen.swift" {
		t.Errorf("with a stand-in Engine, the app is %s", g)
	}
}
