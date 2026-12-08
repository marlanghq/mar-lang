package typecheck

import (
	"strings"
	"testing"
)

// An annotation's type variable promises every type, and an unannotated
// helper the body calls can break that promise from anywhere in the module:
// above the annotated definition or below it. The answer cannot depend on
// which (ADR 0015), so both orders are pinned here.

func TestAnnotationPinnedByHelperIsRefusedInEitherOrder(t *testing.T) {
	const annotated = `f : a -> String
f x =
    g x
`
	helpers := map[string]string{
		"String.fromInt": `g y =
    String.fromInt y
`,
		"+ 1": `g y =
    String.fromInt (y + 1)
`,
	}
	for name, helper := range helpers {
		for order, body := range map[string]string{
			"helper below": annotated + "\n\n" + helper,
			"helper above": helper + "\n\n" + annotated,
		} {
			err := checkSrcErr(t, "module M exposing (..)\n\n"+body)
			if err == nil {
				t.Errorf("%s, %s: expected the annotation to be refused, got no error", name, order)
				continue
			}
			if !strings.Contains(err.Error(), "f") || !strings.Contains(err.Error(), "any") {
				t.Errorf("%s, %s: expected the error to name f's annotation, got: %v", name, order, err)
			}
		}
	}
}

func TestAnnotationKeptGeneralByHelperChecksInEitherOrder(t *testing.T) {
	const annotated = `f : a -> a
f x =
    g x
`
	const helper = `g y =
    y
`
	for order, body := range map[string]string{
		"helper below": annotated + "\n\n" + helper,
		"helper above": helper + "\n\n" + annotated,
	} {
		if err := checkSrcErr(t, "module M exposing (..)\n\n"+body); err != nil {
			t.Errorf("%s: should typecheck, got: %v", order, err)
		}
	}
}

// The helper's variable and the annotation's are one variable by the end of
// the module, and the scheme another module sees has to quantify it under
// the name it ends up with. Quantifying the name the annotation was read
// with leaves it free, which makes f one type for every caller.
func TestAnnotationSharedWithHelperStaysGeneralForImporters(t *testing.T) {
	mustPass(t, "f at two types from another module", []modSrc{
		{"M", `module M exposing (..)

f : a -> a
f x =
    g x


g y =
    y
`},
		{"Main", `module Main exposing (..)

import M


s : String
s =
    M.f "s"


n : Int
n =
    M.f 1
`},
	})
}
