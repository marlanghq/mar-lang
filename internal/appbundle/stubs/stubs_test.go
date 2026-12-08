package stubs

import (
	"slices"
	"strings"
	"testing"
)

func TestCheckSourceRefusesStubsFromOtherSource(t *testing.T) {
	cases := []struct {
		name    string
		own     string
		stamp   string
		stamped bool
		refuses string
	}{
		{"mar does not know its source", "", "", false, ""},
		{"mar does not know its source, stamped stubs", "", "abc\n", true, ""},
		{"the same source", "abc", "abc\n", true, ""},
		{"other source", "abc", "def\n", true, "other server code"},
		{"stubs that do not say", "abc", "", false, "do not say"},
		{"an empty stamp: make stubs stopped half way", "abc", "", true, "other server code"},
	}
	for _, c := range cases {
		err := checkSource(c.own, []byte(c.stamp), c.stamped)
		switch {
		case c.refuses == "" && err != nil:
			t.Errorf("%s: refused: %v", c.name, err)
		case c.refuses != "" && err == nil:
			t.Errorf("%s: accepted", c.name)
		case c.refuses != "" && !strings.Contains(err.Error(), c.refuses):
			t.Errorf("%s: refused with %q, want it to say %q", c.name, err, c.refuses)
		case err != nil && !strings.Contains(err.Error(), "make stubs"):
			t.Errorf("%s: the refusal does not say what to run: %v", c.name, err)
		}
	}
}

func TestAvailableListsOnlyStubs(t *testing.T) {
	for _, target := range Available() {
		if !slices.Contains(TargetList, target) {
			t.Errorf("Available lists %q, which is not a target", target)
		}
	}
}
