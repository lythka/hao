package app

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
)

// Tools runs hao verify-release (the demo's recording of the real one) and shows its checks and run.end.
func TestToolsRunsVerifyRelease(t *testing.T) {
	engine.SetDemoPace(0)
	m := newTest(t, ScreenTools, "hao")
	m.Update(tea.WindowSizeMsg{Width: 156, Height: 41})
	run(m, m.Init())
	press(m, "down", "enter")
	out := ansi.Strip(m.Render())
	// Grouped by check: counts, one row per check, the files as a count with what was not checked under it.
	for _, want := range []string{"hao verify-release", "48 passed", "5 not checked", "47 files match", "2 pinned files are not downloaded",
		"(SHA256SUMS, release.json)", "recorded hao output"} {
		if !strings.Contains(out, want) {
			t.Fatalf("Tools lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "see why above") || strings.Count(out, "UNSIGNED release") != 1 {
		t.Fatalf("hao's sentence or a repeated note:\n%s", out)
	}
	press(m, "v") // every row, as it came
	if !strings.Contains(ansi.Strip(m.Render()), "windowserver_filter.dylib") {
		t.Fatal("v shows every row")
	}
}

// NetBoot finds the demo Mac's live gigabit port, and its dry run is hao's own.
func TestNetBootCableAndDryRun(t *testing.T) {
	engine.SetDemoPace(0)
	m := newTest(t, ScreenNetBoot, "hao")
	m.Update(tea.WindowSizeMsg{Width: 156, Height: 41})
	run(m, m.Init())
	press(m, "d")
	out := ansi.Strip(m.Render())
	for _, want := range []string{"Thunderbolt Ethernet Slot 1", "1000baseT", "MacBookPro9,2", "not yet tested on hardware",
		"hao create-installer --netboot", "dry run: nothing was prepared or served"} {
		if !strings.Contains(out, want) {
			t.Fatalf("NetBoot lacks %q:\n%s", want, out)
		}
	}
}
