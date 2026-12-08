package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
)

func testComposition(t *testing.T) *Composition {
	t.Helper()
	r, err := engine.LoadRelease("../engine/testdata/release.json")
	if err != nil {
		t.Fatal(err)
	}
	top, _ := filepath.Abs("../../../..")
	t.Setenv("HOME", t.TempDir()) // the profile is saved under the config dir
	return NewComposition(top, r, "MacBookPro9,2")
}

func TestCompositionRules(t *testing.T) {
	k := testComposition(t)
	if !k.On["base"] || !k.On["mbp92"] || !k.On["metal-3802"] {
		t.Fatalf("the 9,2 starts with what it detects: %v", k.Chosen())
	}
	for name, want := range map[string]string{"base": "every image needs it", "dev": "bench images only", "recovery": "part of the USB installer"} {
		if why := k.Toggle(name); !strings.Contains(why, want) {
			t.Errorf("%s: %q, want %q", name, why, want)
		}
	}
	if why := k.Toggle("mbp92"); !strings.Contains(why, "one model pack") {
		t.Errorf("the only model pack stays: %q", why)
	}
	if why := k.Toggle("generic"); why != "" || k.On["mbp92"] || !k.On["generic"] {
		t.Errorf("choosing generic replaces mbp92: %q %v", why, k.Chosen())
	}
	k.Reset()
	// hao takes a Mac's packs from the Mac, not from the choice: the app must not offer a switch that does nothing
	before := k.Chosen()
	for _, p := range k.Cat.Packs {
		if p.Kind != "model" && k.Toggle(p.Name) == "" {
			t.Errorf("%s can be switched, but hao would build the same image", p.Name)
		}
	}
	if len(k.Chosen()) != len(before) {
		t.Errorf("the packs changed: %v, were %v", k.Chosen(), before)
	}
	delete(k.On, "metal-3802")
	_, deferred := k.Coverage()
	if len(deferred) != 1 || Without(deferred[0]) != "software graphics, no acceleration" {
		t.Fatalf("without Metal the graphics item is deferred: %v", deferred)
	}
}

func TestCompositionSavesAProfileHaoReads(t *testing.T) {
	k := testComposition(t)
	path, err := k.Save()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var p map[string]any
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	// detect.load: format 1, a model, packs as a list.
	if p["format"] != float64(1) || p["model"] != "MacBookPro9,2" {
		t.Fatalf("not a hao detect profile: %s", b)
	}
	if packs, ok := p["packs"].([]any); !ok || len(packs) != len(k.Chosen()) {
		t.Fatalf("packs: %v", p["packs"])
	}
}

func TestImageScreenChoosesAnotherMac(t *testing.T) {
	m := newTest(t, ScreenImage, "hao")
	m.Update(tea.WindowSizeMsg{Width: 156, Height: 41})
	run(m, m.Init())
	press(m, "m", "M", "a", "c", "B", "o", "o", "k", "A", "i", "r", "6", "enter")
	if !strings.HasPrefix(m.c.Comp.Model.ID, "MacBookAir6") {
		t.Fatalf("typing filters OCLP's table: %s", m.c.Comp.Model.ID)
	}
	out := ansi.Strip(m.Render())
	if !strings.Contains(out, "software graphics") {
		t.Error("a Haswell Air has no graphics pack yet: the screen says software graphics")
	}
	checkFrame(t, m, 156, 41, "image", ScreenImage)
}
