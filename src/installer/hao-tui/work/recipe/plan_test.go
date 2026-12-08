package recipe

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// What OCLP installs in the fixture: a framework it merges, a file it overwrites.
const (
	metalFramework = "System/Library/Frameworks/Metal.framework"
	metal          = metalFramework + "/Versions/A/Metal"
	overwritten    = "System/Library/PrivateFrameworks/X.framework/Resources/default.metallib"
)

// fixture is a small hao tree in a temporary folder.
type fixture struct {
	t    *testing.T
	top  string
	tree *Tree
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, top: top}
	f.write("pipeline/release-classes.json", `{"rows": {}}`)
	f.json("pipeline/targets/m.json", map[string]any{"model": "MacBookPro9,2", "board_id": "Mac-6F01561E16C75D06",
		"facts":                 map[string]any{"gpu": []string{"intel-ivb"}, "firmware": "none"},
		"oclp_hardware_profile": map[string]any{"cpu": map[string]any{"flags": []string{"AVX1.0"}, "leafs": []string{"RDRAND"}}},
		"platform_data":         map[string]any{"model_gates": true}})
	f.json("src/host-tools/oclp-hardware/profiles/m.json", map[string]any{"patchset_order": []string{"Intel Ivy Bridge"},
		"entries": []any{
			map[string]any{"destination": "/" + metalFramework, "operation": "Merge System Volume", "patch": "Metal 3802 Common"},
			map[string]any{"destination": "/" + overwritten, "operation": "Overwrite System Volume", "patch": "Metal 3802 .metallibs Tahoe"}}})
	f.json("src/host-tools/tahoe-donors/recipes/intel-donors.json", map[string]any{"system_roots": []string{"usr/tahoe"},
		"extensions_roots": []string{"System/Library/Extensions"}})
	if f.tree, err = Open(top); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) path(rel string) string { return filepath.Join(f.top, rel) }

func (f *fixture) write(rel, text string) string {
	f.t.Helper()
	p := f.path(rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
	return p
}

func (f *fixture) json(rel string, v any) string {
	f.t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		f.t.Fatal(err)
	}
	return f.write(rel, string(b))
}

// recipe writes patches/NAME/patch.json; without "requires" it applies anywhere.
func (f *fixture) recipe(name string, p map[string]any) {
	if _, ok := p["requires"]; !ok {
		if _, ok := p["applies"]; !ok && p["noapplies"] == nil {
			p["applies"] = "any"
		}
	}
	delete(p, "noapplies")
	f.json("patches/"+name+"/patch.json", p)
	f.tree.recipes, f.tree.packs = nil, nil
}

func (f *fixture) pack(name string, def map[string]any) {
	def["format"] = 1
	if def["phase"] == nil {
		def["phase"] = "installer"
	}
	f.json("packs/"+name+".json", def)
	f.tree.packs = nil
}

// row writes the row NAME for a file with BODY into the fixture's folder of rows, and returns that folder.
func (f *fixture) row(name string, body string, sha string) string {
	file := f.write("store/"+name, body)
	if sha == "" {
		sum := sha256.Sum256([]byte(body))
		sha = hex.EncodeToString(sum[:])
	}
	f.write("pipeline/inputs/common/"+name, "# fixture\n"+sha+" "+file+"\n")
	return f.path("pipeline/inputs/common")
}

func (f *fixture) plan(set, build string, o PlanOptions) (*Plan, error) {
	return f.tree.Plan(context.Background(), f.write("set.txt", set), f.path("pipeline/targets/m.json"), build, o)
}

func why(err error) string {
	var s *work.Stop
	if errors.As(err, &s) {
		return s.Why
	}
	if err != nil {
		return "not a Stop: " + err.Error()
	}
	return ""
}

