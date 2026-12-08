package parity_test

import (
	"go/ast"
	"go/parser"
	"go/token"

	"mar/internal/gosrc"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"mar/internal/typecheck"
)

// Every expression and pattern the parser can build has to be handled by all
// three evaluators. Nothing enforced that: the builtin drift tests compare the
// standard library, name by name, across Go, JS and Swift, and stop there. A
// NODE is the other half of the same contract, and the more dangerous half —
// adding one is a language change, and a language change that lands in one
// evaluator is a program that runs on the server and dies in the browser.
//
// The three lists are read from source rather than written down here, for the
// reason the drift tests give: a list maintained by hand agrees with itself,
// not with the runtimes.
func TestEveryASTNodeIsHandledByAllThreeRuntimes(t *testing.T) {
	exprs, pats := astNodeNames(t)
	if len(exprs) == 0 || len(pats) == 0 {
		t.Fatal("found no AST nodes; the scan is broken, not the runtimes")
	}

	goSrc := readAll(t, filepath.Join("..", "runtime"), ".go")
	jsSrc := readFile(t, filepath.Join("..", "jsserve", "runtime.js"))
	// The Swift decoder is the gate: it turns a `kind` string into an enum
	// case, and Swift's own exhaustiveness checking then forces the
	// evaluator to handle every case the decoder can produce. A kind the
	// decoder does not know is refused there, at load.
	swiftSrc := readFile(t, filepath.Join("..", "iosbundle", "template", "Sources", "MarJSONCodec.swift"))

	runtimes := []struct {
		name string
		// how each runtime spells "I handle this node"
		mentions func(node string) bool
		fix      string
	}{
		{
			name:     "the Go evaluator",
			mentions: func(n string) bool { return strings.Contains(goSrc, "*ast."+n) },
			fix:      "add a `case *ast.X:` arm in internal/runtime",
		},
		{
			name:     "runtime.js",
			mentions: func(n string) bool { return strings.Contains(jsSrc, "'"+n+"'") },
			fix:      "add a `case 'X':` arm in internal/jsserve/runtime.js",
		},
		{
			name:     "the Swift decoder",
			mentions: func(n string) bool { return strings.Contains(swiftSrc, `"`+n+`"`) },
			fix:      "add a `case \"X\":` arm in internal/iosbundle/template/Sources/MarJSONCodec.swift",
		},
	}

	var missing []string
	for _, rt := range runtimes {
		for _, n := range append(append([]string{}, exprs...), pats...) {
			if !rt.mentions(n) {
				missing = append(missing, n+" is not handled by "+rt.name+" — "+rt.fix)
			}
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		t.Fatalf("%d AST node(s) reach an evaluator that cannot answer them:\n  %s",
			len(missing), strings.Join(missing, "\n  "))
	}

	// runtime.js also carries the list out loud, because the load-time check
	// cannot read its own switch. Two lists in one file is exactly the shape
	// that drifts, so they are compared here against the same AST.
	declared := jsDeclaredKinds(t, jsSrc)
	if len(declared) == 0 {
		t.Fatal("KNOWN_NODE_KINDS not found in runtime.js; the load-time check has no list to work from")
	}
	for _, n := range append(append([]string{}, exprs...), pats...) {
		if !declared[n] {
			t.Errorf("%s is missing from KNOWN_NODE_KINDS in runtime.js — the load check would refuse a program that uses it", n)
		}
		delete(declared, n)
	}
	for n := range declared {
		t.Errorf("KNOWN_NODE_KINDS in runtime.js lists %q, which is not an AST node", n)
	}

	t.Logf("%d expression nodes and %d pattern nodes, handled by all three runtimes",
		len(exprs), len(pats))
}

// jsDeclaredKinds reads the KNOWN_NODE_KINDS set out of runtime.js.
func jsDeclaredKinds(t *testing.T, src string) map[string]bool {
	t.Helper()
	const marker = "KNOWN_NODE_KINDS = new Set(["
	i := strings.Index(src, marker)
	if i < 0 {
		return nil
	}
	rest := src[i+len(marker):]
	j := strings.Index(rest, "])")
	if j < 0 {
		return nil
	}
	out := map[string]bool{}
	for _, m := range regexp.MustCompile(`'([A-Za-z]+)'`).FindAllStringSubmatch(rest[:j], -1) {
		out[m[1]] = true
	}
	return out
}

// astNodeNames reads internal/ast and returns the types that carry the marker
// methods, which is what makes a type usable as an expression or a pattern.
func astNodeNames(t *testing.T) (exprs, pats []string) {
	t.Helper()
	dir := filepath.Join("..", "ast")
	fset := token.NewFileSet()
	files, err := gosrc.ParseDir(fset, dir, true)
	if err != nil {
		t.Fatalf("parse %s: %v", dir, err)
	}
	{
		for _, file := range files {
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Recv == nil || len(fn.Recv.List) != 1 {
					continue
				}
				var bucket *[]string
				switch fn.Name.Name {
				case "exprNode":
					bucket = &exprs
				case "patNode":
					bucket = &pats
				default:
					continue
				}
				typ := fn.Recv.List[0].Type
				if star, ok := typ.(*ast.StarExpr); ok {
					typ = star.X
				}
				if id, ok := typ.(*ast.Ident); ok {
					*bucket = append(*bucket, id.Name)
				}
			}
		}
	}
	sort.Strings(exprs)
	sort.Strings(pats)
	return exprs, pats
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func readAll(t *testing.T, dir, ext string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	var b strings.Builder
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ext) || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		b.Write(data)
	}
	return b.String()
}

