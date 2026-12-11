package kit

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/engine/recipe"
	"github.com/lythka/hao/internal/engine/schema3"
	"github.com/lythka/hao/internal/image/assemble"
	"github.com/lythka/hao/internal/image/kit/files"
	"github.com/lythka/hao/internal/image/place"
	"github.com/lythka/hao/internal/plan/jobs"
)

func TestEmitSchema3PlanFromRepoTree(t *testing.T) {
	top, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "schema3-plan.json")
	m := &maker{
		Config: Config{Top: top},
		a:      assembly{Golden: "26B131", Donor: "25G342"},
		target: func() target {
			var tgt target
			tgt.Model = "MacBookPro9,2"
			tgt.Facts.GPU = []string{"intel-ivb"}
			tgt.Facts.Firmware = "none"
			return tgt
		}(),
		plan: &recipe.Plan{
			Steps: []recipe.Step{
				{Name: "darwin27-kernel", Stage: "oclp-hook"},
				{Name: "golden-gate-hd4000-planes", Stage: "oclp-hook"},
				{Name: "hao-opencore", Stage: "post"},
			},
		},
	}
	if err := m.emitSchema3Plan(out); err != nil {
		t.Fatalf("emitSchema3Plan: %v", err)
	}
	loaded, err := schema3.ReadPlanFile(out)
	if err != nil {
		t.Fatalf("ReadPlanFile: %v", err)
	}
	if len(loaded.Selected) == 0 {
		t.Fatalf("expected non-empty schema3 plan")
	}
	found := map[string]bool{}
	for _, e := range loaded.Selected {
		found[e.Patch.ID] = true
	}
	for _, id := range []string{"darwin27-kernel", "hd4000-planes", "hao-opencore"} {
		if !found[id] {
			t.Errorf("expected patch %q in emitted schema3 plan (got %v)", id, found)
		}
	}
}

func TestRealKitMakeAndRender(t *testing.T) {
	top := os.Getenv("HAO_REAL_KIT_TOP")
	if top == "" {
		t.Skip("set HAO_REAL_KIT_TOP to verify full kit.Make + assemble.ReadKit + CheckKit")
	}
	asmName := os.Getenv("HAO_REAL_KIT_ASSEMBLY")
	if asmName == "" {
		asmName = "generic-26B131"
	}
	rows, err := place.OpenTree(top, asmName)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "kit")
	asmPath := filepath.Join(top, "release", "assemblies", asmName+".json")
	allPatches, err := schema3.Discover(filepath.Join(top, "patches"))
	if err != nil {
		t.Fatal(err)
	}
	digests := map[string]string{}
	for _, p := range allPatches {
		digests[p.ID] = strings.Repeat("a", 64)
	}
	digests["golden-gate-hd4000-planes"] = strings.Repeat("a", 64)
	plan := work.Plan{Layers: []work.Layer{{ID: "kit"}}, Steps: []work.Step{{ID: jobs.StepKit, Layer: "kit"}}}
	task := jobs.Begin(t.Context(), plan, func(r *jobs.Run) error {
		return r.Step(jobs.StepKit, func(ctx context.Context, rep *work.Report) error {
			return Make(ctx, rep, Config{
				Top:      top,
				Assembly: asmPath,
				Rows:     rows,
				Digests:  digests,
				Edits:    recipe.SpecEdits{},
				Out:      out,
			})
		})
	})
	for range task.Events() {
	}
	if err := task.Wait(); err != nil {
		t.Fatalf("kit.Make: %v", err)
	}
	if err := files.CheckKit(out, false)(t.Context(), nil); err != nil {
		t.Fatalf("files.CheckKit: %v", err)
	}
	k, err := assemble.ReadKit(out)
	if err != nil {
		t.Fatalf("assemble.ReadKit: %v", err)
	}
	cfg, err := k.Render(assemble.Rendering{Local: filepath.Join(t.TempDir(), "local"), NoCryptexCache: true})
	if err != nil {
		t.Fatalf("kit.Render: %v", err)
	}
	if cfg.Schema3 == nil || cfg.Schema3.Plan == "" {
		t.Fatalf("rendered kit.json missing schema3 plan")
	}
	for _, want := range []string{"windowserver_filter_shim", "corespotlight_compat_shim", "hao_app"} {
		if p := cfg.Schema3.Artifacts[want]; p == "" {
			t.Errorf("missing staged schema3 artifact %q in %v", want, cfg.Schema3.Artifacts)
		} else if _, err := os.Stat(p); err != nil {
			t.Errorf("staged schema3 artifact %q (%s): %v", want, p, err)
		}
	}
	if cfg.Schema3.RepoRoot == "" {
		t.Errorf("missing staged schema3 repo_root")
	}
	aplan, err := (&assemble.Build{Config: cfg, Runner: assemble.System{}, CheckKit: assemble.Unchecked("proof"), VolGroup: "/bin/true"}).Plan()
	if err != nil {
		t.Fatalf("assemble.Build.Plan: %v", err)
	}
	for _, s := range aplan.Steps {
		t.Logf("assemble step: [%s] %s (%s)", s.Layer, s.ID, s.Name)
	}
}
