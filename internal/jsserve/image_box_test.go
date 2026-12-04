package jsserve

import (
	"os"
	"strings"
	"testing"
)

// The browser draws an image's box from six CSS facts, and the boxes in
// parityfixture.ImageBoxes, which the phone is held to
// (internal/iosbundle/image_box_test.go), were measured in Chrome from them:
//
//   - without `size` the picture shows at its own width (fit-content keeps a
//     column from stretching it), never wider than the row (max-width), with
//     its height following its shape (height auto);
//   - `width fill` spans the row;
//   - `size` is a width plus an aspect-ratio with no `auto`, so the frame is
//     there before the file arrives and keeps its shape when it shrinks;
//   - under `width fill` the frame takes the row's width, not its own;
//   - `height fill` grows the image into the height a column or a
//     navigation body has left (flex grow from 0, never below its own box:
//     ADR 0044), and without `size` the browser then works its width out
//     from that height;
//   - in a section row the image sizes its content box and has no 22px
//     floor, so the row's 10px of padding goes around the picture instead of
//     coming out of it under the page's global border-box.
//
// And one that keeps a frame when the file fails: the image draws no alt
// text (font-size 0), which the browser would lay out inside it, growing a
// 64x64 frame to 64x125 and moving the page.
//
// A change to any of them changes the boxes, and the phone with them.
func TestTheBrowserImageDrawsTheSharedBox(t *testing.T) {
	src, err := os.ReadFile("runtime.js")
	if err != nil {
		t.Fatal(err)
	}
	rt := string(src)

	start := strings.Index(rt, "'.mar-image {',")
	if start < 0 {
		t.Fatal("the .mar-image rule is not in runtime.js")
	}
	end := strings.Index(rt[start:], "'}',")
	if end < 0 {
		t.Fatal("the .mar-image rule does not close where this test expects")
	}
	rule := rt[start : start+end]
	for _, want := range []string{"width: fit-content;", "max-width: 100%;", "height: auto;", "font-size: 0;"} {
		if !strings.Contains(rule, want) {
			t.Errorf(".mar-image no longer has %q", want)
		}
	}
	if !strings.Contains(rt, "'.mar-image.mar-w-fill { width: 100%; }',") {
		t.Error("an image with `width fill` no longer spans the row")
	}
	if !strings.Contains(rt, "'.mar-vstack > .mar-h-fill,',\n      '.mar-nav-body > .mar-h-fill,',") ||
		!strings.Contains(rt, "'.mar-centered > .mar-h-fill { flex: 1 1 0; min-height: min-content; }',") {
		t.Error("`height fill` in a column or a navigation body no longer grows into the height left")
	}
	if !strings.Contains(rt, "'.mar-section-body > .mar-image { box-sizing: content-box; min-height: 0; }',") {
		t.Error("an image in a section row pays for the row's padding again: size (px 64) (px 64) draws 64x44")
	}

	start = strings.Index(rt, "function applyImageAttrs(node, view) {")
	if start < 0 {
		t.Fatal("applyImageAttrs is not in runtime.js")
	}
	end = strings.Index(rt[start:], "\n  }\n")
	if end < 0 {
		t.Fatal("applyImageAttrs does not close where this test expects")
	}
	fn := rt[start : start+end]
	for _, want := range []string{
		"if (w > 0 && h > 0) {",
		"if (!(fw && fw.unit === 'fill')) node.style.width = w + 'px';",
		"node.style.aspectRatio = w + ' / ' + h;",
	} {
		if !strings.Contains(fn, want) {
			t.Errorf("applyImageAttrs no longer has %q", want)
		}
	}
	if strings.Contains(fn, "node.style.height") {
		t.Error("applyImageAttrs sets a height: a frame with a fixed height does not keep its shape when it shrinks")
	}
}
