package engine

import (
	"math"
	"path/filepath"
	"testing"
)

// The values tools/hao/src/space.py gives for testdata/release.json with an empty cache:
// space.plan(r, cache='/nonexistent') -> mac_peak 67.490724935, margin 3.0, 5 files, 45340449927 bytes.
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
	if math.Abs(p.MacPeak-67.490724935) > 1e-6 || p.Margin != 3 {
		t.Errorf("peak %.9f + %.1f, want 67.490724935 + 3.0", p.MacPeak, p.Margin)
	}
	if p.FetchFiles != 5 || p.FetchBytes != 45340449927 {
		t.Errorf("to fetch %d files, %d bytes; want 5, 45340449927", p.FetchFiles, p.FetchBytes)
	}
}
