package schema3

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/lythka/hao/internal/engine/delta"
)

// SelectOptions controls patch status toggles and release-mode policy during planning.
type SelectOptions struct {
	// Release enforces release policy: dev patches are refused even if explicitly requested.
	Release bool
	// RequireProof (when combined with Release) requires every selected tested patch to have a
	// proven_on entry matching the target OS and donor.
	RequireProof bool
	// EnableExperimental opts specific experimental patch IDs in (from profile enable_experimental
	// or CLI --experimental <id>).
	EnableExperimental []string
	// Disable opts specific patch IDs out regardless of status (CLI --disable <id>).
	Disable []string
	// IncludeDev opts specific dev patch IDs in when Release is false.
	IncludeDev []string
}

// SkippedPatch records why a patch was excluded from a plan.
type SkippedPatch struct {
	ID     string       `json:"id"`
	Status delta.Status `json:"status"`
	Reason string       `json:"reason"`
}

// PlanEntry is one selected patch in resolved execution order.
type PlanEntry struct {
	Patch         *Patch `json:"patch"`
	ContentDigest string `json:"content_digest"`
}

// PlanResult is the deterministic output of Plan.
type PlanResult struct {
	Env      TargetEnv      `json:"env"`
	Selected []PlanEntry    `json:"selected"`
	Skipped  []SkippedPatch `json:"skipped,omitempty"`
	Digest   string         `json:"digest"`
}

// Plan validates patches, applies hardware/build gating and status toggles, and orders
// selected patches deterministically by Stage then topological After dependencies.
func Plan(patches []*Patch, env TargetEnv, opts SelectOptions) (*PlanResult, error) {
	byID := make(map[string]*Patch, len(patches))
	for _, p := range patches {
		if err := p.Validate(); err != nil {
			return nil, err
		}
		if _, dup := byID[p.ID]; dup {
			return nil, fmt.Errorf("duplicate patch id %q", p.ID)
		}
		byID[p.ID] = p
	}

	enableExp := toSet(opts.EnableExperimental)
	disable := toSet(opts.Disable)
	includeDev := toSet(opts.IncludeDev)

	// Refuse explicitly requesting a dev patch in release mode.
	if opts.Release && len(includeDev) > 0 {
		ids := sortedKeys(includeDev)
		return nil, fmt.Errorf("dev patches cannot be included in release builds: %s", strings.Join(ids, ", "))
	}

	// Refuse enabling a dev patch via --experimental in release mode.
	for id := range enableExp {
		if p, ok := byID[id]; ok && p.Status == delta.StatusDev {
			if opts.Release {
				return nil, fmt.Errorf("patch %q has status dev and is refused in release builds", id)
			}
			return nil, fmt.Errorf("patch %q has status dev (use IncludeDev, not --experimental)", id)
		}
	}

	var candidates []*Patch
	var skipped []SkippedPatch

	// Process in deterministic ID order so skipped list and tie-breaks are reproducible.
	sorted := slices.Clone(patches)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })

	for _, p := range sorted {
		if disable[p.ID] {
			skipped = append(skipped, SkippedPatch{
				ID:     p.ID,
				Status: p.Status,
				Reason: "disabled by --disable",
			})
			continue
		}

		switch p.Status {
		case delta.StatusTested:
			// Default-on.
		case delta.StatusExperimental:
			if !enableExp[p.ID] {
				skipped = append(skipped, SkippedPatch{
					ID:     p.ID,
					Status: p.Status,
					Reason: "experimental (enable via profile enable_experimental or --experimental)",
				})
				continue
			}
		case delta.StatusDev:
			if opts.Release {
				skipped = append(skipped, SkippedPatch{
					ID:     p.ID,
					Status: p.Status,
					Reason: "dev (excluded from release builds)",
				})
				continue
			}
			if !includeDev[p.ID] {
				skipped = append(skipped, SkippedPatch{
					ID:     p.ID,
					Status: p.Status,
					Reason: "dev (not enabled)",
				})
				continue
			}
		default:
			return nil, fmt.Errorf("patch %q has invalid status %q", p.ID, p.Status)
		}

		if ok, why := p.Requires.Matches(env); !ok {
			skipped = append(skipped, SkippedPatch{
				ID:     p.ID,
				Status: p.Status,
				Reason: "requires mismatch: " + why,
			})
			continue
		}

		if opts.Release && opts.RequireProof && p.Status == delta.StatusTested {
			if !hasMatchingProof(p, env) {
				return nil, fmt.Errorf("release requires proven_on record for tested patch %q on os=%s donor=%s", p.ID, env.OS, env.Donor)
			}
		}

		candidates = append(candidates, p)
	}

	ordered, err := topoSortByStage(candidates)
	if err != nil {
		return nil, err
	}

	entries := make([]PlanEntry, 0, len(ordered))
	digestInput := make([]string, 0, len(ordered))
	for _, p := range ordered {
		d, err := p.ContentDigest()
		if err != nil {
			return nil, err
		}
		entries = append(entries, PlanEntry{Patch: p, ContentDigest: d})
		digestInput = append(digestInput, p.ID+"@"+d)
	}

	rawDigest, _ := json.Marshal(struct {
		Env     TargetEnv `json:"env"`
		Entries []string  `json:"entries"`
	}{Env: env, Entries: digestInput})
	sum := sha256.Sum256(rawDigest)

	return &PlanResult{
		Env:      env,
		Selected: entries,
		Skipped:  skipped,
		Digest:   hex.EncodeToString(sum[:]),
	}, nil
}

