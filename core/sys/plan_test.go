package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testRelease() *Release {
	return &Release{Version: "v0.0.1-beta.2", Release: "27.2.1-26B131.2", ProvenModels: []string{"MacBookPro9,2"},
		GoldenBuild: "26B131", DonorBuild: "25G342", OCLP: "fd83bda09", HaoRuntime: "497f12609b7652733d46",
		Recipes: fixtureRecipes(114), MadeOnMac: []MadeOnMac{{Row: "golden_gate_userspace"}, {Row: "x"}},
		Downloads: []Download{{Row: "py", Size: 24_837_706, SHA256: "aa"}, {Row: "kit", Size: 1_400_000_000, SHA256: "bb"}},
		Profiles:  map[string]map[string]any{"generic-v0.0.1": {"target": "generic"}, "beta": {"target": "mbp92"}}}
}

func testData() Data {
	d := Data{Models: map[string]string{"MacBookPro9,2": "MacBook Pro (13-inch, Mid 2012)"}, MacOS: map[string]string{"26B131": "27.2.1"}}
	d.Weights.Rows, d.Weights.Default, d.Weights.Kit, d.Weights.Write = map[string]float64{"golden_gate_userspace": 30}, 2, 6, 8
	return d
}

func TestMacChoicesFollowThePythonOrder(t *testing.T) {
	got := MacChoices(testRelease(), testData(), ThisMac{Intel: true})
	var kinds []string
	for _, c := range got {
		kinds = append(kinds, c.Kind)
	}
	if strings.Join(kinds, ",") != "model,detect,generic,other" || got[0].Label != "MacBook Pro (13-inch, Mid 2012) · MacBookPro9,2" {
		t.Fatalf("%+v", got)
	}
	if got := MacChoices(testRelease(), testData(), ThisMac{}); got[1].Kind != "generic" {
		t.Fatalf("this Mac offered on Apple silicon: %+v", got)
	}
}

func TestPlanRows(t *testing.T) {
	cache := t.TempDir()
	os.MkdirAll(filepath.Join(cache, "sha256"), 0o755)
	os.WriteFile(filepath.Join(cache, "sha256", "aa"), make([]byte, 24_837_706), 0o644)
	r, d := testRelease(), testData()
	rows := Plan(r, d, MacChoices(r, d, ThisMac{})[0], Drive{ID: "disk4", Media: "SanDisk Ultra", Bytes: 62 * GB}, cache)
	want := map[string]string{
		"For":      "MacBook Pro (13-inch, Mid 2012) · MacBookPro9,2   proven",
		"macOS":    "27.2.1 (26B131)",
		"Intel":    "drivers from macOS Tahoe 25G342 · OCLP graphics, Wi-Fi, audio",
		"ARM apps": "hao-runtime 497f126 runs them on the Intel CPU",
		"Fixes":    "114, each one listed by hao explain",
		"Drive":    "disk4  SanDisk Ultra 62.0 GB, erased",
		"Download": "1 file, 1.4 GB, checked against the release",
		"Time":     "about 45 minutes after the downloads; safe to walk away, with the lid open",
	}
	for _, row := range rows {
		if want[row.Label] != row.Value {
			t.Errorf("%s: got %q, want %q", row.Label, row.Value, want[row.Label])
		}
		delete(want, row.Label)
	}
	if len(want) > 0 {
		t.Errorf("missing rows: %v", want)
	}
}

// fixtureRecipes is a release's recipe table with N recipes.
func fixtureRecipes(n int) map[string]Ref {
	m := map[string]Ref{}
	for i := range n {
		m[fmt.Sprintf("recipe-%03d", i)] = Ref(fmt.Sprintf("%064x", i))
	}
	return m
}

// A release as pipeline/release-cut writes it (trimmed: three recipes, two of each list) loads, and its plan counts
// one fix per recipe, as builder.recipes_by_pack does.
func TestARealReleaseLoads(t *testing.T) {
	r, err := LoadRelease(filepath.Join("testdata", "release.json"))
	if err != nil {
		t.Fatal(err)
	}
	if r.Version == "" || r.GoldenBuild != "26B131" || len(r.Downloads) == 0 {
		t.Fatalf("%+v", r)
	}
	if n := r.Fixes(Choice{Kind: "model", Model: "MacBookPro9,2"}); n != 3 {
		t.Fatalf("fixes: %d", n)
	}
	if n := r.Fixes(Choice{Kind: "generic", Model: "generic"}); n != 3 {
		t.Fatalf("generic fixes: %d", n)
	}
}
