package jobs

import (
	"context"
	"errors"
	"github.com/lythka/hao/core/work"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestScheduleRejectsCyclesDualWritersAndBadBarriers(t *testing.T) {
	noop := func(context.Context, Budget) error { return nil }

	// Cycle detection
	_, err := BuildSchedule([]Task{
		{ID: "a", After: []PolicyEdge{{After: "b", Reason: "loop"}}, Run: noop},
		{ID: "b", After: []PolicyEdge{{After: "a", Reason: "loop"}}, Run: noop},
	})
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("expected cycle error, got %v", err)
	}

	_, err = BuildSchedule([]Task{
		{ID: "consumer", After: []PolicyEdge{{After: "missing", Reason: "needs input"}}, Run: noop},
	})
	if err == nil || !strings.Contains(err.Error(), "unknown task") {
		t.Fatalf("expected missing dependency error, got %v", err)
	}

	// Policy edge without reason
	_, err = BuildSchedule([]Task{
		{ID: "a", Run: noop},
		{ID: "b", After: []PolicyEdge{{After: "a", Reason: "   "}}, Run: noop},
	})
	if err == nil || !strings.Contains(err.Error(), "reason") {
		t.Fatalf("expected missing reason error, got %v", err)
	}

	// Unordered dual-writers to the same output
	_, err = BuildSchedule([]Task{
		{ID: "w1", Outputs: []string{"path:system/usr/lib/foo"}, Run: noop},
		{ID: "w2", Outputs: []string{"path:system/usr/lib/foo"}, Run: noop},
	})
	if err == nil || !strings.Contains(err.Error(), "dual-writers") {
		t.Fatalf("expected dual-writer error, got %v", err)
	}

	// Ordered dual-writers are allowed
	if _, err = BuildSchedule([]Task{
		{ID: "w1", Outputs: []string{"path:system/usr/lib/foo"}, Run: noop},
		{ID: "w2", Outputs: []string{"path:system/usr/lib/foo"}, After: []PolicyEdge{{After: "w1", Reason: "overlay follows base"}}, Run: noop},
	}); err != nil {
		t.Fatalf("ordered dual-writers rejected: %v", err)
	}

	// MountSystemRW after MountSealBarrier must fail validation
	_, err = BuildSchedule([]Task{
		{ID: "snap", MountState: MountSealBarrier, Run: noop},
		{ID: "late-rw", MountState: MountSystemRW, After: []PolicyEdge{{After: "snap", Reason: "bad"}}, Run: noop},
	})
	if err == nil || !strings.Contains(err.Error(), "seal barrier") {
		t.Fatalf("expected seal barrier error, got %v", err)
	}
}

func TestScheduleLRPFPriorityAndResourcePools(t *testing.T) {
	var mu sync.Mutex
	var order []work.StepID
	var curCPU, maxCPU atomic.Int32
	var curMem, maxMem atomic.Int64

	mk := func(id work.StepID, cpu int, mem int64, weight float64, sleep time.Duration, inputs, outputs []string) Task {
		return Task{
			ID:      id,
			Inputs:  inputs,
			Outputs: outputs,
			CPU:     cpu,
			Mem:     mem,
			Weight:  weight,
			Run: func(ctx context.Context, b Budget) error {
				mu.Lock()
				order = append(order, id)
				mu.Unlock()
				c := curCPU.Add(int32(b.CPU))
				for {
					prev := maxCPU.Load()
					if c <= prev || maxCPU.CompareAndSwap(prev, c) {
						break
					}
				}
				m := curMem.Add(mem)
				for {
					prev := maxMem.Load()
					if m <= prev || maxMem.CompareAndSwap(prev, m) {
						break
					}
				}
				time.Sleep(sleep)
				curCPU.Add(-int32(b.CPU))
				curMem.Add(-mem)
				return nil
			},
		}
	}

	// Two chains: long chain (a -> b = 100+50) and short task (c = 10). With CPU=2, a (2c) starts first.
	tasks := []Task{
		mk("short", 2, 100, 10, 10*time.Millisecond, nil, nil),
		mk("long-1", 2, 100, 100, 10*time.Millisecond, nil, []string{"artifact:x"}),
		mk("long-2", 2, 100, 50, 10*time.Millisecond, []string{"artifact:x"}, nil),
	}
	plan, err := BuildSchedule(tasks)
	if err != nil {
		t.Fatal(err)
	}
	if plan.CriticalPath() != 150 {
		t.Fatalf("critical path = %v, want 150", plan.CriticalPath())
	}
	if err := plan.Run(context.Background(), Pool{CPU: 2, Mem: 150, DiskIO: 4}); err != nil {
		t.Fatal(err)
	}
	want := []work.StepID{"long-1", "long-2", "short"}
	if !slices.Equal(order, want) {
		t.Fatalf("LRPF order = %v, want %v", order, want)
	}
	if maxCPU.Load() > 2 || maxMem.Load() > 150 {
		t.Fatalf("pool limits exceeded: maxCPU=%d maxMem=%d", maxCPU.Load(), maxMem.Load())
	}
}

