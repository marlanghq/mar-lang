package apphost

import (
	"testing"

	"mar/internal/ast"
)

// A local is not a declaration. A page whose update says `Got (Ok questions)`
// refers to the questions that arrived, and a server-only top-level value that
// happens to be called `questions` (with the answers in it) must stay on the
// server. Every binder is covered, and so is the other side: where the name is
// NOT bound, it is the declaration, and pruning it would be an "unbound name"
// in the browser.
func TestPruneDoesNotShipADeclarationALocalShadows(t *testing.T) {
	shadowed := map[string]string{
		"parameter":         "root secret = secret",
		"lambda":            "root = (\\secret -> secret) 1",
		"case-var":          "root = case 1 of\n    secret ->\n        secret",
		"case-ctor":         "root = case Just 1 of\n    Just secret ->\n        secret\n\n    Nothing ->\n        0",
		"case-tuple":        "root = case ( 1, 2 ) of\n    ( secret, _ ) ->\n        secret",
		"case-record":       "root = case { secret = 1 } of\n    { secret } ->\n        secret",
		"case-list":         "root = case [ 1 ] of\n    [ secret ] ->\n        secret\n\n    _ ->\n        0",
		"case-cons":         "root = case [ 1 ] of\n    secret :: _ ->\n        secret\n\n    [] ->\n        0",
		"let-body":          "root =\n    let\n        secret = 1\n    in\n    secret",
		"let-later-binding": "root =\n    let\n        secret = 1\n\n        other = secret\n    in\n    other",
		"let-destructure":   "root =\n    let\n        ( secret, _ ) = ( 1, 2 )\n    in\n    secret",
		"let-function":      "root =\n    let\n        f = \\secret -> secret\n    in\n    f 1",
	}
	stillTopLevel := map[string]string{
		"let-binding-itself":   "root =\n    let\n        secret = secret\n    in\n    secret",
		"after-the-case":       "root = (case 1 of\n    secret ->\n        secret) + secret",
		"after-the-lambda":     "root = (\\secret -> secret) 1 + secret",
		"other-parameter":      "root other = secret",
		"sibling-let-function": "root =\n    let\n        f = \\secret -> secret\n    in\n    f secret",
	}
	run := func(t *testing.T, root string, wantKept bool) {
		src := "module M exposing (root)\n\n\nsecret : Int\nsecret = 42\n\n\n" + root + "\n"
		mods := parseMods(t, src)
		pruned := pruneToPageReachable(mods, []ast.Expr{rootRef("M", "root")})
		kept := has(keptNames(pruned)["M"], "secret")
		switch {
		case kept && !wantKept:
			t.Errorf("a local named `secret` shipped the top-level `secret`:\n%s", root)
		case !kept && wantKept:
			t.Errorf("the top-level `secret` is used here and was dropped:\n%s", root)
		}
	}
	for name, root := range shadowed {
		t.Run("shadowed/"+name, func(t *testing.T) { run(t, root, false) })
	}
	for name, root := range stillTopLevel {
		t.Run("top-level/"+name, func(t *testing.T) { run(t, root, true) })
	}
}
