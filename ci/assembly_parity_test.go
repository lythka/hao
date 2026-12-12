package ci_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lythka/hao/core/artifact"
	_ "github.com/lythka/hao/internal/register"
	"github.com/lythka/hao/plan/kit"
	"github.com/lythka/hao/plan/recipe"
	"github.com/lythka/hao/plan/schema3"
)

type frozenStep struct {
	Name   string   `json:"name"`
	Stage  string   `json:"stage"`
	Inputs []string `json:"inputs,omitempty"`
}

type frozenAssembly struct {
	Name          string       `json:"name"`
	Target        string       `json:"target"`
	PatchSet      string       `json:"patch_set"`
	GoldenBuild   string       `json:"golden_build"`
	DonorBuild    string       `json:"donor_build"`
	SizeBytes     int64        `json:"size_bytes"`
	CacheHook     string       `json:"cache_rebuild_hook,omitempty"`
	RequiredRows  []string     `json:"required_rows"`
	Steps         []frozenStep `json:"steps"`
	OptionalRan   []string     `json:"optional_ran,omitempty"`
	Schema3Writes []string     `json:"schema3_writes,omitempty"`
	PlanDigest    string       `json:"plan_digest"`
}

type frozenRecovery struct {
	Set   string       `json:"set"`
	Steps []frozenStep `json:"steps"`
}

type frozenBaseline struct {
	Schema     int              `json:"schema"`
	Assemblies []frozenAssembly `json:"assemblies"`
	Recovery   []frozenRecovery `json:"recovery"`
}

