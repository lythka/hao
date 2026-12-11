package kit

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/lythka/hao/internal/core/producer"
	"github.com/lythka/hao/internal/engine/recipe"
)

// RequiredRows returns the sorted, deduplicated list of input rows that kit.Make and
// assemble require for assemblyPath under top. Both preflight closure checks and
// Go release-cut use this single source of truth so release manifests cannot drift
// from what the image builder actually reads.
func RequiredRows(ctx context.Context, top, assemblyPath string) ([]string, error) {
	var a assembly
	if err := read(assemblyPath, &a); err != nil {
		return nil, err
	}
	if a.Name == "" || a.Schema != 1 || !plain(a.Golden) || !plain(a.Donor) || !plain(a.Target) || !plain(a.Set) || a.Size <= 0 {
		return nil, fmt.Errorf("%s: unknown schema, target, patch set, build or size", filepath.Base(assemblyPath))
	}
	tree, err := recipe.Open(top)
	if err != nil {
		return nil, err
	}
	targetPath := tree.TargetPath(a.Target)
	setPath := tree.SetPath(a.Set)
	var tgt target
	if err := read(targetPath, &tgt); err != nil {
		return nil, err
	}
	locks := filepath.Join(top, "release", "inputs")
	skip := append([]string(nil), a.Skip...)
	slices.Sort(skip)
	skip = slices.Compact(skip)
	p, err := tree.Plan(ctx, setPath, targetPath, a.Golden+"/"+a.Donor, recipe.PlanOptions{
		Locks: []string{
			filepath.Join(locks, "golden", a.Golden),
			filepath.Join(locks, a.Donor),
			filepath.Join(locks, "common"),
		},
		Skip: skip,
	})
	if err != nil {
		return nil, err
	}

	need := map[string]bool{}
	add := func(row string) {
		if row != "" {
			need[row] = true
		}
	}

	// Fixed tools and startup archives required by kit.Make + assemble.
	oc := a.OpenCore
	if oc == "" {
		oc = "release"
	}
	for _, r := range []string{
		"fl",
		"volgroup",
		"kdk",
		"oclp_source",
		producer.EFIRowName,
		"opencore_" + oc,
		"virtualsmc_release",
		"ocbinarydata_hfsplus",
	} {
		add(r)
	}

	// Assembly donor inputs.
	for _, r := range a.Inputs {
		add(r)
	}

	// Required (non-optional) recipe inputs; optional recipes whose inputs are absent
	// are skipped by kit rather than failing the build.
	for _, s := range p.Steps {
		if s.Stage == "recovery" || p.Ran[s.Name] != "" {
			continue
		}
		for _, r := range s.Inputs {
			add(r)
		}
	}

	out := make([]string, 0, len(need))
	for r := range need {
		out = append(out, r)
	}
	slices.Sort(out)
	return out, nil
}
