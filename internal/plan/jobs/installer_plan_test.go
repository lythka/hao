package jobs

import (
	"slices"
	"testing"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/plan/sys"
)

// A download becomes its own layer, and the largest of a source also its source's layers that no download feeds.
func TestWhatADownloadBecomes(t *testing.T) {
	r := &engine.Release{Downloads: []engine.Download{{Row: "ipsw_27_0", Name: "Restore.ipsw", Size: 25e9}, {Row: "installer", Name: "Install.pkg", Size: 18e9},
		{Row: "kdk", Name: "KDK.dmg", Size: 1e9}, {Row: "psp_2.0.5", Name: "PSP.dmg", Size: 8e8}, {Row: "opencore_release", Name: "OC.zip", Size: 1e7},
		{Row: "python_x86_64", Name: "py.tgz", Size: 2e7}}, Bundle: &engine.Asset{File: "hao.tar", Size: 15e8}}
	p := InstallerPlan(r, engine.Data{}, true)
	for file, want := range map[string][]work.LayerID{
		"Restore.ipsw": {LayerApps, LayerKernel, LayerFrameworks}, "Install.pkg": {LayerDrivers, LayerRecovery}, "KDK.dmg": {LayerDrivers},
		"PSP.dmg": {LayerGraphics}, "OC.zip": {LayerOpenCore}, "hao.tar": {LayerRuntime, LayerCaches}, "py.tgz": nil,
	} {
		got := Becomes(p, GetStep(file))
		if slices.Sort(got); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
			t.Errorf("%s becomes %v, want %v", file, got, want)
		}
	}
	if got := Feeds(p, LayerDrivers); !slices.Equal(got, []work.StepID{GetStep("Install.pkg"), GetStep("KDK.dmg")}) {
		t.Errorf("the drivers are made of %v", got)
	}
	if got := MadeOnTarget(&engine.Release{CacheRebuild: &struct {
		SpaceBytes int64 `json:"space_bytes"`
	}{}}); !slices.Equal(got, []work.LayerID{LayerFrameworks}) {
		t.Errorf("made on the Mac: %v", got)
	}
	if MadeOnTarget(&engine.Release{}) != nil {
		t.Error("a stock cache is made on the Mac")
	}
}
