package engine

import (
	"math"
	"path/filepath"
	"testing"
)

// The measured image adds up to what was measured, and its words are whole.
func TestTheMeasuredImage(t *testing.T) {
	top, _ := filepath.Abs("../../../..")
	d := LoadData(top)
	s, ok := d.Sizes("MacBookPro9,2", "26B131")
	if !ok || s.Measured == "" || len(s.ToScale) != 2 {
		t.Fatal("the MacBookPro9,2 image of 26B131 has no measured layers, or says not where they come from")
	}
	gb := func(n int64) float64 { return math.Round(float64(n)/1e8) / 10 }
	if got := gb(s.Bytes()); got != 41.4 {
		t.Errorf("the image is %.1f GB", got)
	}
	// The sources' totals are the graphic's; the layers come to the same within what each was rounded to.
	sum := map[string]int64{}
	for _, l := range s.Layers {
		if l.Layer == "gfx" { // OCLP's and hao's, as its facts say
			sum["oc"] += 278
			sum["ha"] += 192
			continue
		}
		sum[l.Source] += l.MB
	}
	for _, key := range []string{"gg", "ta", "oc", "ha"} {
		src, ok := s.Source(key)
		if !ok || src.Name == "" || src.From == "" || src.Holds == "" {
			t.Errorf("%s: %+v", key, src)
		}
		if diff := math.Abs(float64(sum[key] - src.MB)); diff > 50 {
			t.Errorf("%s: the layers are %d MB, the total %d", key, sum[key], src.MB)
		}
	}
	for _, l := range s.Layers {
		if l.Name == "" || l.Line == "" || l.About == "" || l.Source != "hw" && (l.MB == 0 || l.Short == "") {
			t.Errorf("%s is not whole: %+v", l.Layer, l)
		}
	}
	if len(s.Steps) != 13 || !s.Steps[11].Seal || s.Runs.JIT == "" {
		t.Errorf("%d steps to lay it down", len(s.Steps))
	}
	if _, ok := d.Sizes("MacBookPro9,1", "26B131"); ok {
		t.Error("a model nobody measured has sizes")
	}
}
