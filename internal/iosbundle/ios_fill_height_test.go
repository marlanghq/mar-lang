package iosbundle

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"mar/internal/parityfixture"
)

// The iOS half of internal/jsserve/fill_height_test.go: `height fill` takes
// the height its container gives (docs/adrs/0044), on the pages of
// parityfixture.FillSource, held to the same rule Chrome is
// (parityfixture.FillMismatches).
//
// The boxes are SwiftUI's own, read by the DEBUG probe in the app
// (LayoutProbe, MAR_LAYOUT_PROBE): on iOS the layout is what VStack, HStack
// and the frames around each view make of it, not a function the runtime
// computes, so the app has to run. The phone's numbers are not Chrome's (its
// bar is shorter, its gaps and its text differ); the rule is checked in the
// room the phone measures on the fixture's reference pages.
const fillBundleID = "dev.marlang.fillcheck"

var buildFillHostOnce struct {
	sync.Once
	host *navHost
	skip string
	fail string
}

func TestHeightFillTakesWhatTheContainerGivesOnIOS(t *testing.T) {
	if testing.Short() {
		t.Skip("builds an iOS app and drives a simulator")
	}
	buildFillHostOnce.Do(func() {
		buildFillHostOnce.host, buildFillHostOnce.skip, buildFillHostOnce.fail =
			makeHost(t, parityfixture.FillSource, "FillCheck", fillBundleID)
	})
	if buildFillHostOnce.fail != "" {
		t.Fatal(buildFillHostOnce.fail)
	}
	if buildFillHostOnce.host == nil {
		t.Skip(buildFillHostOnce.skip)
	}

	boxes := runLayoutProbe(t, buildFillHostOnce.host, parityfixture.FillPages())
	for _, m := range parityfixture.FillMismatches(boxes) {
		t.Error(m)
	}
}

// runLayoutProbe launches the host with MAR_LAYOUT_PROBE naming each page
// (/c/<page>) and returns the boxes it printed: boxes[page][probe] =
// {top, height}.
func runLayoutProbe(t *testing.T, host *navHost, pages []string) map[string]map[string][2]float64 {
	t.Helper()
	_ = exec.Command("xcrun", "simctl", "terminate", host.udid, host.bundleID).Run()
	if out, err := exec.Command("xcrun", "simctl", "install", host.udid, host.appPath).CombinedOutput(); err != nil {
		t.Fatalf("simctl install: %v\n%s", err, out)
	}
	paths := make([]string, len(pages))
	for i, p := range pages {
		paths[i] = "/c/" + p
	}
	launch := exec.Command("xcrun", "simctl", "launch", "--console-pty", host.udid, host.bundleID)
	launch.Env = append(os.Environ(), "SIMCTL_CHILD_MAR_LAYOUT_PROBE="+strings.Join(paths, ","))
	stdout, err := launch.StdoutPipe()
	if err != nil {
		t.Fatalf("wiring the app's stdout: %v", err)
	}
	launch.Stderr = launch.Stdout
	if err := launch.Start(); err != nil {
		t.Fatalf("simctl launch: %v", err)
	}
	defer func() {
		_ = exec.Command("xcrun", "simctl", "terminate", host.udid, host.bundleID).Run()
		_ = launch.Process.Kill()
		_, _ = launch.Process.Wait()
	}()

	done := make(chan string, 1)
	go func() {
		var log strings.Builder
		buf := make([]byte, 4096)
		for {
			n, err := stdout.Read(buf)
			log.Write(buf[:n])
			if strings.Contains(log.String(), "[mar] LAYOUT DONE") || err != nil {
				done <- log.String()
				return
			}
		}
	}()
	var log string
	select {
	case log = <-done:
	case <-time.After(3 * time.Minute):
		t.Fatal("the app never finished the layout probe")
	}
	if !strings.Contains(log, "[mar] LAYOUT DONE") {
		t.Fatalf("the app stopped before the layout probe finished:\n%s", tailLines(log, 30))
	}

	boxes := map[string]map[string][2]float64{}
	for _, line := range strings.Split(log, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), "[mar] LAYOUT /c/")
		if !ok {
			continue
		}
		page, rest, _ := strings.Cut(rest, " ")
		at := strings.LastIndex(rest, " y=")
		if at < 0 {
			t.Fatalf("a layout line the test cannot read: %q", line)
		}
		name := rest[:at]
		var top, height float64
		for _, field := range strings.Fields(rest[at:]) {
			k, v, _ := strings.Cut(field, "=")
			f, err := strconv.ParseFloat(v, 64)
			if err != nil {
				t.Fatalf("a layout line the test cannot read: %q", line)
			}
			switch k {
			case "y":
				top = f
			case "h":
				height = f
			}
		}
		if boxes[page] == nil {
			boxes[page] = map[string][2]float64{}
		}
		boxes[page][name] = [2]float64{top, height}
	}
	for _, p := range pages {
		if len(boxes[p]) == 0 {
			t.Fatalf("the probe reported nothing for /c/%s:\n%s", p, tailLines(log, 30))
		}
	}
	return boxes
}
