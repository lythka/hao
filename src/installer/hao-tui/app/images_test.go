package app

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
)

// Tab and shift+tab on every screen: from the sidebar through each of the screen's panes and back to the sidebar,
// both ways round.
func TestTabCyclesPanes(t *testing.T) {
	for scr := ScreenHome; scr <= ScreenSettings; scr++ {
		m := newTest(t, scr, "hao")
		m.Update(tea.WindowSizeMsg{Width: 156, Height: 41})
		run(m, m.Init())
		if m.screens[scr].Typing() {
			continue // a field has the keys: tab is the field's
		}
		n := 1
		p, ok := m.screens[scr].(Panes)
		if ok {
			n = p.Panes()
		}
		m.inMain = false
		for i := 0; i < n; i++ {
			press(m, "tab")
			if !m.inMain || (ok && p.Pane() != i) {
				t.Fatalf("screen %d: tab %d: main %v pane %d", scr, i+1, m.inMain, p.Pane())
			}
		}
		press(m, "tab")
		if m.inMain {
			t.Fatalf("screen %d: tab past the last pane returns to the sidebar", scr)
		}
		for i := n - 1; i >= 0; i-- {
			press(m, "shift+tab")
			if !m.inMain || (ok && p.Pane() != i) {
				t.Fatalf("screen %d: shift+tab to pane %d: main %v", scr, i, m.inMain)
			}
		}
		press(m, "shift+tab")
		if m.inMain || m.active != scr {
			t.Fatalf("screen %d: shift+tab before the first pane returns to the sidebar, on the same screen (%d)", scr, m.active)
		}
	}
}

// A shelf over temporary folders: one bundle the app built, one the CLI made, one record whose folder is gone.
func testShelf(t *testing.T, m *Model) (home string) {
	t.Helper()
	home = t.TempDir()
	root := filepath.Join(home, "hao-images")
	mk := func(name string) string {
		d := filepath.Join(root, name)
		_ = os.MkdirAll(d, 0o755)
		_ = os.WriteFile(filepath.Join(d, "IMAGE"), []byte("format=ssdstream1\nmodel=MacBookPro9,2\nmacos_build=26B131\n"), 0o644)
		_ = os.WriteFile(filepath.Join(d, "stream.000"), make([]byte, 4096), 0o644)
		return d
	}
	m.c.Shelf = &Shelf{Dir: t.TempDir(), Home: home, Roots: func() []engine.Where { return nil }}
	_ = m.c.Shelf.Put(engine.ImageRec{Name: "dev-MacBookPro9.2-26B131", Path: mk("dev-MacBookPro9.2-26B131"), Dev: true,
		Model: "MacBookPro9,2", Packs: []string{"base", "dev"}})
	mk("macOS27-26B131-mbp92")
	_ = m.c.Shelf.Put(engine.ImageRec{Name: "gone", Path: filepath.Join(root, "gone")})
	return home
}

func TestImagesListsTheShelf(t *testing.T) {
	m := newTest(t, ScreenImages, "hao")
	testShelf(t, m)
	run(m, m.Init())
	for _, sz := range [][2]int{{80, 24}, {120, 36}, {156, 41}, {214, 47}} {
		m.Update(tea.WindowSizeMsg{Width: sz[0], Height: sz[1]})
		im := m.screens[ScreenImages].(*Images)
		im.read = false
		run(m, im.scan(m.c))
		checkFrame(t, m, sz[0], sz[1], "images", ScreenImages)
		dump(t, m, fmt.Sprintf("test-images-%dx%d", sz[0], sz[1]), sz[0], sz[1])
		screen := ansi.Strip(m.Render())
		for _, want := range []string{"dev-MacBookPro9.2-26B131", "macOS27-26B131-mbp92", "gone", "missing"} {
			if sz[0] >= 120 && !strings.Contains(screen, want) {
				t.Fatalf("%dx%d: %q not shown:\n%s", sz[0], sz[1], want, screen)
			}
		}
	}
}

func TestImagesDropsAStaleScan(t *testing.T) {
	m := newTest(t, ScreenImages, "hao")
	im := m.screens[ScreenImages].(*Images)
	im.gen = 5
	im.Update(m.c, imagesMsg{gen: 4, list: []engine.Image{{ImageRec: engine.ImageRec{Name: "old"}}}})
	if len(im.list) != 0 {
		t.Fatal("a scan older than the last one asked for is dropped")
	}
	im.Update(m.c, imagesMsg{gen: 5, list: []engine.Image{{ImageRec: engine.ImageRec{Name: "new"}}}})
	if len(im.list) != 1 || im.list[0].Name != "new" {
		t.Fatal("the latest scan is taken")
	}
}

// feed gives the build its events as hao would, then reads them.
func feed(m *Model, im *Images, evs ...engine.Ev) {
	for _, e := range evs {
		if e.Name() == "run.end" {
			im.run.End = e
		} else {
			im.run.Evs = append(im.run.Evs, e)
		}
		run(m, im.absorb(m.c))
	}
}

