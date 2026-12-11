package jobs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"github.com/lythka/hao/internal/core/work"
	"math/rand/v2"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// MountState declares a task's System-volume mount requirement so concurrent tasks never cross the seal barrier.
type MountState uint8

const (
	MountAny MountState = iota
	MountSystemRW
	MountSealBarrier // exclusive barrier: runs alone; no MountSystemRW may follow it
	MountSystemRO
)

// DiskClass declares a task's disk I/O pressure for bounded-pool admission.
type DiskClass uint8

const (
	DiskLow DiskClass = iota
	DiskMed
	DiskHigh
)

func (d DiskClass) shares() int {
	switch d {
	case DiskHigh:
		return 2
	case DiskMed:
		return 1
	default:
		return 0
	}
}

// PolicyEdge is an explicit non-data ordering constraint between tasks with a human-readable reason.
type PolicyEdge struct {
	After  work.StepID
	Reason string
}

// Budget is the per-task resource allocation granted by the scheduler when admitting a task.
type Budget struct {
	CPU int
}

// Task is one schedulable unit of work with declarative data inputs/outputs, explicit policy edges,
// and resource/mount requirements.
type Task struct {
	ID         work.StepID
	Inputs     []string     // typed keys: "row:...", "path:<vol>/<rel>", "vol:...", "artifact:..."
	Outputs    []string     // typed keys written by this task
	After      []PolicyEdge // explicit non-data ordering edges; each requires a non-empty Reason
	CPU        int          // requested threads (default 1)
	Mem        int64        // estimated peak RSS bytes (0 = negligible)
	Disk       DiskClass    // disk I/O class
	MountState MountState   // System-volume mount lock / seal barrier
	Weight     float64      // estimated duration in seconds for LRPF priority (default 1.0)
	Run        func(ctx context.Context, budget Budget) error
}

// Pool bounds total concurrent resource consumption across running tasks.
type Pool struct {
	CPU     int   // max concurrent CPU threads (default runtime.GOMAXPROCS(0))
	Mem     int64 // max concurrent estimated memory bytes (0 = unlimited)
	DiskIO  int   // max concurrent disk I/O shares (default 4; DiskLow=0, DiskMed=1, DiskHigh=2)
	Shuffle int64 // non-zero (or HAO_SCHED_SHUFFLE env) shuffles ready-queue tie-breaking for determinism proofs
}

func (p Pool) normalize() Pool {
	if p.CPU <= 0 {
		p.CPU = max(1, runtime.GOMAXPROCS(0))
	}
	if p.DiskIO <= 0 {
		p.DiskIO = 4
	}
	if p.Shuffle == 0 {
		if raw := strings.TrimSpace(os.Getenv("HAO_SCHED_SHUFFLE")); raw != "" {
			if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
				p.Shuffle = n
			}
		}
	}
	return p
}

// SchedulePlan is a validated, acyclic task DAG with precomputed LRPF (Longest Remaining Path First) priorities.
type SchedulePlan struct {
	tasks   []Task
	index   map[work.StepID]int
	succ    [][]int
	inDeg   []int
	remPath []float64
	topo    []int
}

