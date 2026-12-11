package pipeline_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/plan/pipeline"
)

func TestPlannerCapabilitySchedulingAndRejections(t *testing.T) {
	// 1. Happy path: derives topological order strictly from Provides/Requires + deduplicates identical steps.
	steps := []pipeline.StepSpec{
		{
			ID:        "cache-step",
			Operation: "op.cache",
			Part:      delta.PartData,
			State:     "data-cache",
			Requires:  []string{"cap.kernel", "cap.edit"},
			Provides:  []string{"cap.cache"},
			Writes:    []string{"Library/Caches/out.dat"},
			Settings:  map[string]any{"k": 1},
		},
		{
			ID:        "kernel-step",
			Operation: "op.kernel",
			Part:      delta.PartSystem,
			State:     "system-edit",
			Provides:  []string{"cap.kernel"},
			Writes:    []string{"System/Library/Kernels/kernel"},
			Settings:  map[string]any{"arch": "x86_64"},
		},
		{
			ID:        "kernel-step-dup",
			Operation: "op.kernel",
			Part:      delta.PartSystem,
			State:     "system-edit",
			Provides:  []string{"cap.kernel"},
			Writes:    []string{"System/Library/Kernels/kernel"},
			Settings:  map[string]any{"arch": "x86_64"},
		},
		{
			ID:        "edit-step",
			Operation: "op.edit",
			Part:      delta.PartSystem,
			State:     "system-edit",
			Provides:  []string{"cap.edit"},
			Writes:    []string{"System/Library/CoreServices/flag.plist"},
			Settings:  map[string]any{"flag": true},
		},
	}

	g, err := pipeline.Plan(steps, []string{"cap.cache"})
	if err != nil {
		t.Fatalf("Plan failed: %v", err)
	}
	if g.Deduplicated != 1 {
		t.Fatalf("Deduplicated = %d, want 1", g.Deduplicated)
	}
	if len(g.Order) != 3 {
		t.Fatalf("len(Order) = %d, want 3", len(g.Order))
	}
	if g.Order[2].Step.ID != "cache-step" {
		t.Fatalf("expected cache-step last, got order: %s, %s, %s", g.Order[0].Step.ID, g.Order[1].Step.ID, g.Order[2].Step.ID)
	}

	// 2. Ambiguous provider must be rejected.
	_, err = pipeline.Plan([]pipeline.StepSpec{
		{ID: "p1", Operation: "op.a", Provides: []string{"cap.x"}, Settings: map[string]any{"v": 1}},
		{ID: "p2", Operation: "op.b", Provides: []string{"cap.x"}, Settings: map[string]any{"v": 2}},
	}, []string{"cap.x"})
	assertPlanErr(t, err, pipeline.ErrAmbiguousProvider)

	// 3. Conflicting unordered writes on same path/part must be rejected.
	_, err = pipeline.Plan([]pipeline.StepSpec{
		{ID: "w1", Operation: "op.w1", Part: delta.PartSystem, Writes: []string{"usr/lib/foo"}, Settings: map[string]any{"v": 1}},
		{ID: "w2", Operation: "op.w2", Part: delta.PartSystem, Writes: []string{"usr/lib/foo"}, Settings: map[string]any{"v": 2}},
	}, nil)
	assertPlanErr(t, err, pipeline.ErrConflictingWrite)

	// 4. Missing dependency must be rejected.
	_, err = pipeline.Plan([]pipeline.StepSpec{
		{ID: "needs", Operation: "op.n", Requires: []string{"cap.missing"}},
	}, nil)
	assertPlanErr(t, err, pipeline.ErrMissingDependency)

	// 5. Missing requested capability must be rejected.
	_, err = pipeline.Plan(nil, []string{"cap.nowhere"})
	assertPlanErr(t, err, pipeline.ErrMissingDependency)

	// 6. Cycle must be rejected.
	_, err = pipeline.Plan([]pipeline.StepSpec{
		{ID: "a", Operation: "op.a", Provides: []string{"cap.a"}, Requires: []string{"cap.b"}},
		{ID: "b", Operation: "op.b", Provides: []string{"cap.b"}, Requires: []string{"cap.a"}},
	}, nil)
	assertPlanErr(t, err, pipeline.ErrCycle)
}

