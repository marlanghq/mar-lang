package iosbundle

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A UI.confirm sends one message per action, as on the web: the confirm
// button onConfirm; the Cancel button, a tap outside or a swipe down
// onCancel; nothing once the program has taken the dialog away. SwiftUI
// reports a button twice, its action and then the write of false to
// isPresented that every way out of the dialog makes, so the renderer hands
// both to MarConfirmShowing, which sends the first answer of a showing.
//
// The showings below are what SwiftUI reports, in the order the renderer
// passes it on: a button's action, then the dismissal, which the renderer
// answers a turn later so that a button run in the same turn comes first.
func TestAConfirmDialogSendsOneMessagePerAction(t *testing.T) {
	swiftc, err := exec.LookPath("swiftc")
	if err != nil {
		t.Skip("swiftc is not installed")
	}
	if testing.Short() {
		t.Skip("compiles the Swift core; not for -short")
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

	cases := []struct{ showing, sent string }{
		// The confirm button: onConfirm, and not the onCancel of the
		// dismissal that follows it.
		{"confirm,dismiss", "Confirmed"},
		// The Cancel button: onCancel once, not twice.
		{"cancel,dismiss", "Cancelled"},
		// A tap outside, a swipe down: the dismissal alone is onCancel.
		{"dismiss", "Cancelled"},
		// A second tap reaching a button before the dialog is gone.
		{"confirm,confirm,dismiss", "Confirmed"},
		{"confirm,cancel,dismiss", "Confirmed"},
		// The program took the dialog away (the onConfirm it answered
		// removed it, or something else did): taking it down is no answer.
		{"confirm,withdraw,dismiss", "Confirmed"},
		{"withdraw,dismiss", "-"},
	}
	args := []string{"--confirm"}
	for _, c := range cases {
		args = append(args, c.showing)
	}
	out, err := exec.Command(bin, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("driver: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != len(cases) {
		t.Fatalf("%d answers for %d showings:\n%s", len(lines), len(cases), out)
	}
	for i, c := range cases {
		if want := c.showing + " " + c.sent; lines[i] != want {
			t.Errorf("SwiftUI reports %s: the phone sends %q, want %q", c.showing,
				strings.TrimPrefix(lines[i], c.showing+" "), c.sent)
		}
	}
}

// MarUIConfirmDialog hands everything SwiftUI reports to its showing, and
// sends nothing on its own: the buttons answer, the isPresented write
// answers onCancel a turn later, and the dialog leaving the view withdraws
// the showing. The view imports SwiftUI, which the core tests do not
// compile, so this reads its source.
func TestTheConfirmDialogAnswersThroughItsShowing(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("template", "Sources", "MarRenderer.swift"))
	if err != nil {
		t.Fatal(err)
	}
	body, ok := swiftStructBody(string(src), "MarUIConfirmDialog")
	if !ok {
		t.Fatal("MarUIConfirmDialog not found in MarRenderer.swift")
	}
	for _, want := range []string{
		"@State private var showing = MarConfirmShowing()",
		"let showing = showing",
		`marConfirmAnswer(showing, attrValue(view, "onConfirm"), dispatch)`,
		`marConfirmAnswer(showing, attrValue(view, "onCancel"), dispatch)`,
		"Task { @MainActor in\n                                marConfirmAnswer(showing, onCancel, dispatch)",
		".onDisappear { showing.withdraw() }",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("MarUIConfirmDialog does not have %q", want)
		}
	}
	// No message leaves the dialog except through marConfirmAnswer.
	if m := regexp.MustCompile(`(?m)^\s*dispatch\(`).FindString(body); m != "" {
		t.Errorf("MarUIConfirmDialog dispatches on its own (%q): a message that skips the showing can be a second one", strings.TrimSpace(m))
	}
}
