// Package pipeline implements hao's unified declarative capability planner,
// content-addressed result executor, and disk-verified build runner.
//
// It contains zero recipe-name dispatch, zero OS/donor build allowlists, zero
// Mac model conditionals, and zero direct producer imports.
package pipeline

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/core/worker"
)

// PlanErrorKind classifies structural scheduling errors rejected by Plan.
type PlanErrorKind string

const (
	ErrMissingDependency PlanErrorKind = "missing-dependency"
	ErrAmbiguousProvider PlanErrorKind = "ambiguous-provider"
	ErrConflictingWrite  PlanErrorKind = "conflicting-write"
	ErrCycle             PlanErrorKind = "cycle"
	ErrInvalidStep       PlanErrorKind = "invalid-step"
)

// PlanError reports a rejected dependency graph.
type PlanError struct {
	Kind   PlanErrorKind
	Detail string
}

func (e *PlanError) Error() string {
	return fmt.Sprintf("plan error (%s): %s", e.Kind, e.Detail)
}

// StepSpec declares one operation in a build composition.
// Ordering is derived strictly from Provides, Requires, State, Reads, Writes, and Effects.
type StepSpec struct {
	ID        string
	Operation string
	Part      delta.Part
	State     string   // optional state stage: "base", "system-edit", "data-cache", "efi-finalize"
	Provides  []string // capabilities satisfied by this step
	Requires  []string // capabilities required before this step runs
	Reads     []string // declared read view/path keys
	Writes    []string // declared write paths within Part (used for write-conflict detection)
	Effects   []string // declared effect tags (e.g., "delta:system", "artifact")
	Inputs    []string // declared static input view keys
	Toolchain []string // toolchain keys from BuildRequest.Toolchain relevant to this step
	Settings  any
	Helper    *worker.Worker // set for KindHelper operations
}

// Node is one resolved, deduplicated step in a validated execution Graph.
type Node struct {
	Step        StepSpec
	Fingerprint artifact.Digest
	Deps        []string // upstream Node IDs
}

// Graph is a validated, topologically ordered execution plan.
type Graph struct {
	Order        []Node
	Deduplicated int
}

var stateRank = map[string]int{
	"":             0,
	"base":         10,
	"system-edit":  20,
	"preboot-edit": 30,
	"data-cache":   40,
	"efi-finalize": 50,
}

func rankOfState(s string) int {
	if r, ok := stateRank[s]; ok {
		return r
	}
	return 25
}

func canonicalFingerprint(s StepSpec) (artifact.Digest, error) {
	settingsRaw, err := json.Marshal(s.Settings)
	if err != nil {
		return "", fmt.Errorf("marshal settings for %s: %w", s.ID, err)
	}
	inputs := append([]string(nil), s.Inputs...)
	sort.Strings(inputs)
	reads := append([]string(nil), s.Reads...)
	sort.Strings(reads)
	writes := append([]string(nil), s.Writes...)
	sort.Strings(writes)
	effects := append([]string(nil), s.Effects...)
	sort.Strings(effects)
	provides := append([]string(nil), s.Provides...)
	sort.Strings(provides)
	requires := append([]string(nil), s.Requires...)
	sort.Strings(requires)
	var helperSHA string
	if s.Helper != nil {
		helperSHA = s.Helper.SHA256
	}
	return artifact.DigestJSON(struct {
		Operation string          `json:"operation"`
		Part      delta.Part      `json:"part"`
		State     string          `json:"state"`
		Provides  []string        `json:"provides"`
		Requires  []string        `json:"requires"`
		Reads     []string        `json:"reads"`
		Writes    []string        `json:"writes"`
		Effects   []string        `json:"effects"`
		Inputs    []string        `json:"inputs"`
		HelperSHA string          `json:"helper_sha256,omitempty"`
		Settings  json.RawMessage `json:"settings"`
	}{
		Operation: s.Operation,
		Part:      s.Part,
		State:     s.State,
		Provides:  provides,
		Requires:  requires,
		Reads:     reads,
		Writes:    writes,
		Effects:   effects,
		Inputs:    inputs,
		HelperSHA: helperSHA,
		Settings:  settingsRaw,
	})
}

