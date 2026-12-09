package installer

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// A checkout's order needs no release: its plan is the kit, the assembly and the bundle, and it names the assembly's Mac.
func TestCheckoutOrder(t *testing.T) {
	top, err := filepath.Abs("../../../../..")
	if err != nil {
		t.Fatal(err)
	}
	o, err := Hao{Top: top, Host: engine.System{}}.CheckoutOrder("mbp92-26B131-beta-v0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if !o.Checkout() || o.Model() != "MacBookPro9,2" || o.Release.GoldenBuild != "26B131" || o.Release.DonorBuild != "25G342" {
		t.Fatalf("order: model %s, release %+v", o.Model(), o.Release)
	}
	var ids []work.StepID
	for _, s := range o.ImagePlan("x", false).Steps {
		ids = append(ids, s.ID)
	}
	if len(ids) != 4 || ids[0] != work.StepKit || ids[1] != StepAssembleImage || ids[3] != StepVerifyImage {
		t.Fatalf("plan: %v", ids)
	}
	d, err := manifestDigests(top)
	if err != nil || len(d["darwin27-kernel"]) != 12 || len(d["hao-runtime-fold-catalog"]) != 12 {
		t.Fatalf("digests from docs/MANIFEST.md: %v %v", len(d), err)
	}
	if _, err := (Hao{Top: top}).CheckoutOrder("no-such-assembly"); err == nil {
		t.Fatal("an assembly that is not there is refused")
	}
}

// TestCheckoutKit makes the kit of HAO_CHECKOUT_ASSEMBLY from this checkout into the new folder HAO_CHECKOUT_KIT: the build's
// first step, as the user, without the administrator the assembly needs.
func TestCheckoutKit(t *testing.T) {
	out, name := os.Getenv("HAO_CHECKOUT_KIT"), os.Getenv("HAO_CHECKOUT_ASSEMBLY")
	if out == "" || name == "" {
		t.Skip("HAO_CHECKOUT_KIT and HAO_CHECKOUT_ASSEMBLY name no kit to make")
	}
	top, _ := filepath.Abs("../../../../..")
	o, err := Hao{Top: top, Host: engine.System{}}.CheckoutOrder(name)
	if err != nil {
		t.Fatal(err)
	}
	ij := &imageJob{job: &job{Order: o, dir: out}}
	plan := work.Plan{Layers: []work.Layer{{ID: "prepare"}}, Steps: []work.Step{{ID: work.StepKit, Layer: "prepare"}}}
	t0 := time.Now()
	job := work.Begin(t.Context(), plan, func(r *work.Run) error { ij.run = r; return r.Step(work.StepKit, ij.stageCheckoutKit) })
	for batch := range job.Events() {
		for _, ev := range batch {
			if l, ok := ev.(work.Line); ok {
				t.Log(l.Text)
			}
		}
	}
	if err := job.Wait(); err != nil {
		t.Fatal(err)
	}
	t.Logf("kit of %s in %s: %.0f s", name, ij.share(), time.Since(t0).Seconds())
}
