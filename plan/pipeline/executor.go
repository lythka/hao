package pipeline

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/disk/apply"
)

// BuildRequest defines one complete build composition executed through the
// unified planner, content-addressed executor, and disk/apply engine.
type BuildRequest struct {
	Registry         *producer.Registry
	Cache            *Store
	Steps            []StepSpec
	WantCapabilities []string
	Parts            map[delta.Part]string    // target directories per partition (e.g. PartSystem, PartData)
	InputViews       map[string]artifact.View // read-only input views (e.g. "kernel", "requests")
	Toolchain        map[string]string        // toolchain name -> version/digest
	// ProfileMeta carries human/display metadata (model, label, notes) that MUST NEVER
	// affect producer execution or result keys.
	ProfileMeta map[string]string
	Report      *work.Report
}

// StepOutcome records execution and caching metadata for one node.
type StepOutcome struct {
	ID           string
	Operation    string
	Key          artifact.Digest
	OutputDigest artifact.Digest
	CacheHit     bool
	Artifacts    []artifact.Artifact
}

// ExecutionReport summarizes a completed unified pipeline run.
type ExecutionReport struct {
	Graph       *Graph
	Outcomes    []StepOutcome
	CacheHits   int
	CacheMisses int
	Checkpoints map[delta.Part]*delta.CheckpointReport
}

