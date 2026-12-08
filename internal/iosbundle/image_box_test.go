package iosbundle

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"mar/internal/parityfixture"
)

// The box an image takes on the phone is the box the web draws for it
// (parityfixture.ImageBoxes): with `size`, a frame known before the picture
// arrives, never wider than the row and keeping its shape; without, the
// picture's own width, capped and never enlarged; `width fill` spans the row
// and `height fill` takes the height offered.
func TestThePhoneImageTakesTheWebsBox(t *testing.T) {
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

	num := func(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }
	args := []string{"--image-box"}
	for _, c := range parityfixture.ImageBoxes {
		fills, avail, availH := "", "-", "-"
		if c.Fill {
			fills += "w"
		}
		if c.FillHeight {
			fills += "h"
		}
		if fills == "" {
			fills = "-"
		}
		if c.Available >= 0 {
			avail = num(c.Available)
		}
		if c.FillHeight {
			availH = num(c.AvailableHeight)
		}
		args = append(args, strings.Join([]string{
			num(c.Size[0]), num(c.Size[1]), num(c.Natural[0]), num(c.Natural[1]), fills, avail, availH,
		}, ","))
	}
	out, err := exec.Command(bin, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("driver: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != len(parityfixture.ImageBoxes) {
		t.Fatalf("%d lines, want %d:\n%s", len(lines), len(parityfixture.ImageBoxes), out)
	}
	for i, c := range parityfixture.ImageBoxes {
		var w, h float64
		if _, err := fmt.Sscanf(lines[i], "%g %g", &w, &h); err != nil {
			t.Errorf("%s: %q: %v", c.Name, lines[i], err)
			continue
		}
		if math.Round(w) != c.Want[0] || math.Round(h) != c.Want[1] {
			t.Errorf("%s: phone %gx%g, web %gx%g", c.Name, w, h, c.Want[0], c.Want[1])
		}
	}
}

// The tested function is the one the renderer lays the picture out with:
// MarUIImage puts the AsyncImage in MarImageBox, which sizes it by
// MarBuiltins.imageBox from the `size` frame, the picture's own size as the
// AsyncImage measures it, both fills and the room offered, and the picture
// takes the whole box (centered, as the web's object-position draws it)
// however large a cover picture is.
func TestThePhoneImageViewWiresTheTestedFunction(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("template", "Sources", "MarRenderer.swift"))
	if err != nil {
		t.Fatal(err)
	}
	body := string(src)
	start := strings.Index(body, "private struct MarUIImage")
	if start < 0 {
		t.Fatal("MarUIImage not found in MarRenderer.swift")
	}
	end := strings.Index(body[start:], "\n/// Reads a String attr off an image view")
	if end < 0 {
		t.Fatal("the image helpers after MarUIImage are not where this test expects them")
	}
	body = body[start : start+end]
	for _, want := range []string{
		"MarImageBox(declared: declared,",
		"fillsWidth: marFills(view, \"width\"),",
		"fillsHeight: heightGiven && marFills(view, \"height\")) {",
		"let declared = imageFrame(view)",
		"let own = picture.sizeThatFits(.unspecified)",
		"natural = (Double(own.width), Double(own.height))",
		"MarBuiltins.imageBox(",
		"natural: natural,",
		"fills: (fillsWidth, fillsHeight),",
		"offered: (proposal.width.map { Double($0) }, proposal.height.map { Double($0) }))",
		".frame(minWidth: 0, maxWidth: .infinity, minHeight: 0, maxHeight: .infinity)",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the image view no longer has %q", want)
		}
	}
}