// BuildSchedule builds and validates the dependency DAG for TASKS before any work starts.
// It rejects cycles, duplicate IDs, policy edges without reasons, unordered dual-writers to the
// same Output key, and MountState violations across a MountSealBarrier.
func BuildSchedule(tasks []Task) (*SchedulePlan, error) {
	n := len(tasks)
	p := &SchedulePlan{
		tasks:   slices.Clone(tasks),
		index:   make(map[work.StepID]int, n),
		succ:    make([][]int, n),
		inDeg:   make([]int, n),
		remPath: make([]float64, n),
	}
	writers := map[string][]int{}
	barriers := []int{}

	for i, t := range p.tasks {
		if t.ID == "" {
			return nil, errors.New("schedule: task with empty ID")
		}
		if t.Run == nil {
			return nil, fmt.Errorf("schedule: task %q has nil Run func", t.ID)
		}
		if _, dup := p.index[t.ID]; dup {
			return nil, fmt.Errorf("schedule: duplicate task ID %q", t.ID)
		}
		p.index[t.ID] = i
		for _, out := range t.Outputs {
			if out == "" {
				continue
			}
			if !slices.Contains(writers[out], i) {
				writers[out] = append(writers[out], i)
			}
		}
		if t.MountState == MountSealBarrier {
			barriers = append(barriers, i)
		}
	}

	edgeSeen := make([]map[int]bool, n)
	addEdge := func(u, v int) {
		if u == v {
			return
		}
		if edgeSeen[u] == nil {
			edgeSeen[u] = map[int]bool{}
		}
		if !edgeSeen[u][v] {
			edgeSeen[u][v] = true
			p.succ[u] = append(p.succ[u], v)
			p.inDeg[v]++
		}
	}

	// 1. Explicit policy edges (each must carry a non-empty reason).
	for i, t := range p.tasks {
		for _, pe := range t.After {
			if strings.TrimSpace(pe.Reason) == "" {
				return nil, fmt.Errorf("schedule: policy edge %q -> %q requires a non-empty reason", pe.After, t.ID)
			}
			u, ok := p.index[pe.After]
			if !ok {
				return nil, fmt.Errorf("schedule: task %q depends on unknown task %q", t.ID, pe.After)
			}
			addEdge(u, i)
		}
	}

	// 2. Data edges: any writer of key K precedes every other task reading key K.
	for i, t := range p.tasks {
		for _, in := range t.Inputs {
			for _, u := range writers[in] {
				if u != i {
					addEdge(u, i)
				}
			}
		}
	}

	// 3. Topological sort (Kahn's algorithm) to detect cycles fail-fast.
	inDeg := slices.Clone(p.inDeg)
	var ready []int
	for i := range n {
		if inDeg[i] == 0 {
			ready = append(ready, i)
		}
	}
	for len(ready) > 0 {
		u := ready[0]
		ready = ready[1:]
		p.topo = append(p.topo, u)
		for _, v := range p.succ[u] {
			inDeg[v]--
			if inDeg[v] == 0 {
				ready = append(ready, v)
			}
		}
	}
	if len(p.topo) != n {
		var stuck []string
		for i := range n {
			if inDeg[i] > 0 {
				stuck = append(stuck, string(p.tasks[i].ID))
			}
		}
		slices.Sort(stuck)
		return nil, fmt.Errorf("schedule: dependency cycle involving %s", strings.Join(stuck, ", "))
	}

	// 4. Transitive reachability (reverse topo) + LRPF critical-path lengths.
	reach := make([][]bool, n)
	for i := n - 1; i >= 0; i-- {
		u := p.topo[i]
		reach[u] = make([]bool, n)
		w := p.tasks[u].Weight
		if w <= 0 {
			w = 1.0
		}
		maxSucc := 0.0
		for _, v := range p.succ[u] {
			reach[u][v] = true
			for k := range n {
				if reach[v][k] {
					reach[u][k] = true
				}
			}
			if p.remPath[v] > maxSucc {
				maxSucc = p.remPath[v]
			}
		}
		p.remPath[u] = w + maxSucc
	}

	// 5. Reject unordered dual-writers on any declared Output key.
	for key, ws := range writers {
		if len(ws) < 2 {
			continue
		}
		for a := 0; a < len(ws); a++ {
			for b := a + 1; b < len(ws); b++ {
				u, v := ws[a], ws[b]
				if !reach[u][v] && !reach[v][u] {
					return nil, fmt.Errorf("schedule: unordered dual-writers %q and %q for output %q", p.tasks[u].ID, p.tasks[v].ID, key)
				}
			}
		}
	}

	// 6. Validate MountState barrier invariants: no MountSystemRW may follow MountSealBarrier,
	// and no MountSystemRO may precede MountSealBarrier.
	for _, b := range barriers {
		for i, t := range p.tasks {
			if i == b {
				continue
			}
			switch t.MountState {
			case MountSystemRW:
				if reach[b][i] || !reach[i][b] {
					return nil, fmt.Errorf("schedule: MountSystemRW task %q is not ordered before seal barrier %q", t.ID, p.tasks[b].ID)
				}
			case MountSystemRO:
				if reach[i][b] || !reach[b][i] {
					return nil, fmt.Errorf("schedule: MountSystemRO task %q is not ordered after seal barrier %q", t.ID, p.tasks[b].ID)
				}
			}
		}
	}

	return p, nil
}

// CriticalPath returns the total LRPF weight of the longest path in the validated schedule.
func (p *SchedulePlan) CriticalPath() float64 {
	best := 0.0
	for _, r := range p.remPath {
		if r > best {
			best = r
		}
	}
	return best
}

// Priority returns the LRPF remaining path weight for task ID.
func (p *SchedulePlan) Priority(id work.StepID) float64 {
	if i, ok := p.index[id]; ok {
		return p.remPath[i]
	}
	return 0
}