// The checker does not only decide types: it writes MARKS on the tree that the
// evaluators read instead of re-deriving anything (ADR 0016, ADR 0017). Go
// reads them off the shared AST. The web and the phone get a JSON document, so
// each mark has to make the crossing somehow, and a mark that crosses for one
// client and not the other is a program that computes two different answers
// with nothing failing anywhere.
//
// The marks are read out of `Elaborate` and out of the `number` dictionary
// pass (ADR 0045) rather than listed here, so another one cannot be added
// without this test asking how it crosses.
func TestEveryElaborationMarkReachesBothClientRuntimes(t *testing.T) {
	// How each mark crosses, and what proves it.
	crossings := map[string]struct {
		how   string
		serve []string // what internal/jsserve/serialize.go must contain
		js    string   // what runtime.js must contain
		swift string   // what the Swift decoder must contain
	}{
		"AsDecimal": {
			how:   "converted at serialization: the literal ships as an EDecimal node, so no client needs to know the flag exists",
			serve: []string{`"kind": "EDecimal"`},
		},
		"Impl": {
			how:   "the `impl` key, resolved to a plain name when the client decodes",
			serve: []string{`m["impl"] = impl`},
			js:    "e.impl !== undefined",
			swift: `dict["impl"]`,
		},
		"Wire": {
			how:   "the `wire` key, carrying the shape a decoded value has to have",
			serve: []string{`m["wire"] = serializeWireShape`},
			js:    "e.wire !== undefined",
			swift: `dict["wire"]`,
		},
		"Dict": {
			how:   "converted at serialization: the literal ships as the application of its dictionary to it",
			serve: []string{`if n.Dict != ""`},
		},
		"Dicts": {
			how: "converted at serialization: a reference ships as its applications to its dictionaries, a " +
				"definition as one more definition for its polymorphic form, and a `let` binding as the " +
				"function of its dictionaries",
			serve: []string{`withDicts(`, `serializePolyDecl(`, `b.RuntimeBody()`},
		},
	}

	marks := elaborationMarks(t)
	if len(marks) == 0 {
		t.Fatal("found no elaboration marks; the scan is broken, not the checker")
	}

	serveSrc := readFile(t, filepath.Join("..", "jsserve", "serialize.go"))
	jsSrc := readFile(t, filepath.Join("..", "jsserve", "runtime.js"))
	swiftSrc := readFile(t, filepath.Join("..", "iosbundle", "template", "Sources", "MarJSONCodec.swift"))

	for _, mark := range marks {
		c, known := crossings[mark]
		if !known {
			t.Errorf("`%s` is written by the elaboration and this test does not know how it reaches the web and the phone. "+
				"Add it above with the crossing, or the mark is Go-only and the other two runtimes answer differently.", mark)
			continue
		}
		for _, serve := range c.serve {
			if !strings.Contains(serveSrc, serve) {
				t.Errorf("`%s` crosses %s, but internal/jsserve/serialize.go no longer contains %q", mark, c.how, serve)
			}
		}
		if c.js != "" && !strings.Contains(jsSrc, c.js) {
			t.Errorf("`%s` is serialized but runtime.js no longer reads it (%q)", mark, c.js)
		}
		if c.swift != "" && !strings.Contains(swiftSrc, c.swift) {
			t.Errorf("`%s` is serialized but the Swift decoder no longer reads it (%q)", mark, c.swift)
		}
	}

	for mark := range crossings {
		found := false
		for _, m := range marks {
			if m == mark {
				found = true
			}
		}
		if !found {
			t.Errorf("this test still explains how `%s` crosses, but the elaboration no longer writes it", mark)
		}
	}
}

