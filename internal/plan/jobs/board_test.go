package jobs

import (
	"github.com/lythka/hao/internal/core/work"
	"testing"
	"time"
)

// A step that counts libraries has a unit and no speed in bytes.
func TestAStepThatCountsLibraries(t *testing.T) {
	at := time.Unix(1000, 0)
	b := &Board{}
	b.Apply(work.Began{Plan: work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: "s", Layer: "l"}}}, At: at})
	b.Apply(work.Start{Step: "s", At: at})
	for i := range 5 {
		b.Apply(work.Progress{Step: "s", Phase: "arranging libraries", Done: int64(i * 100), Total: 3400, Unit: "libraries", Fraction: 0.1, At: at.Add(time.Duration(i) * time.Second)})
	}
	if v := b.steps["s"]; v.Unit != "libraries" || v.Rate != 0 || v.Done != 400 {
		t.Errorf("%+v", v)
	}
	b.Apply(work.Progress{Step: "s", Phase: "writing", Done: 1, Total: 10, At: at.Add(9 * time.Second)})
	if v := b.steps["s"]; v.Unit != "" {
		t.Errorf("the unit stays after its phase: %+v", v)
	}
}