// Execute plans, executes (with content-addressed caching), applies deltas via
// disk/apply, and independently verifies every target partition against its
// pre-build pristine stock snapshot.
func Execute(ctx context.Context, req BuildRequest) (*ExecutionReport, error) {
	reg := req.Registry
	if reg == nil {
		reg = producer.Default()
	}

	// 1. Plan purely from declared capabilities, states, reads, writes, and effects.
	graph, err := Plan(req.Steps, req.WantCapabilities)
	if err != nil {
		return nil, err
	}

	// 2. Independently capture pristine stock snapshots for every target partition.
	parts := sortedParts(req.Parts)
	baselines := make(map[delta.Part]*delta.StockManifest, len(parts))
	partDigests := make(map[delta.Part]artifact.Digest, len(parts))
	led := delta.NewLedger("pristine", "", "generic")
	for _, part := range parts {
		dir := req.Parts[part]
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("prepare part %s: %w", part, err)
		}
		snap, err := apply.CapturePristine(ctx, part, "pristine", dir)
		if err != nil {
			return nil, fmt.Errorf("capture pristine %s: %w", part, err)
		}
		baselines[part] = snap
		led.AttachStock(snap)
		dig, err := snapshotDigest(snap)
		if err != nil {
			return nil, err
		}
		partDigests[part] = dig
	}

	// Precompute canonical digests for static read-only input views.
	inputViewDigests := make(map[string]artifact.Digest, len(req.InputViews))
	for name, v := range req.InputViews {
		d, err := digestView(v)
		if err != nil {
			return nil, fmt.Errorf("digest input view %q: %w", name, err)
		}
		inputViewDigests[name] = d
	}

	// 3. Execute nodes in topological order, chaining actual output digests downstream.
	rep := &ExecutionReport{
		Graph:       graph,
		Checkpoints: make(map[delta.Part]*delta.CheckpointReport, len(parts)),
	}
	nodeOutDigest := map[string]artifact.Digest{}

	for _, node := range graph.Order {
		st := node.Step
		p, ok := reg.Get(st.Operation)
		if !ok {
			return nil, fmt.Errorf("step %q: producer %q is not registered", st.ID, st.Operation)
		}
		sp := p.Spec()

		// Implementation identity: executable SHA-256 for helpers, stamped package digest for in-process.
		var implHash artifact.Digest
		if sp.Kind == producer.KindHelper {
			if st.Helper == nil || !artifact.Digest(st.Helper.SHA256).Valid() {
				return nil, fmt.Errorf("step %q: helper producer %q requires worker with valid SHA-256", st.ID, st.Operation)
			}
			implHash = artifact.Digest(st.Helper.SHA256)
		} else {
			d, ok := reg.Identity(st.Operation)
			if !ok || !d.Valid() {
				return nil, fmt.Errorf("step %q: in-process producer %q missing valid identity stamp", st.ID, st.Operation)
			}
			implHash = d
		}

		settingsDig, err := artifact.DigestJSON(st.Settings)
		if err != nil {
			return nil, fmt.Errorf("step %q: digest settings: %w", st.ID, err)
		}

		// Declared input digests: upstream actual output digests + explicitly declared part/input reads.
		inDigs := map[string]artifact.Digest{}
		for _, depID := range node.Deps {
			inDigs["dep:"+depID] = nodeOutDigest[depID]
		}
		for _, r := range st.Reads {
			if r == "target" && st.Part != "" {
				if d, ok := partDigests[st.Part]; ok {
					inDigs["part:"+string(st.Part)] = d
				}
				continue
			}
			if d, ok := partDigests[delta.Part(r)]; ok {
				inDigs["part:"+r] = d
			}
			if d, ok := inputViewDigests[r]; ok {
				inDigs["input:"+r] = d
			}
		}
		for _, inName := range st.Inputs {
			d, ok := inputViewDigests[inName]
			if !ok {
				return nil, fmt.Errorf("step %q: declared input view %q not provided", st.ID, inName)
			}
			inDigs["input:"+inName] = d
		}

		// Relevant toolchain entries only (never unrelated toolchains or profile display metadata).
		tc := map[string]string{}
		for _, k := range append(append([]string(nil), sp.Toolchain...), st.Toolchain...) {
			if v, ok := req.Toolchain[k]; ok {
				tc[k] = v
			}
		}
		if len(tc) == 0 {
			tc = nil
		}

		key, err := ResultKey(KeyInput{
			Operation:          st.Operation,
			ImplementationHash: implHash,
			SettingsDigest:     settingsDig,
			InputDigests:       inDigs,
			Toolchain:          tc,
		})
		if err != nil {
			return nil, err
		}

		var (
			cached *CachedResult
			hit    bool
			tmpDir string
		)
		if req.Cache != nil {
			cached, hit = req.Cache.Lookup(key)
		}

		if hit {
			rep.CacheHits++
		} else {
			rep.CacheMisses++
			tmpDir, err = os.MkdirTemp("", "hao-stage-*")
			if err != nil {
				return nil, err
			}
			defer os.RemoveAll(tmpDir)

			// Build strictly read-only views for declared reads & inputs only (no mutable roots, no Exec callback).
			views := map[string]artifact.View{}
			var openViews []*artifact.DirView
			openPartView := func(part delta.Part) (artifact.View, error) {
				if v, ok := views[string(part)]; ok {
					return v, nil
				}
				dir, ok := req.Parts[part]
				if !ok {
					return nil, fmt.Errorf("step %q: declared read of unconfigured part %q", st.ID, part)
				}
				dv, err := artifact.OpenDirView(string(part), dir)
				if err != nil {
					return nil, err
				}
				openViews = append(openViews, dv)
				views[string(part)] = dv
				return dv, nil
			}
			for _, r := range st.Reads {
				if r == "target" && st.Part != "" {
					v, err := openPartView(st.Part)
					if err != nil {
						closeViews(openViews)
						return nil, err
					}
					views["target"] = v
					continue
				}
				if _, ok := req.Parts[delta.Part(r)]; ok {
					v, err := openPartView(delta.Part(r))
					if err != nil {
						closeViews(openViews)
						return nil, err
					}
					if delta.Part(r) == st.Part {
						views["target"] = v
					}
				}
				if v, ok := req.InputViews[r]; ok {
					views[r] = v
				}
			}
			for _, inName := range st.Inputs {
				views[inName] = req.InputViews[inName]
			}

			var runSettings any = st.Settings
			if sp.Kind == producer.KindHelper {
				runSettings = producer.HelperRequest{
					Worker:  *st.Helper,
					Payload: st.Settings,
					OutDir:  tmpDir,
				}
			}

			stepReport := req.Report
			if stepReport == nil {
				stepReport = work.NewReport(work.StepID(st.ID), work.NewCapture(ctx, nil))
			}

			res, runErr := reg.Run(ctx, st.Operation, producer.Request{
				Operation:    st.Operation,
				Views:        views,
				InputDigests: inDigs,
				StageDir:     tmpDir,
				Settings:     runSettings,
				Report:       stepReport,
			})
			closeViews(openViews)
			if runErr != nil {
				return nil, fmt.Errorf("step %q (%s): %w", st.ID, st.Operation, runErr)
			}

			outDig, err := OutputDigest(res)
			if err != nil {
				return nil, fmt.Errorf("step %q: output digest: %w", st.ID, err)
			}
			cached, err = req.Cache.Put(key, st.Operation, outDig, res, tmpDir)
			if err != nil {
				return nil, fmt.Errorf("step %q: cache put: %w", st.ID, err)
			}
		}

		// 4. Disk exclusively mutates target trees by applying the returned Delta.
		if cached.Delta != nil {
			targetDir, ok := req.Parts[cached.Delta.Part]
			if !ok {
				return nil, fmt.Errorf("step %q: delta targets unconfigured part %s", st.ID, cached.Delta.Part)
			}
			if err := apply.ApplyDelta(ctx, targetDir, cached.Delta, cached.StageDir); err != nil {
				return nil, fmt.Errorf("step %q: %w", st.ID, err)
			}
			for _, e := range cached.Delta.Entries {
				if err := led.Record(cached.Delta.Part, e); err != nil {
					return nil, fmt.Errorf("step %q: ledger record %s: %w", st.ID, e.Path, err)
				}
			}
			// Recompute actual post-apply part digest so downstream steps consume actual state digests.
			postSnap, err := apply.CapturePristine(ctx, cached.Delta.Part, "post", targetDir)
			if err != nil {
				return nil, err
			}
			pd, err := snapshotDigest(postSnap)
			if err != nil {
				return nil, err
			}
			partDigests[cached.Delta.Part] = pd
		}

		nodeOutDigest[st.ID] = cached.OutputDigest
		rep.Outcomes = append(rep.Outcomes, StepOutcome{
			ID:           st.ID,
			Operation:    st.Operation,
			Key:          key,
			OutputDigest: cached.OutputDigest,
			CacheHit:     hit,
			Artifacts:    cached.Artifacts,
		})
	}

	// 5. Independently verify EVERY partition against its pre-build pristine stock snapshot.
	for _, part := range parts {
		cp, err := apply.VerifyAgainstPristine(ctx, baselines[part], req.Parts[part], led)
		if err != nil {
			return rep, fmt.Errorf("independent verification failed for part %s: %w", part, err)
		}
		rep.Checkpoints[part] = cp
	}
	return rep, nil
}

