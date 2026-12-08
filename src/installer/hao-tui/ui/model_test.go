package ui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
)

func release() *engine.Release {
	return &engine.Release{Version: "v0.0.1-beta.2", Release: "27.2.1-26B131.2", ProvenModels: []string{"MacBookPro9,2"},
		GoldenBuild: "26B131", DonorBuild: "25G342", OCLP: "fd83bda09", HaoRuntime: "497f12609b7652733d46",
		Recipes: map[string]engine.Ref{"darwin27-kernel": "b7"}, Unsigned: true,
		Downloads: []engine.Download{{Row: "kit", Size: 1_400_000_000, SHA256: "bb"}}}
}

func newModel(t *testing.T, opts ...func(*Options)) *Model {
	t.Helper()
	o := Options{Host: engine.FakeMac(), Release: release(), Runner: engine.DryRun{}, Minimum: 60 * engine.GB,
		ThisMac: engine.ThisMac{MacOS: "27.2", FreeBytes: 812 * engine.GB},
		Data:    engine.Data{Models: map[string]string{"MacBookPro9,2": "MacBook Pro (13-inch, Mid 2012)"}, MacOS: map[string]string{"26B131": "27.2.1"}, Statement: "Reduced security. hao is a developer preview."},
		Styles:  style.New(Dark, style.WithoutColor()),
		Now:     func() time.Time { return time.Date(2026, 12, 4, 15, 0, 0, 0, time.UTC) }}
	for _, f := range opts {
		f(&o)
	}
	m := New(o)
	m.Update(tea.WindowSizeMsg{Width: 156, Height: 41})
	run(m, m.Init())
	return m
}

// run executes commands the way Bubble Tea would, feeding their messages back, until none are left. Timers that
// re-arm themselves (the cursor blink, the run's clock) are dropped: a test has no wall clock to wait on.
func run(m *Model, cmd tea.Cmd) {
	queue := []tea.Cmd{cmd}
	for len(queue) > 0 {
		c := queue[0]
		queue = queue[1:]
		if c == nil {
			continue
		}
		msg := c()
		if batch, ok := msg.(tea.BatchMsg); ok {
			queue = append(queue, batch...)
			continue
		}
		if msg == nil || recurring(msg) {
			continue
		}
		_, next := m.Update(msg)
		queue = append(queue, next)
	}
}

func recurring(msg tea.Msg) bool {
	t := fmt.Sprintf("%T", msg)
	return strings.HasPrefix(t, "cursor.") || t == "spinner.TickMsg" || t == "stopwatch.TickMsg" || t == "progress.FrameMsg"
}

func press(m *Model, keys ...string) {
	for _, k := range keys {
		var msg tea.KeyPressMsg
		switch k {
		case "enter":
			msg = tea.KeyPressMsg{Code: tea.KeyEnter}
		case "esc":
			msg = tea.KeyPressMsg{Code: tea.KeyEscape}
		case "up":
			msg = tea.KeyPressMsg{Code: tea.KeyUp}
		case "down":
			msg = tea.KeyPressMsg{Code: tea.KeyDown}
		case "backspace":
			msg = tea.KeyPressMsg{Code: tea.KeyBackspace}
		case "ctrl+c":
			msg = tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
		default:
			for _, r := range k {
				_, cmd := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
				run(m, cmd)
			}
			continue
		}
		_, cmd := m.Update(msg)
		run(m, cmd)
	}
}

func screen(m *Model) string { return ansi.Strip(m.Render()) }