func assertPlanErr(t *testing.T, err error, want pipeline.PlanErrorKind) {
	t.Helper()
	var pe *pipeline.PlanError
	if !errors.As(err, &pe) || pe.Kind != want {
		t.Fatalf("expected PlanError(%s), got %v", want, err)
	}
}

func TestIdentityGovernsCacheReuseAndSelectiveInvalidation(t *testing.T) {
	ctx := context.Background()
	cache, err := pipeline.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	runs := map[string]int{}
	makeReg := func(stampA, outA, stampB, stampC string) *producer.Registry {
		reg := producer.NewRegistry()
		reg.SetStamps(map[string]string{
			"op.a": stampA,
			"op.b": stampB,
			"op.c": stampC,
		})
		writeFileOp := func(name, rel, salt string, part delta.Part, provides, requires []string) producer.Producer {
			return producer.NewFunc(producer.Spec{
				Name:     name,
				Family:   "test",
				Pure:     true,
				Provides: provides,
				Requires: requires,
			}, func(_ context.Context, req producer.Request) (producer.Result, error) {
				runs[name]++
				tag := req.Settings.(string)
				body := []byte(name + ":" + tag + ":" + salt + ":" + string(req.InputDigests["dep:step-a"]))
				dst := filepath.Join(req.StageDir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
					return producer.Result{}, err
				}
				if err := os.WriteFile(dst, body, 0o644); err != nil {
					return producer.Result{}, err
				}
				dig := artifact.DigestBytes(body)
				return producer.Result{
					Artifacts: []artifact.Artifact{{
						Name: rel, Kind: artifact.ArtifactBlob, Scope: artifact.ScopeFile,
						Digest: dig, Size: int64(len(body)), Path: rel,
					}},
					Delta: &delta.Delta{
						Schema: delta.SchemaVersion,
						Part:   part,
						Entries: []delta.Entry{{
							Path: rel, Verb: delta.VerbAdded, Kind: delta.KindFile,
							Patch: name, Status: delta.StatusTested,
							SHA256: string(dig), Size: int64(len(body)), Mode: "0644",
							Origin: &delta.Origin{Kind: "hao", Name: name},
						}},
					},
				}, nil
			})
		}
		reg.MustRegister(writeFileOp("op.a", "usr/lib/a.dat", outA, delta.PartSystem, []string{"cap.a"}, nil))
		reg.MustRegister(writeFileOp("op.b", "Library/Caches/b.dat", "b", delta.PartData, []string{"cap.b"}, []string{"cap.a"}))
		reg.MustRegister(writeFileOp("op.c", "Library/Caches/c.dat", "c", delta.PartData, []string{"cap.c"}, nil))
		return reg
	}

	steps := []pipeline.StepSpec{
		{ID: "step-a", Operation: "op.a", Part: delta.PartSystem, State: "system-edit", Provides: []string{"cap.a"}, Writes: []string{"usr/lib/a.dat"}, Settings: "v1"},
		{ID: "step-b", Operation: "op.b", Part: delta.PartData, State: "data-cache", Provides: []string{"cap.b"}, Requires: []string{"cap.a"}, Writes: []string{"Library/Caches/b.dat"}, Settings: "v1"},
		{ID: "step-c", Operation: "op.c", Part: delta.PartData, State: "data-cache", Provides: []string{"cap.c"}, Writes: []string{"Library/Caches/c.dat"}, Settings: "v1"},
	}

	stampA1 := string(artifact.DigestBytes([]byte("impl-a-v1")))
	stampA2 := string(artifact.DigestBytes([]byte("impl-a-v2")))
	stampA3 := string(artifact.DigestBytes([]byte("impl-a-v3")))
	stampB := string(artifact.DigestBytes([]byte("impl-b-v1")))
	stampC := string(artifact.DigestBytes([]byte("impl-c-v1")))

	runBuild := func(reg *producer.Registry, meta map[string]string, tc map[string]string) *pipeline.ExecutionReport {
		t.Helper()
		sysDir, dataDir := t.TempDir(), t.TempDir()
		rep, err := pipeline.Execute(ctx, pipeline.BuildRequest{
			Registry:         reg,
			Cache:            cache,
			Steps:            steps,
			WantCapabilities: []string{"cap.b", "cap.c"},
			Parts:            map[delta.Part]string{delta.PartSystem: sysDir, delta.PartData: dataDir},
			Toolchain:        tc,
			ProfileMeta:      meta,
		})
		if err != nil {
			t.Fatalf("Execute failed: %v", err)
		}
		return rep
	}

	// Run 1: cold cache -> 3 misses, 0 hits.
	rep1 := runBuild(makeReg(stampA1, "a-out-1", stampB, stampC), map[string]string{"model": "MacBookPro9,2", "screen_hash": "screen-v1"}, map[string]string{"unused": "1"})
	if rep1.CacheMisses != 3 || rep1.CacheHits != 0 {
		t.Fatalf("run 1: hits=%d misses=%d, want 0/3", rep1.CacheHits, rep1.CacheMisses)
	}

	// Run 2: change unrelated profile metadata + screen hash + unrelated toolchain -> 0 invalidations (3 hits!).
	rep2 := runBuild(makeReg(stampA1, "a-out-1", stampB, stampC), map[string]string{"model": "SyntheticMac99,1", "os_build": "99Z999", "screen_hash": "screen-v2"}, map[string]string{"unused": "2"})
	if rep2.CacheHits != 3 || rep2.CacheMisses != 0 {
		t.Fatalf("run 2 (unrelated metadata/screen change): hits=%d misses=%d, want 3/0", rep2.CacheHits, rep2.CacheMisses)
	}
	if runs["op.a"] != 1 || runs["op.b"] != 1 || runs["op.c"] != 1 {
		t.Fatalf("expected zero producer executions on cache hit, got %v", runs)
	}

	// Run 3a (early cutoff): change op.a's implementation stamp while producing identical output bytes ->
	// ONLY op.a re-runs; downstream op.b consumes op.a's actual output digest (unchanged!) and stays cached!
	rep3a := runBuild(makeReg(stampA2, "a-out-1", stampB, stampC), map[string]string{"model": "MacBookPro9,2"}, nil)
	if rep3a.CacheHits != 2 || rep3a.CacheMisses != 1 {
		t.Fatalf("run 3a (early cutoff): hits=%d misses=%d, want 2/1", rep3a.CacheHits, rep3a.CacheMisses)
	}
	if runs["op.a"] != 2 || runs["op.b"] != 1 || runs["op.c"] != 1 {
		t.Fatalf("early cutoff failed: expected runs a=2 b=1 c=1, got %v", runs)
	}

	// Run 3b (downstream invalidation): change op.a's implementation so its actual output changes ->
	// op.a AND downstream op.b invalidate and re-run, while independent sibling op.c stays 100% CACHED!
	rep3b := runBuild(makeReg(stampA3, "a-out-2", stampB, stampC), map[string]string{"model": "MacBookPro9,2"}, nil)
	if rep3b.CacheHits != 1 || rep3b.CacheMisses != 2 {
		t.Fatalf("run 3b (producer A output changed): hits=%d misses=%d, want 1/2", rep3b.CacheHits, rep3b.CacheMisses)
	}
	if runs["op.a"] != 3 || runs["op.b"] != 2 || runs["op.c"] != 1 {
		t.Fatalf("selective invalidation failed: expected runs a=3 b=2 c=1, got %v", runs)
	}
}