func TestBuildLightsTheLayers(t *testing.T) {
	m := newTest(t, ScreenImages, "hao")
	m.Update(tea.WindowSizeMsg{Width: 156, Height: 41})
	im := m.screens[ScreenImages].(*Images)
	im.job = buildJob{name: "dev-a"}
	im.run, im.kind = &HaoRun{ID: 1, Started: m.c.Now(), Hide: hideBuildEvents}, "build"
	im.steps, im.layer, im.rise = make([]engine.State, len(buildSteps)), -1, NewSpring(float64(len(imageLayers)))
	feed(m, im, engine.NewEv("step.start", "step", buildSteps[0], "index", 1, "of", 4),
		engine.NewEv("step.start", "step", buildSteps[1], "index", 2, "of", 4),
		engine.Ev{"ev": "text", "text": "STEP layout"}, engine.Ev{"ev": "text", "text": "mkfs output"},
		engine.Ev{"ev": "text", "text": "STEP golden-system"}, engine.Ev{"ev": "text", "text": "STEP group-volumes"})
	if im.steps[0] != engine.OK || im.steps[1] != engine.Active {
		t.Fatalf("steps %v", im.steps)
	}
	if im.layer != layerIndex("group-volumes") || im.laid != 2 {
		t.Fatalf("layer %d laid %d", im.layer, im.laid)
	}
	checkFrame(t, m, 156, 41, "build", ScreenImages)
	for _, sz := range [][2]int{{80, 24}, {120, 36}, {156, 41}, {214, 47}} {
		dump(t, m, fmt.Sprintf("test-build-%dx%d", sz[0], sz[1]), sz[0], sz[1])
	}
	m.Update(tea.WindowSizeMsg{Width: 156, Height: 41})
	if s := ansi.Strip(m.Render()); !strings.Contains(s, "now: group-volumes") || !strings.Contains(s, "efi-bundle") ||
		strings.Contains(s, "STEP layout") || !strings.Contains(s, "mkfs output") {
		t.Fatalf("the build view names the layer and shows the stack:\n%s", s)
	}
	// It fails in the snapshot: that layer is marked, the step fails.
	feed(m, im, engine.Ev{"ev": "text", "text": "STEP snapshot"}, engine.Ev{"ev": "run.end", "ok": false, "what": "bless failed"})
	if !im.failed || im.layer != layerIndex("snapshot") || im.steps[1] != engine.Fail {
		t.Fatalf("failed %v layer %d steps %v", im.failed, im.layer, im.steps)
	}
	checkFrame(t, m, 156, 41, "build-failed", ScreenImages)
	dump(t, m, "test-build-failed-156x41", 156, 41)
	run(m, im.absorb(m.c)) // hao's channel closing after its run.end reads nothing twice
	_, cmd := m.Update(haoDoneMsg{id: im.run.ID})
	run(m, cmd)
	if !im.failed || im.steps[1] != engine.Fail {
		t.Fatal("the end is read once")
	}
}

func TestRebuildReplacesTheImage(t *testing.T) {
	m := newTest(t, ScreenImages, "hao")
	m.c.Demo = false
	home := testShelf(t, m)
	root := filepath.Join(home, "hao-images")
	final := filepath.Join(root, "dev-MacBookPro9.2-26B131")
	made := final + ".new"
	_ = os.MkdirAll(made, 0o755)
	_ = os.WriteFile(filepath.Join(made, "IMAGE"), []byte("format=ssdstream1\nmodel=MacBookPro9,2\n"), 0o644)
	_ = os.WriteFile(filepath.Join(made, "stream.000"), []byte("new"), 0o644)
	im := m.screens[ScreenImages].(*Images)
	im.job = buildJob{name: "dev-MacBookPro9.2-26B131", root: root, final: final, made: made, replace: true,
		rec: engine.ImageRec{Name: "dev-MacBookPro9.2-26B131", Dev: true}}
	im.run, im.kind = &HaoRun{ID: 1, Started: m.c.Now()}, "build"
	im.steps, im.layer = make([]engine.State, len(buildSteps)), -1
	feed(m, im, engine.Ev{"ev": "run.end", "ok": true, "text": "image bundle made", "bundle": made})
	if b, _ := os.ReadFile(filepath.Join(final, "stream.000")); string(b) != "new" {
		t.Fatalf("the new image takes the name: %q", b)
	}
	for _, gone := range []string{made, final + ".old"} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("%s is left behind", gone)
		}
	}
	x := m.c.Shelf.Index()
	rec := x.Find(final)
	if rec == nil || rec.Built.IsZero() || !rec.Dev {
		t.Fatalf("the list records the rebuild: %+v", rec)
	}
}

func TestNetBootAnswersTheCode(t *testing.T) {
	m := newTest(t, ScreenNetBoot, "hao")
	m.Update(tea.WindowSizeMsg{Width: 156, Height: 41})
	n := m.screens[ScreenNetBoot].(*NetBoot)
	var in bytes.Buffer
	n.run, n.serve, n.in = &HaoRun{ID: 1, Started: m.c.Now()}, true, nopWriter{&in}
	n.run.Evs = []engine.Ev{{"ev": "text", "text": "  The MacBook Pro asks for macOS 27. Its screen shows a code. If the code is"},
		{"ev": "text", "text": ""}, {"ev": "text", "text": "        482 913"}}
	n.absorb()
	if n.code != "482 913" || n.who != "The MacBook Pro" {
		t.Fatalf("code %q who %q", n.code, n.who)
	}
	checkFrame(t, m, 156, 41, "netboot-code", ScreenNetBoot)
	dump(t, m, "test-netboot-code-156x41", 156, 41)
	if !strings.Contains(ansi.Strip(m.Render()), "482 913") {
		t.Fatal("the code is on the screen")
	}
	press(m, "y")
	if in.String() != "yes\n" || n.code != "" {
		t.Fatalf("y answers yes on the server's input: %q, code %q", in.String(), n.code)
	}
}

type nopWriter struct{ *bytes.Buffer }

// dump writes the frame to $HAO_FRAMES/NAME.ansi when that folder is given: test frames for review, from events the
// test feeds (not a recording of a real run).
func dump(t *testing.T, m *Model, name string, w, h int) {
	t.Helper()
	dir := os.Getenv("HAO_FRAMES")
	if dir == "" {
		return
	}
	m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	if err := os.WriteFile(filepath.Join(dir, name+".ansi"), []byte(m.Render()+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (nopWriter) Close() error { return nil }