func TestPlanOrderCommentsAndStages(t *testing.T) {
	f := newFixture(t)
	f.recipe("hook", map[string]any{"stage": "oclp-hook"})
	f.recipe("data", map[string]any{"stage": "post", "inputs": []string{"row_a", "row_b"}})
	f.recipe("rec", map[string]any{"stage": "recovery", "inputs": []string{"row_c"}})
	p, err := f.plan("# a set\n\ndata   # trailing note\nhook\nrec\n", "25G332", PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := p.Text(), "post data row_a row_b\noclp-hook hook\nrecovery rec row_c\n"; got != want {
		t.Errorf("plan:\n%s\nwant:\n%s", got, want)
	}
	if p, err := f.plan("", "25G332", PlanOptions{}); err != nil || len(p.Steps) != 0 {
		t.Errorf("an empty set: %v %v", p, err)
	}
}

func TestPlanAppliesByModelAndBuild(t *testing.T) {
	f := newFixture(t)
	f.recipe("only332", map[string]any{"stage": "post", "applies": map[string]any{"builds": []string{"25G332"}}})
	f.recipe("other", map[string]any{"stage": "post", "applies": map[string]any{"models": []string{"MacBookPro8,1"}}})
	p, err := f.plan("only332\nother\n", "25G332", PlanOptions{})
	if err != nil || !reflect.DeepEqual(p.Names(), []string{"only332"}) {
		t.Fatalf("%v %v", p, err)
	}
	if want := []string{"patches: other does not apply to MacBookPro9,2 25G332; skipped"}; !reflect.DeepEqual(p.Said, want) {
		t.Errorf("said %q", p.Said)
	}
	if p, err := f.plan("only332\n", "25G241", PlanOptions{}); err != nil || len(p.Steps) != 0 {
		t.Errorf("another build: %v %v", p, err)
	}
}

func TestPlanRefusesABadRecipe(t *testing.T) {
	f := newFixture(t)
	f.recipe("nostage", map[string]any{})
	f.recipe("badkey", map[string]any{"stage": "post", "applies": map[string]any{"gpu": []string{"x"}}})
	f.recipe("noapplies", map[string]any{"stage": "post", "noapplies": true})
	f.recipe("badstage", map[string]any{"stage": "s9"})
	for name, want := range map[string]string{
		"nostage":   "nostage: stage None is not one of oclp-hook, post, recovery",
		"badkey":    `badkey: applies must be "any" or an object with models and/or builds, not {'gpu': ['x']}`,
		"noapplies": `noapplies: applies must be "any" or an object with models and/or builds, not None`,
		"badstage":  "badstage: stage 's9' is not one of oclp-hook, post, recovery",
	} {
		if _, err := f.plan(name+"\n", "25G332", PlanOptions{}); why(err) != want {
			t.Errorf("%s: %q, want %q", name, why(err), want)
		}
	}
	if _, err := f.plan("missing\n", "25G332", PlanOptions{}); err == nil {
		t.Error("a recipe that is not there was planned")
	}
}

func TestPlanRefusesUnmetRequires(t *testing.T) {
	f := newFixture(t)
	req := func(over map[string]any) map[string]any {
		r := map[string]any{"os": []string{"26B131"}, "donor": []string{"25G342"}, "cpu": "any", "gpu": "any", "firmware": "any"}
		for k, v := range over {
			r[k] = v
		}
		return map[string]any{"stage": "post", "requires": r}
	}
	f.recipe("fits", req(map[string]any{"gpu": []string{"intel-ivb"}, "cpu": []string{"avx1.0", "!avx2.0"}, "firmware": []string{"none"}}))
	f.recipe("gpu", req(map[string]any{"gpu": []string{"amd-navi"}}))
	f.recipe("cpu", req(map[string]any{"cpu": []string{"avx2.0", "!rdrand"}}))
	f.recipe("chip", req(map[string]any{"firmware": []string{"t2"}}))
	if p, err := f.plan("fits\n", "26B131/25G342", PlanOptions{}); err != nil || len(p.Steps) != 1 {
		t.Fatalf("%v %v", p, err)
	}
	for set, want := range map[string]string{
		"gpu\n":  "gpu: requires not met on MacBookPro9,2 (26B131/25G342): gpu intel-ivb is not one of amd-navi",
		"cpu\n":  "cpu: requires not met on MacBookPro9,2 (26B131/25G342): cpu avx2.0 is missing; cpu rdrand is present",
		"chip\n": "chip: requires not met on MacBookPro9,2 (26B131/25G342): firmware none is not one of t2",
	} {
		if _, err := f.plan(set, "26B131/25G342", PlanOptions{}); why(err) != want {
			t.Errorf("%q, want %q", why(err), want)
		}
	}
	// without the macOS 27 build, and for another donor
	want := "fits: requires not met on MacBookPro9,2 (None/25G999): os (not given: plan OS/BUILD) is not one of 26B131; donor 25G999 is not one of 25G342"
	if _, err := f.plan("fits\n", "25G999", PlanOptions{}); why(err) != want {
		t.Errorf("%q, want %q", why(err), want)
	}
}

func optionalFixture(t *testing.T) (*fixture, string) {
	f := newFixture(t)
	f.recipe("base", map[string]any{"stage": "post", "inputs": []string{"base_row"}})
	f.recipe("seed", map[string]any{"stage": "post", "optional": "caches", "needs_any": "caches"})
	f.recipe("icons", map[string]any{"stage": "post", "optional": "caches", "inputs": []string{"icons_row"}})
	f.recipe("fonts", map[string]any{"stage": "post", "optional": "caches", "inputs": []string{"fonts_row"}})
	f.row("icons_row", "payload", "")
	return f, f.row("fonts_row", "payload", "")
}

func TestOptionalRecipes(t *testing.T) {
	const set = "base\nseed\nicons\nfonts\n"
	t.Run("present rows run", func(t *testing.T) {
		f, lock := optionalFixture(t)
		p, err := f.plan(set, "25G342", PlanOptions{Locks: []string{lock}})
		if err != nil || !reflect.DeepEqual(p.Names(), []string{"base", "seed", "icons", "fonts"}) {
			t.Fatalf("%v %v", p, err)
		}
		if want := map[string]string{"seed": "caches", "icons": "caches", "fonts": "caches"}; !reflect.DeepEqual(p.Ran, want) || len(p.Skipped) != 0 {
			t.Errorf("ran %v skipped %v", p.Ran, p.Skipped)
		}
		want := "{\n \"ran\": {\n  \"fonts\": \"caches\",\n  \"icons\": \"caches\",\n  \"seed\": \"caches\"\n },\n \"skip_optional\": [],\n \"skipped\": {}\n}\n"
		if got := string(p.Record(nil)); got != want {
			t.Errorf("record:\n%s", got)
		}
	})
	t.Run("an absent row or path skips only that recipe", func(t *testing.T) {
		f, lock := optionalFixture(t)
		os.Remove(filepath.Join(lock, "icons_row"))
		os.Remove(f.path("store/fonts_row"))
		p, err := f.plan(set, "25G342", PlanOptions{Locks: []string{lock}})
		if err != nil || !reflect.DeepEqual(p.Names(), []string{"base"}) {
			t.Fatalf("%v %v", p, err)
		}
		want := []string{
			"patches: optional icons skipped: no row icons_row in pipeline/inputs/common",
			"patches: optional fonts skipped: row fonts_row: " + f.path("store/fonts_row") + " is not there",
			"patches: optional seed skipped: no provider of optional group caches runs",
		}
		if !reflect.DeepEqual(p.Said, want) || len(p.Ran) != 0 {
			t.Errorf("said %q, ran %v", p.Said, p.Ran)
		}
	})
	t.Run("one provider keeps the consumer", func(t *testing.T) {
		f, lock := optionalFixture(t)
		os.Remove(filepath.Join(lock, "icons_row"))
		if p, err := f.plan(set, "25G342", PlanOptions{Locks: []string{lock}}); err != nil || !reflect.DeepEqual(p.Names(), []string{"base", "seed", "fonts"}) {
			t.Fatalf("%v %v", p, err)
		}
	})
	t.Run("a file that is not its sha256 stops", func(t *testing.T) {
		f, lock := optionalFixture(t)
		f.row("icons_row", "payload", strings.Repeat("0", 64))
		_, err := f.plan(set, "25G342", PlanOptions{Locks: []string{lock}})
		if want := "row icons_row: " + f.path("store/icons_row") + " is not " + strings.Repeat("0", 64) + " (a corrupted input stops, it is not skipped)"; why(err) != want {
			t.Errorf("%q", why(err))
		}
	})
	t.Run("a group left out is skipped even when its rows are there", func(t *testing.T) {
		f, lock := optionalFixture(t)
		p, err := f.plan(set, "25G342", PlanOptions{Locks: []string{lock}, Skip: []string{"caches", "none"}})
		if err != nil || !reflect.DeepEqual(p.Names(), []string{"base"}) {
			t.Fatalf("%v %v", p, err)
		}
		for _, n := range []string{"seed", "icons", "fonts"} {
			if p.Skipped[n].Reason != "group caches skipped (--skip-optional)" {
				t.Errorf("%s: %v", n, p.Skipped[n])
			}
		}
		if last := p.Said[len(p.Said)-1]; last != "patches: no patch of optional group none in set.txt" {
			t.Errorf("said %q", p.Said)
		}
	})
	t.Run("without rows nothing is looked at", func(t *testing.T) {
		f, _ := optionalFixture(t)
		os.RemoveAll(f.path("pipeline/inputs"))
		if p, err := f.plan(set, "25G342", PlanOptions{}); err != nil || len(p.Steps) != 4 {
			t.Fatalf("%v %v", p, err)
		}
	})
}

func TestOptionalFolderRowIsCheckedByContent(t *testing.T) {
	f := newFixture(t)
	f.recipe("art", map[string]any{"stage": "post", "optional": "caches", "inputs": []string{"folder_row"}})
	f.write("store/art/a", "a")
	f.write("store/art/sub/b", "b")
	// lock.py row_sha256 of that folder: a line for each entry with its mode and its sha256, link target or "dir"
	h := sha256.New()
	for _, line := range []string{"a 0644 file " + sum("a"), "sub 0755 dir", "sub/b 0644 file " + sum("b")} {
		h.Write([]byte(line + "\n"))
	}
	lock := filepath.Dir(f.write("pipeline/inputs/common/folder_row", hex.EncodeToString(h.Sum(nil))+" "+f.path("store/art")+"\n"))
	if p, err := f.plan("art\n", "25G342", PlanOptions{Locks: []string{lock}}); err != nil || len(p.Steps) != 1 {
		t.Fatalf("%v %v", p, err)
	}
	f.write("store/art/sub/b", "changed")
	if _, err := f.plan("art\n", "25G342", PlanOptions{Locks: []string{lock}}); !strings.Contains(why(err), "a corrupted input stops") {
		t.Errorf("a changed folder row: %v", err)
	}
}

func sum(s string) string {
	b := sha256.Sum256([]byte(s))
	return hex.EncodeToString(b[:])
}

func packFixture(t *testing.T) *fixture {
	f := newFixture(t)
	f.pack("base", map[string]any{"detect": map[string]any{"any_intel": true}})
	f.pack("gpu", map[string]any{"detect": map[string]any{"oclp_patchsets": []string{"Intel Ivy Bridge"}}, "phase": "live-capable"})
	f.pack("gpu-extras", map[string]any{"detect": map[string]any{"board_ids": []string{"Mac-6F01561E16C75D06"}}})
	f.pack("other", map[string]any{"detect": map[string]any{"board_ids": []string{"Mac-0000"}}})
	f.pack("trial", map[string]any{"detect": map[string]any{"board_ids": []string{"Mac-6F01561E16C75D06"}}, "opt_in": true})
	for name, pack := range map[string]string{"a": "base", "b": "gpu", "c": "other", "e": "trial", "x": "gpu-extras"} {
		f.recipe(name, map[string]any{"stage": "post", "pack": pack})
	}
	f.recipe("d", map[string]any{"stage": "post"})
	f.write("pipeline/order.txt", "# build order\nx  # first\na\nb\nc\nd\ne\n")
	return f
}

func TestPacks(t *testing.T) {
	f := packFixture(t)
	target := f.path("pipeline/targets/m.json")
	got, err := f.tree.DetectPacks(target)
	// in the order of the pack files' names: "gpu-extras.json" sorts before "gpu.json"
	if want := []string{"base", "gpu-extras", "gpu"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("detected %v (%v), want %v", got, err, want)
	}
	run := func(packs []string) []string {
		p, err := f.plan("a\nb\nc\nd\ne\n", "25G342", PlanOptions{Packs: packs})
		if err != nil {
			t.Fatal(err)
		}
		return p.Names()
	}
	if got := run(nil); !reflect.DeepEqual(got, []string{"a", "b", "c", "d", "e"}) {
		t.Errorf("without packs: %v", got)
	}
	// d is in no pack and e in an opt-in pack the set names: both run; c's pack is not selected
	if got := run([]string{"base", "gpu"}); !reflect.DeepEqual(got, []string{"a", "b", "d", "e"}) {
		t.Errorf("with packs: %v", got)
	}
	p, _ := f.plan("c\n", "25G342", PlanOptions{Packs: []string{}})
	if want := []string{"patches: c is in pack other, not selected; skipped"}; !reflect.DeepEqual(p.Said, want) {
		t.Errorf("said %q", p.Said)
	}
}

func TestGenerate(t *testing.T) {
	f := packFixture(t)
	f.recipe("b-fold", map[string]any{"stage": "post", "pack": "gpu", "variant": "fold", "replaces": "b"})
	f.recipe("rec", map[string]any{"stage": "recovery", "pack": "base"})
	f.write("pipeline/order.txt", "x\na\nb-fold\nb\nc\nd\ne\nrec\n")
	gen := func(prof map[string]any) ([]string, error) {
		return f.tree.Names(f.json("pipeline/profiles/p.json", prof))
	}
	for _, c := range []struct {
		prof map[string]any
		want []string
	}{
		{map[string]any{"target": "m"}, []string{"x", "a", "b"}},
		{map[string]any{"target": "m", "variants": []string{"fold"}}, []string{"x", "a", "b-fold"}},
		{map[string]any{"target": "m", "packs": []string{"trial"}, "recipes": []string{"d"}}, []string{"x", "a", "b", "d", "e"}},
	} {
		if got, err := gen(c.prof); err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v: %v (%v), want %v", c.prof, got, err, c.want)
		}
	}
	if _, err := gen(map[string]any{"target": "m", "packs": []string{"nope"}}); err == nil || err.Error() != "profile names unknown packs: nope" {
		t.Errorf("an unknown pack: %v", err)
	}
	if _, err := gen(map[string]any{"target": "nosuchmac"}); err == nil || err.Error() != "profile names unknown target nosuchmac (no pipeline/targets/nosuchmac.json)" {
		t.Errorf("an unknown target: %v", err)
	}
	if got := f.tree.SetPath("p"); got != f.path("pipeline/profiles/p.json") {
		t.Errorf("the set p is %s", got)
	}
	if got := f.tree.SetPath("hand"); got != f.path("pipeline/sets/hand.txt") {
		t.Errorf("the set hand is %s", got)
	}
}