func hasMatchingProof(p *Patch, env TargetEnv) bool {
	for _, pr := range p.ProvenOn {
		if (env.OS == "" || pr.OS == env.OS) && (env.Donor == "" || pr.Donor == env.Donor) {
			return true
		}
	}
	return false
}

func stageIndex(stage string) int {
	for i, s := range StageOrder {
		if s == stage {
			return i
		}
	}
	return len(StageOrder)
}

// topoSortByStage orders patches by StageOrder, and within each stage by After dependencies
// using Kahn's algorithm with lexicographical ID tie-breaking. After dependencies pointing to
// external (e.g. legacy or unmigrated) patches outside the selected set are preserved as soft
// ordering metadata, while dependencies inside the selected set are enforced strictly (including
// cross-stage inversion and cycle detection).
func topoSortByStage(candidates []*Patch) ([]*Patch, error) {
	selectedMap := make(map[string]*Patch, len(candidates))
	for _, p := range candidates {
		selectedMap[p.ID] = p
	}

	// Check for cross-stage ordering inversions among selected patches.
	for _, p := range candidates {
		pStage := stageIndex(p.Stage)
		for _, dep := range p.After {
			other, ok := selectedMap[dep.Patch]
			if !ok {
				continue
			}
			if stageIndex(other.Stage) > pStage {
				return nil, fmt.Errorf("stage inversion: patch %q (stage %s) depends on %q (later stage %s)",
					p.ID, p.Stage, other.ID, other.Stage)
			}
		}
	}

	var result []*Patch
	for _, stage := range StageOrder {
		var group []*Patch
		groupMap := map[string]*Patch{}
		for _, p := range candidates {
			if p.Stage == stage {
				group = append(group, p)
				groupMap[p.ID] = p
			}
		}
		if len(group) == 0 {
			continue
		}

		inDegree := make(map[string]int, len(group))
		dependents := make(map[string][]string, len(group))
		for _, p := range group {
			inDegree[p.ID] = 0
		}
		for _, p := range group {
			for _, dep := range p.After {
				if _, inStage := groupMap[dep.Patch]; inStage {
					inDegree[p.ID]++
					dependents[dep.Patch] = append(dependents[dep.Patch], p.ID)
				}
			}
		}

		var ready []string
		for id, deg := range inDegree {
			if deg == 0 {
				ready = append(ready, id)
			}
		}
		sort.Strings(ready)

		var stageOut []*Patch
		for len(ready) > 0 {
			cur := ready[0]
			ready = ready[1:]
			stageOut = append(stageOut, groupMap[cur])
			nexts := dependents[cur]
			sort.Strings(nexts)
			for _, nxt := range nexts {
				inDegree[nxt]--
				if inDegree[nxt] == 0 {
					ready = append(ready, nxt)
				}
			}
			sort.Strings(ready)
		}

		if len(stageOut) != len(group) {
			var stuck []string
			for id, deg := range inDegree {
				if deg > 0 {
					stuck = append(stuck, id)
				}
			}
			sort.Strings(stuck)
			return nil, fmt.Errorf("dependency cycle in stage %s involving: %s", stage, strings.Join(stuck, ", "))
		}
		result = append(result, stageOut...)
	}

	return result, nil
}

func toSet(items []string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, item := range items {
		if s := strings.TrimSpace(item); s != "" {
			m[s] = true
		}
	}
	return m
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ComputePlanDigest recomputes the deterministic digest over plan.Env and every selected patch's ContentDigest.
func ComputePlanDigest(plan *PlanResult) (string, error) {
	if plan == nil {
		return "", fmt.Errorf("plan is nil")
	}
	digestInput := make([]string, 0, len(plan.Selected))
	for _, e := range plan.Selected {
		if e.Patch == nil {
			return "", fmt.Errorf("plan entry has nil patch")
		}
		if err := e.Patch.Validate(); err != nil {
			return "", err
		}
		d, err := e.Patch.ContentDigest()
		if err != nil {
			return "", err
		}
		if e.ContentDigest != "" && e.ContentDigest != d {
			return "", fmt.Errorf("patch %q content digest mismatch: recorded %s, actual %s", e.Patch.ID, e.ContentDigest, d)
		}
		digestInput = append(digestInput, e.Patch.ID+"@"+d)
	}
	rawDigest, _ := json.Marshal(struct {
		Env     TargetEnv `json:"env"`
		Entries []string  `json:"entries"`
	}{Env: plan.Env, Entries: digestInput})
	sum := sha256.Sum256(rawDigest)
	return hex.EncodeToString(sum[:]), nil
}

// WritePlanFile serializes a verified PlanResult to path as indented JSON.
func WritePlanFile(path string, plan *PlanResult) error {
	digest, err := ComputePlanDigest(plan)
	if err != nil {
		return err
	}
	if plan.Digest != "" && plan.Digest != digest {
		return fmt.Errorf("plan digest mismatch: recorded %s, computed %s", plan.Digest, digest)
	}
	plan.Digest = digest
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// ReadPlanFile loads a schema3-plan.json file and verifies every patch and the plan digest.
func ReadPlanFile(path string) (*PlanResult, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var plan PlanResult
	if err := json.Unmarshal(raw, &plan); err != nil {
		return nil, fmt.Errorf("parse schema3 plan %s: %w", path, err)
	}
	if plan.Digest == "" {
		return nil, fmt.Errorf("schema3 plan %s is missing digest", path)
	}
	want, err := ComputePlanDigest(&plan)
	if err != nil {
		return nil, fmt.Errorf("verify schema3 plan %s: %w", path, err)
	}
	if plan.Digest != want {
		return nil, fmt.Errorf("schema3 plan %s digest mismatch: recorded %s, computed %s", path, plan.Digest, want)
	}
	return &plan, nil
}