// elaborationMarks reads the fields the elaboration assigns on AST nodes:
// Elaborate, and the walk of the `number` dictionary pass, which writes the
// fields of the node, binding or declaration in hand (n, b, d). The pass's
// own bookkeeping lives on its receiver, e, which is not a node.
func elaborationMarks(t *testing.T) []string {
	t.Helper()
	seen := map[string]bool{}
	for _, src := range []struct {
		file  string
		funcs map[string]bool
	}{
		{"check.go", map[string]bool{"Elaborate": true}},
		{"numdict.go", map[string]bool{"walk": true, "run": true}},
	} {
		scanMarks(t, src.file, src.funcs, seen)
	}
	out := make([]string, 0, len(seen))
	for m := range seen {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

// scanMarks adds to seen every field that funcs, in internal/typecheck/file,
// assign on a local other than the receiver e.
func scanMarks(t *testing.T, file string, funcs map[string]bool, seen map[string]bool) {
	t.Helper()
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, filepath.Join("..", "typecheck", file), nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	found := false
	for _, decl := range parsed.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || !funcs[fn.Name.Name] {
			continue
		}
		found = true
		ast.Inspect(fn, func(n ast.Node) bool {
			assign, ok := n.(*ast.AssignStmt)
			if !ok {
				return true
			}
			for _, lhs := range assign.Lhs {
				sel, ok := lhs.(*ast.SelectorExpr)
				if !ok {
					continue
				}
				if id, ok := sel.X.(*ast.Ident); ok && id.Name != "e" {
					seen[sel.Sel.Name] = true
				}
			}
			return true
		})
	}
	if !found {
		t.Fatalf("found none of %v in %s; the scan is broken, not the checker", funcs, file)
	}
}

// A subscription that one client runtime does not recognise does not fail: it
// does NOTHING. The page renders, the app runs, and the timer never ticks or
// the keys never arrive — on one platform only, with nothing in any log.
//
// So every builtin whose type ends in `Sub` needs a source on the web AND on
// the phone. The list comes from the type environment rather than from here,
// so a new one cannot be added without this test asking where it is handled.
func TestEverySubscriptionHasASourceInBothClientRuntimes(t *testing.T) {
	// What each subscription is called on each side. The two runtimes name
	// them differently on purpose — the web keys a flat source table, the
	// phone carries a tag plus a mode string — so this cannot be a single
	// string compared against both.
	sources := map[string]struct {
		js, swift, container string
	}{
		"Time.every":     {js: "timeEvery", swift: "__SubEvery"},
		"Keyboard.watch": {js: "keyboardWatch", swift: "__SubKeyboard"},
		"Gamepad.watch":  {js: "gamepadWatch", swift: "__SubGamepad"},
		"Device.watch":   {js: "deviceWatch", swift: "__SubDevice"},
		"Sound.loop":     {js: "loop", swift: `soundSub("loop"`},
		"Sound.once":     {js: "once", swift: `soundSub("once"`},
		"Sound.voice":    {js: "voice", swift: `soundSub("voice"`},
		"Sound.glide":    {js: "glide", swift: `soundSub("glide"`},
		"Sub.none":       {container: "the empty subscription: there is no source to start"},
		"Sub.batch":      {container: "a list of other subscriptions, each of which is checked on its own"},
	}

	jsSrc := readFile(t, filepath.Join("..", "jsserve", "runtime.js"))
	swiftSrc := readAll(t, filepath.Join("..", "iosbundle", "template", "Sources"), ".swift")

	found := subReturningBuiltins()
	if len(found) < 8 {
		t.Fatalf("found %d subscription builtins; the scan is broken, not the runtimes", len(found))
	}

	for _, name := range found {
		src, known := sources[name]
		if !known {
			t.Errorf("`%s` produces a Sub and this test does not know how either client runtime starts it. "+
				"A subscription no runtime recognises does not fail — it silently never fires.", name)
			continue
		}
		if src.container != "" {
			continue
		}
		// The web needs the builtin to EMIT the source and the reconciler to
		// have a row for it: emitting one the table does not know is the same
		// silence as not emitting at all.
		if !strings.Contains(jsSrc, "src: '"+src.js+"'") {
			t.Errorf("`%s`: runtime.js no longer emits the source %q", name, src.js)
		}
		if !strings.Contains(jsSrc, "\n    "+src.js+": {") {
			t.Errorf("`%s`: runtime.js emits %q but its subscription table has no row for it, "+
				"so the page would subscribe to nothing", name, src.js)
		}
		if !strings.Contains(swiftSrc, src.swift) {
			t.Errorf("`%s`: the Swift runtime no longer starts it (%q)", name, src.swift)
		}
	}

	for name, src := range sources {
		if src.container != "" {
			continue
		}
		if !slices.Contains(found, name) {
			t.Errorf("this test still explains how `%s` is started, but nothing produces a Sub under that name", name)
		}
	}
}

// subReturningBuiltins reads the type environment for everything that hands
// back a Sub.
func subReturningBuiltins() []string {
	var out []string
	for name, ty := range typecheck.AllQualifiedSymbols() {
		if strings.HasPrefix(resultType(ty).String(), "Sub") {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// An attribute one client runtime builds under a different name than the other
// is a program that looks right on the web and does nothing on the phone —
// disabled that does not disable, a keyboard that comes up wrong, a toolbar
// button that never appears. The web↔iOS parity harness compares the SCREENS
// the examples produce, so it covers an attribute only if an example uses it.
// This covers all of them, used or not.
//
// The two runtimes build the names with the same two helpers, so the sets are
// directly comparable — and each `Attr`-returning builtin has its own name,
// which is what makes "the same names" mean "the same attributes".
//
// The Go runtime is deliberately NOT here, and a scan that adds it naively
// reports five false misses. Go builds all 34 too, but through two more
// helpers (`stringAttrCtor`, `viewAttrCtor`) — and, measured, nothing in Go
// ever READS an attribute name: `VView.Attrs` is filled and never consulted,
// because the server ships program.json and the client renders. So Go's
// constructors exist to let a program that names them evaluate on the server,
// and the question worth asking about Go is "does the name resolve", which the
// builtin drift tests already ask.
func TestBothClientRuntimesBuildTheSameAttributes(t *testing.T) {
	jsNames := attrNames(readFile(t, filepath.Join("..", "jsserve", "runtime.js")),
		`makeAttr\('([a-zA-Z]+)'|flagAttr\('([a-zA-Z]+)'`)
	swiftNames := attrNames(readAll(t, filepath.Join("..", "iosbundle", "template", "Sources"), ".swift"),
		`makeAttr\("([a-zA-Z]+)"|flagAttr\("([a-zA-Z]+)"|attr\("([a-zA-Z]+)"`)

	if len(jsNames) < 20 || len(swiftNames) < 20 {
		t.Fatalf("found %d attribute names in runtime.js and %d in the Swift sources; "+
			"the scan is broken, not the runtimes", len(jsNames), len(swiftNames))
	}

	for name := range jsNames {
		if !swiftNames[name] {
			t.Errorf("the web builds the attribute %q and the phone does not", name)
		}
	}
	for name := range swiftNames {
		if !jsNames[name] {
			t.Errorf("the phone builds the attribute %q and the web does not", name)
		}
	}

	// Each Attr builtin owns a name. If this stops holding because a new
	// builtin deliberately reuses one, say so here — the point of the count
	// is that "the same names" cannot hide a builtin missing from both.
	attrBuiltins := 0
	for _, ty := range typecheck.AllQualifiedSymbols() {
		if strings.HasPrefix(resultType(ty).String(), "Attr") {
			attrBuiltins++
		}
	}
	if attrBuiltins != len(jsNames) {
		t.Errorf("%d builtins return an Attr and the runtimes build %d distinct names; "+
			"either one is missing from BOTH runtimes, or a new builtin shares a name with an "+
			"older one and this count needs to say so", attrBuiltins, len(jsNames))
	}
}

func attrNames(src, pattern string) map[string]bool {
	out := map[string]bool{}
	for _, m := range regexp.MustCompile(pattern).FindAllStringSubmatch(src, -1) {
		for _, g := range m[1:] {
			if g != "" {
				out[g] = true
			}
		}
	}
	return out
}

// resultType walks to what a builtin hands back once every argument is given.
func resultType(t typecheck.Type) typecheck.Type {
	for {
		if f, ok := t.(typecheck.TForall); ok {
			t = f.Body
			continue
		}
		if a, ok := t.(typecheck.TArrow); ok {
			t = a.To
			continue
		}
		return t
	}
}

// The same question one level up from the attributes: the view nodes
// themselves. A tag one client builds and the other does not is a screen that
// renders on the web and comes up blank on the phone.
//
// Both runtimes spell them two ways — a literal tag for the leaf views, and a
// container helper that takes the tag as an argument for the stacks, the list,
// the section and the form. Reading only the literals, as a first pass of this
// did, sees 20 of the 27 and calls the rest "covered by the parity harness" —
// which covers a container only if an example uses it.
func TestBothClientRuntimesBuildTheSameViewTags(t *testing.T) {
	jsTags := attrNames(readFile(t, filepath.Join("..", "jsserve", "runtime.js")),
		`VView\('([a-zA-Z]+)'|uiContainer\('([a-zA-Z]+)'\)|uiContentOnly\('([a-zA-Z]+)'\)`)
	swiftTags := attrNames(readAll(t, filepath.Join("..", "iosbundle", "template", "Sources"), ".swift"),
		`MarView\(\s*tag:\s*"([a-zA-Z]+)"|\bcontainer\("([a-zA-Z]+)"\)|contentOnlyContainer\("([a-zA-Z]+)"\)`)

	if len(jsTags) < 20 || len(swiftTags) < 20 {
		t.Fatalf("found %d view tags in runtime.js and %d in the Swift sources; "+
			"the scan is broken, not the runtimes", len(jsTags), len(swiftTags))
	}
	for tag := range jsTags {
		if !swiftTags[tag] {
			t.Errorf("the web builds the view %q and the phone does not", tag)
		}
	}
	for tag := range swiftTags {
		if !jsTags[tag] {
			t.Errorf("the phone builds the view %q and the web does not", tag)
		}
	}
}