func TestTheWholeDryRun(t *testing.T) {
	m := newModel(t)
	if m.stage != StageMac || !strings.Contains(screen(m), "Which Mac is the installer for?") {
		t.Fatalf("first question:\n%s", screen(m))
	}
	press(m, "enter")
	if m.stage != StageDrive || m.choice.Model != "MacBookPro9,2" {
		t.Fatalf("after choosing the proven model: stage %d, %+v", m.stage, m.choice)
	}
	s := screen(m)
	for _, want := range []string{"Which USB drive?", "disk4  SanDisk Ultra 62.0 GB", "disk6  Small Stick 16.0 GB", "too small"} {
		if !strings.Contains(s, want) {
			t.Fatalf("drive question lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "APPLE SSD") {
		t.Fatalf("this Mac's own disk is offered:\n%s", s)
	}
	press(m, "down") // disk6 is refused: the selection stays on disk4
	if m.drives[m.driveSel].ID != "disk4" {
		t.Fatalf("a refused drive was selected: %s", m.drives[m.driveSel].ID)
	}
	press(m, "enter")
	if m.stage != StagePlan || !strings.Contains(screen(m), "disk4  SanDisk Ultra 62.0 GB, erased") {
		t.Fatalf("plan:\n%s", screen(m))
	}
	press(m, "enter")
	if m.erase == nil || !strings.Contains(screen(m), "Type disk4 to erase it") {
		t.Fatalf("no erase question:\n%s", screen(m))
	}
	press(m, "disk6", "enter")
	if m.erase == nil || !strings.Contains(screen(m), "type disk4 exactly") {
		t.Fatalf("the wrong name was accepted:\n%s", screen(m))
	}
	press(m, "esc")
	if m.erase != nil || m.stage != StagePlan {
		t.Fatal("esc did not go back to the plan")
	}
	press(m, "enter", "disk4", "enter")
	if m.stage != StageEnd || !m.end.OK {
		t.Fatalf("dry run did not end ready: %+v\n%s", m.end, screen(m))
	}
	for _, st := range m.steps {
		if st.state != engine.OK {
			t.Fatalf("step %s is %s", st.name, st.state)
		}
	}
	if !strings.Contains(strings.Join(m.logLines, "\n"), "would erase disk4") {
		t.Fatalf("log: %q", m.logLines)
	}
}

func TestBackKeepsTheAnswers(t *testing.T) {
	m := newModel(t)
	press(m, "enter", "enter", "esc")
	if m.stage != StageDrive || m.drives[m.driveSel].ID != "disk4" {
		t.Fatalf("back from the plan lost the drive: stage %d", m.stage)
	}
	press(m, "esc")
	if m.stage != StageMac || m.macSel != 0 {
		t.Fatal("back from the drive lost the Mac")
	}
}

func TestAnotherMacByItsModelIdentifier(t *testing.T) {
	m := newModel(t)
	press(m, "down", "enter") // Apple silicon: no "This Mac"; the release has no generic image
	if !m.typing {
		t.Fatalf("no Model Identifier field:\n%s", screen(m))
	}
	press(m, "q") // q is text while typing, not quit
	if m.other != "q" {
		t.Fatalf("q did not reach the field: %q", m.other)
	}
	press(m, "esc")
	if m.typing || m.stage != StageMac {
		t.Fatal("esc did not go back to the Mac question")
	}
	press(m, "enter", "backspace", "enter") // an empty answer is refused, with what to type
	if m.stage != StageMac || !strings.Contains(screen(m), "type the Model Identifier") {
		t.Fatalf("an empty Model Identifier was accepted:\n%s", screen(m))
	}
	_, cmd := m.Update(tea.PasteMsg{Content: "MacBookAir5,2"})
	run(m, cmd)
	press(m, "enter")
	if m.stage != StageDrive || m.choice.Kind != "other" || m.choice.Model != "MacBookAir5,2" {
		t.Fatalf("%+v", m.choice)
	}
}

func TestNoDriveSaysWhatToDo(t *testing.T) {
	m := newModel(t, func(o *Options) { o.Host = engine.FakeMac("disk6") })
	press(m, "enter")
	if !strings.Contains(screen(m), "None of these can be erased") {
		t.Fatalf("\n%s", screen(m))
	}
	press(m, "enter")
	if m.stage != StageDrive {
		t.Fatal("a refused drive went to the plan")
	}
}

func TestFlagsAnswerTheQuestions(t *testing.T) {
	m := newModel(t, func(o *Options) { o.Model, o.Disk = "MacBookPro9,2", "/dev/disk4" })
	if m.stage != StagePlan {
		t.Fatalf("--model and the disk did not reach the plan: stage %d", m.stage)
	}
}

func TestWithoutHaoNothingIsErased(t *testing.T) {
	m := newModel(t, func(o *Options) { o.Runner = engine.NoHao{} })
	press(m, "enter", "enter", "enter", "disk4", "enter")
	if m.stage != StageEnd || m.end.OK || !strings.Contains(m.end.Title, "hao is not here") {
		t.Fatalf("%+v", m.end)
	}
	if !strings.Contains(screen(m), "nothing was erased, downloaded or written") {
		t.Fatalf("\n%s", screen(m))
	}
}

func TestCtrlCBeforeErasingIs130(t *testing.T) {
	m := newModel(t)
	press(m, "ctrl+c")
	if end := m.End(); end.Code != 130 || !strings.Contains(end.Title, "nothing was erased") {
		t.Fatalf("%d %q", end.Code, end.Title)
	}
}

// Every screen fills exactly width×height cells at the review ladder and the mechanical sizes; below the
// minimum the app shows its slate instead.
func TestGeometry(t *testing.T) {
	sizes := [][2]int{{123, 70}, {123, 78}, {144, 38}, {156, 41}, {251, 70}, {251, 78}, {340, 67}, {378, 70},
		{214, 47}, {120, 36}, {80, 24}, {64, 18}, {56, 18}, {40, 12}}
	m := newModel(t)
	stages := []func(){func() {}, func() { press(m, "enter") }, func() { press(m, "enter") }, func() { press(m, "enter") },
		func() { press(m, "disk4", "enter") }}
	for i, advance := range stages {
		advance()
		for _, sz := range sizes {
			m.Update(tea.WindowSizeMsg{Width: sz[0], Height: sz[1]})
			out := m.Render()
			lines := strings.Split(out, "\n")
			if len(lines) != sz[1] {
				t.Fatalf("screen %d at %dx%d: %d rows", i, sz[0], sz[1], len(lines))
			}
			for y, l := range lines {
				if w := ansi.StringWidth(l); w != sz[0] {
					t.Fatalf("screen %d at %dx%d: row %d is %d cells: %q", i, sz[0], sz[1], y, w, ansi.Strip(l))
				}
			}
		}
	}
}