func computeCurrentBaseline(t *testing.T, root string) frozenBaseline {
	t.Helper()
	ctx := context.Background()
	tree, err := recipe.Open(root)
	if err != nil {
		t.Fatalf("recipe.Open: %v", err)
	}
	allPatches, err := schema3.Discover(filepath.Join(root, "patches"))
	if err != nil {
		t.Fatalf("schema3.Discover: %v", err)
	}
	patchByID := make(map[string]*schema3.Patch, len(allPatches))
	for _, p := range allPatches {
		patchByID[p.ID] = p
	}

	asmFiles, err := filepath.Glob(filepath.Join(root, "release", "assemblies", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(asmFiles)
	if len(asmFiles) != 8 {
		t.Fatalf("expected 8 assembly files in release/assemblies, got %d", len(asmFiles))
	}

	var out frozenBaseline
	out.Schema = 1
	locksRoot := filepath.Join(root, "release", "inputs")

	for _, asmPath := range asmFiles {
		name := strings.TrimSuffix(filepath.Base(asmPath), ".json")
		raw, err := os.ReadFile(asmPath)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Target    string   `json:"target"`
			Golden    string   `json:"golden_build"`
			Donor     string   `json:"donor_build"`
			Set       string   `json:"patch_set"`
			Size      int64    `json:"size_bytes"`
			Skip      []string `json:"skip_optional"`
			CacheHook string   `json:"cache_rebuild_hook"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("parse %s: %v", asmPath, err)
		}

		reqRows, err := kit.RequiredRows(ctx, root, asmPath)
		if err != nil {
			t.Fatalf("kit.RequiredRows(%s): %v", name, err)
		}

		targetPath := tree.TargetPath(doc.Target)
		setPath := tree.SetPath(doc.Set)
		plan, err := tree.Plan(ctx, setPath, targetPath, doc.Golden+"/"+doc.Donor, recipe.PlanOptions{
			Locks: []string{
				filepath.Join(locksRoot, "golden", doc.Golden),
				filepath.Join(locksRoot, doc.Donor),
				filepath.Join(locksRoot, "common"),
			},
			Skip: doc.Skip,
		})
		if err != nil {
			t.Fatalf("recipe.Plan(%s): %v", name, err)
		}

		var steps []frozenStep
		var writes []string
		for _, s := range plan.Steps {
			if s.Stage == "recovery" {
				continue
			}
			ins := append([]string(nil), s.Inputs...)
			slices.Sort(ins)
			steps = append(steps, frozenStep{Name: s.Name, Stage: s.Stage, Inputs: ins})

			p := patchByID[s.Name]
			if p == nil && s.Name == "golden-gate-hd4000-planes" {
				p = patchByID["hd4000-planes"]
			}
			if p != nil {
				for _, m := range p.Mkdir {
					writes = append(writes, m.Path)
				}
				for _, i := range p.Install {
					writes = append(writes, i.To)
				}
				for _, e := range p.Edit {
					writes = append(writes, e.Path)
				}
				for _, rm := range p.Remove {
					writes = append(writes, rm.Path)
				}
			}
		}
		slices.Sort(writes)
		writes = slices.Compact(writes)

		var optRan []string
		for k := range plan.Ran {
			optRan = append(optRan, k)
		}
		slices.Sort(optRan)

		fa := frozenAssembly{
			Name:          name,
			Target:        doc.Target,
			PatchSet:      doc.Set,
			GoldenBuild:   doc.Golden,
			DonorBuild:    doc.Donor,
			SizeBytes:     doc.Size,
			CacheHook:     doc.CacheHook,
			RequiredRows:  reqRows,
			Steps:         steps,
			OptionalRan:   optRan,
			Schema3Writes: writes,
		}
		dig, err := artifact.DigestJSON(fa)
		if err != nil {
			t.Fatal(err)
		}
		fa.PlanDigest = string(dig)
		out.Assemblies = append(out.Assemblies, fa)
	}

	// Also freeze Recovery & dev-recovery patch sets.
	for _, recSet := range []string{"recovery", "dev-recovery"} {
		setPath := tree.SetPath(recSet)
		plan, err := tree.Plan(ctx, setPath, tree.TargetPath("mbp92"), "26B131/25G342", recipe.PlanOptions{
			Locks: []string{
				filepath.Join(locksRoot, "golden", "26B131"),
				filepath.Join(locksRoot, "25G342"),
				filepath.Join(locksRoot, "common"),
			},
		})
		if err != nil {
			t.Fatalf("recipe.Plan(%s): %v", recSet, err)
		}
		var steps []frozenStep
		for _, s := range plan.Steps {
			ins := append([]string(nil), s.Inputs...)
			slices.Sort(ins)
			steps = append(steps, frozenStep{Name: s.Name, Stage: s.Stage, Inputs: ins})
		}
		out.Recovery = append(out.Recovery, frozenRecovery{Set: recSet, Steps: steps})
	}
	return out
}

// TestEightAssembliesAndRecoveryBaselineParity compares the production planner's
// resolved inputs, selected/ordered steps, optional skips, and declared writes
// across all 8 assemblies and both Recovery paths against the frozen Step 6 baseline.
func TestEightAssembliesAndRecoveryBaselineParity(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	fixturePath := filepath.Join(root, "ci", "testdata", "assemblies_baseline.json")
	got := computeCurrentBaseline(t, root)

	if os.Getenv("HAO_UPDATE_ASSEMBLY_BASELINE") == "1" {
		if err := os.MkdirAll(filepath.Dir(fixturePath), 0o755); err != nil {
			t.Fatal(err)
		}
		raw, err := json.MarshalIndent(got, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fixturePath, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote frozen baseline for %d assemblies + %d recovery sets to %s", len(got.Assemblies), len(got.Recovery), fixturePath)
		return
	}

	rawWant, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read frozen baseline %s: %v", fixturePath, err)
	}
	var want frozenBaseline
	if err := json.Unmarshal(rawWant, &want); err != nil {
		t.Fatalf("parse frozen baseline: %v", err)
	}
	if len(got.Assemblies) != len(want.Assemblies) {
		t.Fatalf("assembly count = %d, want %d", len(got.Assemblies), len(want.Assemblies))
	}
	for i := range want.Assemblies {
		w, g := want.Assemblies[i], got.Assemblies[i]
		if g.Name != w.Name {
			t.Errorf("[%d] name = %q, want %q", i, g.Name, w.Name)
			continue
		}
		if g.PlanDigest != w.PlanDigest {
			t.Errorf("assembly %s drifted from frozen baseline:\n  got  rows=%v steps=%v\n  want rows=%v steps=%v",
				w.Name, g.RequiredRows, g.Steps, w.RequiredRows, w.Steps)
		}
	}
	if len(got.Recovery) != len(want.Recovery) {
		t.Fatalf("recovery set count = %d, want %d", len(got.Recovery), len(want.Recovery))
	}
	for i := range want.Recovery {
		w, g := want.Recovery[i], got.Recovery[i]
		if g.Set != w.Set || !slices.EqualFunc(g.Steps, w.Steps, func(a, b frozenStep) bool {
			return a.Name == b.Name && a.Stage == b.Stage && slices.Equal(a.Inputs, b.Inputs)
		}) {
			t.Errorf("recovery %s drifted:\n  got  %v\n  want %v", w.Set, g.Steps, w.Steps)
		}
	}
}