func TestATargetWithoutItsOCLPProfileStops(t *testing.T) {
	f := packFixture(t)
	target := f.json("pipeline/targets/nosuchmac.json", map[string]any{"model": "X", "board_id": "Mac-0"})
	_, err := f.tree.DetectPacks(target)
	want := "target nosuchmac.json has no OCLP hardware profile (src/host-tools/oclp-hardware/profiles/nosuchmac.json): make it with src/host-tools/oclp-hardware before building"
	if err == nil || err.Error() != want {
		t.Errorf("%v", err)
	}
	f.json("src/host-tools/oclp-hardware/profiles/nosuchmac.json", map[string]any{})
	if _, err := f.tree.DetectPacks(target); err == nil || !strings.Contains(err.Error(), `has no "patchset_order" list`) {
		t.Errorf("%v", err)
	}
}

func TestRecoverySetTakesThePacksOfTheTarget(t *testing.T) {
	f := newFixture(t)
	f.pack("recovery", map[string]any{"detect": map[string]any{"any_intel": true}, "opt_in": true})
	f.pack("recovery-mbp92", map[string]any{"detect": map[string]any{"board_ids": []string{"Mac-6F01561E16C75D06"}}, "opt_in": true})
	f.recipe("rec-a", map[string]any{"stage": "recovery", "pack": "recovery"})
	f.recipe("rec-wifi", map[string]any{"stage": "recovery", "pack": "recovery-mbp92"})
	f.write("pipeline/sets/recovery.txt", "# the Recovery\nrec-wifi\nrec-a\n")
	other := f.json("pipeline/targets/other.json", map[string]any{"model": "X"})
	for target, want := range map[string]string{f.path("pipeline/targets/m.json"): "rec-wifi\nrec-a\n", other: "rec-a\n"} {
		packs, err := f.tree.RecoveryPacks(target)
		if err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(t.TempDir(), "set.txt")
		if err := f.tree.RecoverySet(packs, out); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(out); string(b) != want {
			t.Errorf("%s: %q, want %q", filepath.Base(target), b, want)
		}
	}
}