func closeViews(vs []*artifact.DirView) {
	for _, v := range vs {
		_ = v.Close()
	}
}

func sortedParts(m map[delta.Part]string) []delta.Part {
	out := make([]delta.Part, 0, len(m))
	for p := range m {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func snapshotDigest(m *delta.StockManifest) (artifact.Digest, error) {
	type item struct {
		Path   string          `json:"path"`
		Kind   delta.EntryKind `json:"kind"`
		SHA256 string          `json:"sha256,omitempty"`
		Target string          `json:"target,omitempty"`
		Mode   string          `json:"mode"`
	}
	items := make([]item, len(m.Entries))
	for i, e := range m.Entries {
		items[i] = item{Path: e.Path, Kind: e.Kind, SHA256: e.SHA256, Target: e.Target, Mode: e.Mode}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Path < items[j].Path })
	return artifact.DigestJSON(items)
}

func digestView(v artifact.View) (artifact.Digest, error) {
	if v == nil {
		return artifact.DigestBytes(nil), nil
	}
	if p := v.Path(); p != "" {
		// Deterministic content+mode hash over backing directory (strictly ignoring mtime & host paths).
		type ent struct {
			Rel  string `json:"rel"`
			Kind string `json:"kind"`
			Hash string `json:"hash"`
		}
		var list []ent
		err := filepath.WalkDir(p, func(cur string, d fs.DirEntry, werr error) error {
			if werr != nil || cur == p || d.IsDir() {
				return werr
			}
			rel, err := filepath.Rel(p, cur)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if d.Type()&fs.ModeSymlink != 0 {
				t, err := os.Readlink(cur)
				if err != nil {
					return err
				}
				list = append(list, ent{Rel: rel, Kind: "symlink", Hash: t})
				return nil
			}
			b, err := os.ReadFile(cur)
			if err != nil {
				return err
			}
			list = append(list, ent{Rel: rel, Kind: "file", Hash: string(artifact.DigestBytes(b))})
			return nil
		})
		if err != nil {
			return "", err
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Rel < list[j].Rel })
		return artifact.DigestJSON(list)
	}
	if mv, ok := v.(interface{ ContentDigest() (artifact.Digest, error) }); ok {
		return mv.ContentDigest()
	}
	return artifact.DigestJSON(struct{ Name string }{Name: v.Name()})
}
