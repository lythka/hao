package engine

import (
	"math"
	"path/filepath"
	"testing"
)

// The values tools/hao/src/space.py gives for testdata/release.json with an empty cache:
// space.plan(r, cache='/nonexistent') -> mac_peak 23.505900886, margin 3.0, 3 files, 1355625878 bytes.
func TestPlanSpaceMatchesPython(t *testing.T) {
	r, err := LoadRelease("testdata/release.json")
	if err != nil {
		t.Fatal(err)
	}
	top, _ := filepath.Abs("../../../..")
	p, ok := PlanSpace(r, "/nonexistent", top)
	if !ok {
		t.Fatal("space-plan.json not found under", top)
	}
	if math.Abs(p.MacPeak-23.505900886) > 1e-6 || p.Margin != 3 {
		t.Errorf("peak %.9f + %.1f, want 23.505900886 + 3.0", p.MacPeak, p.Margin)
	}
	if p.FetchFiles != 3 || p.FetchBytes != 1355625878 {
		t.Errorf("to fetch %d files, %d bytes; want 3, 1355625878", p.FetchFiles, p.FetchBytes)
	}
}
