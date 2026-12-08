package runtime

import (
	"strconv"
	"strings"
	"testing"

	"mar/internal/parityfixture"
)

// The server's half of parityfixture.PathMatchCases: the matcher the service
// dispatcher chooses a route with (MatchPath) and the one the service reads
// its params with (MatchURL) give the answer the browser and the phone give.
func TestTheServerMatchesPathsAsTheClientsDo(t *testing.T) {
	for _, c := range parityfixture.PathMatchCases {
		t.Run(c.Pattern+" "+c.URL, func(t *testing.T) {
			p, err := ParsePathPattern(c.Pattern)
			if err != nil {
				t.Fatal(err)
			}
			got := renderPathMatch(p.MatchURL(c.URL))
			want := c.Params
			if c.NoMatch {
				want = "no match"
			}
			if got != want {
				t.Errorf("%s (%s)\n  got:  %s\n  want: %s", c.URL, c.Why, got, want)
			}
			if MatchPath(c.Pattern, c.URL) == c.NoMatch {
				t.Errorf("MatchPath(%q, %q) = %v, and MatchURL says %s", c.Pattern, c.URL, !c.NoMatch, got)
			}
		})
	}
}

func renderPathMatch(v Value) string {
	rec, ok := v.(VRecord)
	if !ok {
		return "no match"
	}
	parts := make([]string, 0, len(rec.Order))
	for _, name := range rec.Order {
		switch f := rec.Fields[name].(type) {
		case VInt:
			parts = append(parts, parityfixture.PathParamText(name, "Int", strconv.FormatInt(f.V, 10)))
		case VString:
			parts = append(parts, parityfixture.PathParamText(name, "String", f.V))
		default:
			parts = append(parts, name+"=?"+f.Display())
		}
	}
	return strings.Join(parts, ";")
}
