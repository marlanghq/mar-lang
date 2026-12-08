package jsserve

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"mar/internal/parity"
	"mar/internal/parityfixture"
)

// The browser's half of parityfixture.PathMatchCases, through the real router:
// an app with a home page and one page on the case's pattern, opened cold at
// the case's URL. The page shows the params it was given; a URL its pattern
// does not take lands on home.
func TestTheBrowserRouterMatchesPathsAsTheServerDoes(t *testing.T) {
	driver := `
const fs = require('fs');
(0, eval)(fs.readFileSync(process.argv[2], 'utf8'));
const program = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
history.replaceState({ marDepth: 0, prevTitle: '' }, '', program.__url);
window.marRun(program);
process.stdout.write(screenText());
`
	for _, c := range parityfixture.PathMatchCases {
		t.Run(c.Pattern+" "+c.URL, func(t *testing.T) {
			prog, err := parity.Compile(pathMatchApp(c.Pattern), SerializeModule)
			if err != nil {
				t.Fatalf("compiling: %v", err)
			}
			// The URL rides in the program file, so the driver needs no
			// quoting of its own.
			prog = []byte(strings.Replace(string(prog), "{", fmt.Sprintf("{%q:%q,", "__url", c.URL), 1))
			out, err := parity.RunWeb(runtimeJS, prog, driver)
			if errors.Is(err, parity.ErrNoNode) {
				t.Skip("node not installed")
			}
			if err != nil {
				t.Fatalf("node run: %v", err)
			}
			want := "route=[" + c.Params + "]"
			if c.NoMatch {
				want = "route=home"
			}
			if !strings.Contains(out, want) {
				t.Errorf("%s on %s (%s)\n  screen: %s\n  want:   %s", c.URL, c.Pattern, c.Why, out, want)
			}
		})
	}
}

// pathMatchApp is a frontend app with a home page and one page on `pattern`,
// which shows its params as parityfixture.PathParamText writes them.
func pathMatchApp(pattern string) string {
	names, types := parityfixture.PathParams(pattern)
	var b strings.Builder
	b.WriteString("module Main exposing (main)\n\n\nimport UI exposing (vstack, text)\n\n\ntype Msg\n    = Noop\n\n\n")
	if len(names) == 0 {
		fmt.Fprintf(&b, "routePage : Page\nroutePage =\n    Page.create\n"+
			"        { path = %q\n        , title = \"Route\"\n        , init = (\"\", Cmd.none)\n"+
			"        , update = \\_ m -> (m, Cmd.none)\n"+
			"        , view = \\m -> vstack [] [ text [] (\"route=[\" ++ m ++ \"]\") ]\n"+
			"        , subscriptions = always Sub.none\n        }\n\n\n", pattern)
	} else {
		fields := make([]string, len(names))
		shown := make([]string, len(names))
		for i, n := range names {
			fields[i] = n + " : " + types[i]
			if types[i] == "Int" {
				shown[i] = fmt.Sprintf("%q ++ String.fromInt p.%s", parityfixture.PathParamText(n, "Int", ""), n)
			} else {
				shown[i] = fmt.Sprintf("\"%s=S[\" ++ p.%s ++ \"]\"", n, n)
			}
		}
		params := "{ " + strings.Join(fields, ", ") + " }"
		fmt.Fprintf(&b, "route : Path %s\nroute =\n    %q\n\n\n", params, pattern)
		fmt.Fprintf(&b, "show : %s -> String\nshow p =\n    %s\n\n\n", params, strings.Join(shown, " ++ \";\" ++ "))
		fmt.Fprintf(&b, "routePage : Page\nroutePage =\n    Page.dynamic\n"+
			"        { path = route\n        , title = \"Route\"\n        , init = \\p -> (show p, Cmd.none)\n"+
			"        , update = \\_ _ m -> (m, Cmd.none)\n"+
			"        , view = \\_ m -> vstack [] [ text [] (\"route=[\" ++ m ++ \"]\") ]\n"+
			"        , subscriptions = \\_ _ -> Sub.none\n        }\n\n\n")
	}
	b.WriteString("home : Page\nhome =\n    Page.create\n" +
		"        { path = \"/\"\n        , title = \"Home\"\n        , init = (0, Cmd.none)\n" +
		"        , update = \\_ m -> (m, Cmd.none)\n" +
		"        , view = \\_ -> vstack [] [ text [] \"route=home\" ]\n" +
		"        , subscriptions = always Sub.none\n        }\n\n\n" +
		"main : Cmd ()\nmain =\n    App.frontend [ home, routePage ]\n")
	return b.String()
}
