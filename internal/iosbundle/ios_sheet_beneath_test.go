package iosbundle

import (
	"sync"
	"testing"

	"mar/internal/parity"
)

// The iOS half of internal/jsserve/sheet_beneath_test.go: parity.BeneathSource
// on a simulator, through the same steps, held to the same strings. The page a
// sheet is presented over keeps running behind it (ADR 0041): its result
// draws there and its sound plays, but it does not navigate, and the keyboard
// is the sheet's.
//
// The key is pressed through KeyboardHub (a DEBUG hook), not a hardware
// keyboard, which the simulator run does not have: what this checks is where
// a key goes once the hub reports it, not GameController's half.
//
// The web's third check, that the page beneath does not open a UI.confirm over
// the sheet, has no script here.
const beneathBundleID = "dev.marlang.beneathcheck"

var buildBeneathHostOnce struct {
	sync.Once
	host *navHost
	skip string
	fail string
}

func TestAPageUnderASheetKeepsRunningOnIOS(t *testing.T) {
	if testing.Short() {
		t.Skip("builds an iOS app and drives a simulator")
	}
	buildBeneathHostOnce.Do(func() {
		buildBeneathHostOnce.host, buildBeneathHostOnce.skip, buildBeneathHostOnce.fail =
			makeHost(t, parity.BeneathSource, "BeneathCheck", beneathBundleID)
	})
	if buildBeneathHostOnce.fail != "" {
		t.Fatal(buildBeneathHostOnce.fail)
	}
	if buildBeneathHostOnce.host == nil {
		t.Skip(buildBeneathHostOnce.skip)
	}

	got := runNavScript(t, buildBeneathHostOnce.host, "beneath-effects")
	want := "start:A=0 beneath:root=A=7,sheet=S=0 sound-refused=0 nav-refused=1 closed:A=7"
	if got != want {
		t.Fatalf("the page under a sheet did not play its sound, or navigated from under it.\n got: %s\nwant: %s\n\n"+
			"beneath:root=A=0  → A's value never reached it behind the sheet.\n"+
			"sound-refused=1   → A's sound was refused as from a covered page.\n"+
			"nav-refused=0     → A's push ran, or was never asked for.\n"+
			"closed:B=0        → A navigated from under the sheet.", got, want)
	}

	keys := runNavScript(t, buildBeneathHostOnce.host, "beneath-keys")
	wantKeys := "a-keys-moved=false s-keys-moved=true"
	if keys != wantKeys {
		t.Fatalf("a key went to the page under the sheet, or not to the sheet.\n got: %s\nwant: %s\n\n"+
			"a-keys-moved=true  → the page beneath the sheet took the keyboard.\n"+
			"s-keys-moved=false → the sheet on top did not.", keys, wantKeys)
	}
}