// Run executes the validated DAG respecting all dependencies, MountState locks, and bounded resource pools.
// On any task error or context cancellation, it cancels remaining work, waits for all in-flight tasks, and returns the first error.
func (p *SchedulePlan) Run(ctx context.Context, pool Pool) error {
	n := len(p.tasks)
	if n == 0 {
		return nil
	}
	pool = pool.normalize()
	var rng *rand.Rand
	if pool.Shuffle != 0 {
		rng = rand.New(rand.NewPCG(uint64(pool.Shuffle), uint64(pool.Shuffle)^0x9e3779b97f4a7c15))
	}

	schedCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	inDeg := slices.Clone(p.inDeg)
	var ready []int
	for i := range n {
		if inDeg[i] == 0 {
			ready = append(ready, i)
		}
	}

	type doneMsg struct {
		idx int
		cpu int
		err error
	}
	doneCh := make(chan doneMsg, n)

	running := 0
	completed := 0
	usedCPU := 0
	var usedMem int64
	usedDisk := 0
	rwActive := 0
	roActive := 0
	barrierActive := false
	var firstErr error

	sortReady := func() {
		if rng != nil {
			rng.Shuffle(len(ready), func(i, j int) { ready[i], ready[j] = ready[j], ready[i] })
			return
		}
		slices.SortFunc(ready, func(a, b int) int {
			if c := cmp.Compare(p.remPath[b], p.remPath[a]); c != 0 {
				return c
			}
			return strings.Compare(string(p.tasks[a].ID), string(p.tasks[b].ID))
		})
	}

	canAdmit := func(u int) (int, bool) {
		t := p.tasks[u]
		if barrierActive {
			return 0, false
		}
		switch t.MountState {
		case MountSealBarrier:
			if running > 0 {
				return 0, false
			}
		case MountSystemRW:
			if roActive > 0 {
				return 0, false
			}
		case MountSystemRO:
			if rwActive > 0 {
				return 0, false
			}
		}
		reqCPU := max(1, t.CPU)
		if reqCPU > pool.CPU {
			reqCPU = pool.CPU
		}
		// Deadlock guard: when nothing is running, always admit the highest-priority ready task.
		if running == 0 {
			return reqCPU, true
		}
		if usedCPU+reqCPU > pool.CPU {
			return 0, false
		}
		if pool.Mem > 0 && t.Mem > 0 && usedMem+t.Mem > pool.Mem {
			return 0, false
		}
		if usedDisk+t.Disk.shares() > pool.DiskIO {
			return 0, false
		}
		return reqCPU, true
	}

	admitAll := func() {
		if firstErr != nil || schedCtx.Err() != nil {
			return
		}
		sortReady()
		kept := ready[:0]
		for _, u := range ready {
			grantCPU, ok := canAdmit(u)
			if !ok {
				kept = append(kept, u)
				continue
			}
			t := p.tasks[u]
			running++
			usedCPU += grantCPU
			usedMem += t.Mem
			usedDisk += t.Disk.shares()
			switch t.MountState {
			case MountSystemRW:
				rwActive++
			case MountSystemRO:
				roActive++
			case MountSealBarrier:
				barrierActive = true
			}
			go func(idx, cpu int, task Task) {
				err := guard(func() error { return task.Run(schedCtx, Budget{CPU: cpu}) })
				doneCh <- doneMsg{idx: idx, cpu: cpu, err: err}
			}(u, grantCPU, t)
		}
		ready = kept
	}

	admitAll()
	for running > 0 {
		msg := <-doneCh
		t := p.tasks[msg.idx]
		running--
		completed++
		usedCPU -= msg.cpu
		usedMem -= t.Mem
		usedDisk -= t.Disk.shares()
		switch t.MountState {
		case MountSystemRW:
			rwActive--
		case MountSystemRO:
			roActive--
		case MountSealBarrier:
			barrierActive = false
		}
		if msg.err != nil && firstErr == nil {
			firstErr = msg.err
			cancel(msg.err)
		}
		if firstErr == nil && schedCtx.Err() == nil {
			for _, v := range p.succ[msg.idx] {
				inDeg[v]--
				if inDeg[v] == 0 {
					ready = append(ready, v)
				}
			}
			admitAll()
		}
	}

	if firstErr != nil {
		return firstErr
	}
	if err := context.Cause(ctx); err != nil {
		return err
	}
	if completed != n {
		return fmt.Errorf("schedule: %d of %d tasks did not complete", n-completed, n)
	}
	return nil
}

// Schedule validates and executes TASKS with bounded resource POOL under CTX.
func Schedule(ctx context.Context, tasks []Task, pool Pool) error {
	plan, err := BuildSchedule(tasks)
	if err != nil {
		return err
	}
	return plan.Run(ctx, pool)
}

// Schedule validates and executes TASKS within this Run's context.
func (r *Run) Schedule(tasks []Task, pool Pool) error {
	return Schedule(r.ctx, tasks, pool)
}
