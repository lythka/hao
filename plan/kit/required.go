package kit

import (
	"context"
	"maps"
	"slices"

	"github.com/lythka/hao/core/producer"
)

// RequiredRows returns the sorted, deduplicated list of input rows that kit.Make and
// assemble require for assemblyPath under top. Both preflight closure checks and
// Go release-cut use this single source of truth so release manifests cannot drift
// from what the image builder actually reads.
func RequiredRows(ctx context.Context, top, assemblyPath string) ([]string, error) {
	m := maker{Config: Config{Top: top, Assembly: assemblyPath}, ctx: ctx}
	if err := m.resolve(); err != nil {
		return nil, err
	}
	a, p := m.a, m.plan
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

	return slices.Sorted(maps.Keys(need)), nil
}