// Plan validates steps, deduplicates identical operations, resolves capability
// dependencies (including wantCapabilities), rejects ambiguous providers,
// conflicting writes, missing dependencies, and cycles, and returns a
// deterministic topological execution order.
func Plan(steps []StepSpec, wantCapabilities []string) (*Graph, error) {
	// 1. Validate & deduplicate identical operations.
	var unique []Node
	byFP := map[artifact.Digest]int{}
	byID := map[string]int{}
	dedup := 0

	for i, s := range steps {
		if s.Operation == "" {
			return nil, &PlanError{Kind: ErrInvalidStep, Detail: fmt.Sprintf("step[%d] missing Operation", i)}
		}
		if s.ID == "" {
			s.ID = fmt.Sprintf("%s#%d", s.Operation, i)
		}
		fp, err := canonicalFingerprint(s)
		if err != nil {
			return nil, &PlanError{Kind: ErrInvalidStep, Detail: err.Error()}
		}
		if _, exists := byFP[fp]; exists {
			dedup++
			continue
		}
		if _, dupID := byID[s.ID]; dupID {
			return nil, &PlanError{Kind: ErrInvalidStep, Detail: fmt.Sprintf("duplicate step ID %q with different specs", s.ID)}
		}
		idx := len(unique)
		byFP[fp] = idx
		byID[s.ID] = idx
		unique = append(unique, Node{Step: s, Fingerprint: fp})
	}

	// 2. Map capabilities -> single unambiguous provider.
	providerOf := map[string]int{}
	for idx, n := range unique {
		for _, capName := range n.Step.Provides {
			if capName == "" {
				continue
			}
			if prev, exists := providerOf[capName]; exists {
				return nil, &PlanError{
					Kind: ErrAmbiguousProvider,
					Detail: fmt.Sprintf("capability %q provided by both %q (%s) and %q (%s)",
						capName, unique[prev].Step.ID, unique[prev].Step.Operation, n.Step.ID, n.Step.Operation),
				}
			}
			providerOf[capName] = idx
		}
	}

	// 3. Verify all requested capabilities have providers.
	for _, capName := range wantCapabilities {
		if _, ok := providerOf[capName]; !ok {
			return nil, &PlanError{
				Kind:   ErrMissingDependency,
				Detail: fmt.Sprintf("requested capability %q has no provider", capName),
			}
		}
	}

	// 4. Build dependency edges from Requires -> Provides and state/read-after-write ordering.
	// deps[v] holds set of upstream indices u that must run before v.
	deps := make([]map[int]bool, len(unique))
	for i := range unique {
		deps[i] = map[int]bool{}
	}

	for idx, n := range unique {
		for _, reqCap := range n.Step.Requires {
			provIdx, ok := providerOf[reqCap]
			if !ok {
				return nil, &PlanError{
					Kind:   ErrMissingDependency,
					Detail: fmt.Sprintf("step %q requires capability %q which has no provider", n.Step.ID, reqCap),
				}
			}
			if provIdx == idx {
				return nil, &PlanError{
					Kind:   ErrCycle,
					Detail: fmt.Sprintf("step %q requires its own provided capability %q", n.Step.ID, reqCap),
				}
			}
			deps[idx][provIdx] = true
		}
	}

	// State ordering: if step A is in an earlier explicit state than step B on the
	// same Part (or B reads a part A mutates), add an ordering edge A -> B.
	for i := range unique {
		for j := range unique {
			if i == j {
				continue
			}
			si, sj := unique[i].Step, unique[j].Step
			ri, rj := rankOfState(si.State), rankOfState(sj.State)
			if si.State != "" && sj.State != "" && ri < rj {
				// Earlier state feeds later state if they touch the same part or later reads earlier's part.
				if si.Part == sj.Part || slices.Contains(sj.Reads, string(si.Part)) {
					deps[j][i] = true
				}
			}
		}
	}

	// 5. Compute transitive reachability and detect cycles via Kahn's algorithm.
	inDeg := make([]int, len(unique))
	adj := make([][]int, len(unique))
	for v, up := range deps {
		for u := range up {
			adj[u] = append(adj[u], v)
			inDeg[v]++
		}
	}
	for i := range adj {
		sort.Ints(adj[i])
	}

	var ready []int
	for i, d := range inDeg {
		if d == 0 {
			ready = append(ready, i)
		}
	}
	sortReady := func() {
		sort.Slice(ready, func(a, b int) bool {
			sa, sb := unique[ready[a]].Step, unique[ready[b]].Step
			if ra, rb := rankOfState(sa.State), rankOfState(sb.State); ra != rb {
				return ra < rb
			}
			return sa.ID < sb.ID
		})
	}
	sortReady()

	var orderIdx []int
	for len(ready) > 0 {
		u := ready[0]
		ready = ready[1:]
		orderIdx = append(orderIdx, u)
		for _, v := range adj[u] {
			inDeg[v]--
			if inDeg[v] == 0 {
				ready = append(ready, v)
				sortReady()
			}
		}
	}
	if len(orderIdx) != len(unique) {
		return nil, &PlanError{Kind: ErrCycle, Detail: "dependency cycle detected among steps"}
	}

	// 6. Compute transitive ancestors to detect conflicting concurrent/unordered writes.
	anc := make([]map[int]bool, len(unique))
	for _, u := range orderIdx {
		anc[u] = map[int]bool{}
		for p := range deps[u] {
			anc[u][p] = true
			for gp := range anc[p] {
				anc[u][gp] = true
			}
		}
	}
	for i := 0; i < len(unique); i++ {
		for j := i + 1; j < len(unique); j++ {
			if anc[i][j] || anc[j][i] {
				continue // explicitly ordered
			}
			si, sj := unique[i].Step, unique[j].Step
			if si.Part != "" && sj.Part != "" && si.Part != sj.Part {
				continue
			}
			if conflict := overlappingWrite(si.Writes, sj.Writes); conflict != "" {
				return nil, &PlanError{
					Kind: ErrConflictingWrite,
					Detail: fmt.Sprintf("unordered steps %q and %q both write %q on part %s",
						si.ID, sj.ID, conflict, si.Part),
				}
			}
		}
	}

	// 7. Build final topologically ordered Graph.
	out := make([]Node, 0, len(orderIdx))
	for _, idx := range orderIdx {
		n := unique[idx]
		var depIDs []string
		for u := range deps[idx] {
			depIDs = append(depIDs, unique[u].Step.ID)
		}
		sort.Strings(depIDs)
		n.Deps = depIDs
		out = append(out, n)
	}
	return &Graph{Order: out, Deduplicated: dedup}, nil
}

func overlappingWrite(a, b []string) string {
	for _, wa := range a {
		for _, wb := range b {
			if pathsOverlap(wa, wb) {
				return wa
			}
		}
	}
	return ""
}

func pathsOverlap(a, b string) bool {
	ca, cb := path.Clean(strings.TrimSuffix(a, "/")), path.Clean(strings.TrimSuffix(b, "/"))
	if ca == cb {
		return true
	}
	if strings.HasSuffix(a, "/") && strings.HasPrefix(cb, ca+"/") {
		return true
	}
	if strings.HasSuffix(b, "/") && strings.HasPrefix(ca, cb+"/") {
		return true
	}
	return false
}