func TestScheduleMountSealBarrierExclusivityAndShuffleDeterminism(t *testing.T) {
	for _, seed := range []int64{0, 1, 42, 99} {
		var rwRunning, roRunning, barrierRunning atomic.Int32
		var violations atomic.Int32
		var mu sync.Mutex
		written := map[string]string{}

		tasks := []Task{
			{
				ID: "rw-1", MountState: MountSystemRW, Outputs: []string{"path:system/a"},
				Run: func(ctx context.Context, _ Budget) error {
					rwRunning.Add(1)
					if barrierRunning.Load() > 0 || roRunning.Load() > 0 {
						violations.Add(1)
					}
					time.Sleep(10 * time.Millisecond)
					mu.Lock()
					written["a"] = "1"
					mu.Unlock()
					rwRunning.Add(-1)
					return nil
				},
			},
			{
				ID: "rw-2", MountState: MountSystemRW, Outputs: []string{"path:system/b"},
				Run: func(ctx context.Context, _ Budget) error {
					rwRunning.Add(1)
					if barrierRunning.Load() > 0 || roRunning.Load() > 0 {
						violations.Add(1)
					}
					time.Sleep(10 * time.Millisecond)
					mu.Lock()
					written["b"] = "2"
					mu.Unlock()
					rwRunning.Add(-1)
					return nil
				},
			},
			{
				ID: "seal", MountState: MountSealBarrier,
				Inputs:  []string{"path:system/a", "path:system/b"},
				Outputs: []string{"vol:system-sealed"},
				Run: func(ctx context.Context, _ Budget) error {
					barrierRunning.Add(1)
					if rwRunning.Load() > 0 || roRunning.Load() > 0 {
						violations.Add(1)
					}
					time.Sleep(10 * time.Millisecond)
					barrierRunning.Add(-1)
					return nil
				},
			},
			{
				ID: "ro-1", MountState: MountSystemRO, Inputs: []string{"vol:system-sealed"}, Outputs: []string{"path:esp/1"},
				Run: func(ctx context.Context, _ Budget) error {
					roRunning.Add(1)
					if rwRunning.Load() > 0 || barrierRunning.Load() > 0 {
						violations.Add(1)
					}
					mu.Lock()
					written["c"] = written["a"] + written["b"]
					mu.Unlock()
					roRunning.Add(-1)
					return nil
				},
			},
		}
		if err := Schedule(context.Background(), tasks, Pool{CPU: 4, Shuffle: seed}); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		if violations.Load() != 0 {
			t.Fatalf("seed %d: mount barrier violated %d times", seed, violations.Load())
		}
		if written["c"] != "12" {
			t.Fatalf("seed %d: unexpected result %v", seed, written)
		}
	}
}

func TestScheduleCancelsOnErrorAndLeveledUndoUnwindsInOrder(t *testing.T) {
	var unwound []string
	var mu sync.Mutex
	record := func(name string) func(context.Context) error {
		return func(context.Context) error {
			mu.Lock()
			unwound = append(unwound, name)
			mu.Unlock()
			return nil
		}
	}

	plan := work.Plan{Title: "test", Steps: []work.Step{{ID: "s1", Name: "s1"}}}
	job := Begin(context.Background(), plan, func(run *Run) error {
		return run.Step("s1", func(ctx context.Context, rep *work.Report) error {
			// Register cleanups out of order across concurrent tasks.
			tasks := []Task{
				{
					ID: "detach",
					Run: func(ctx context.Context, _ Budget) error {
						run.UndoAt(work.UndoDetach, "detach", record("detach"))
						return nil
					},
				},
				{
					ID: "temp",
					Run: func(ctx context.Context, _ Budget) error {
						run.UndoAt(work.UndoTemp, "temp1", record("temp1"))
						run.UndoAt(work.UndoTemp, "temp2", record("temp2"))
						return nil
					},
				},
				{
					ID: "mount-fail",
					Run: func(ctx context.Context, _ Budget) error {
						run.UndoAt(work.UndoMount, "mount", record("mount"))
						time.Sleep(15 * time.Millisecond)
						return errors.New("boom")
					},
				},
				{
					ID:    "never-runs",
					After: []PolicyEdge{{After: "mount-fail", Reason: "after mount"}},
					Run: func(ctx context.Context, _ Budget) error {
						return errors.New("should not run")
					},
				},
			}
			return run.Schedule(tasks, Pool{CPU: 4})
		})
	})
	err := job.Wait()
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected boom error, got %v", err)
	}
	want := []string{"temp2", "temp1", "mount", "detach"}
	if !slices.Equal(unwound, want) {
		t.Fatalf("leveled undo order = %v, want %v", unwound, want)
	}
}
