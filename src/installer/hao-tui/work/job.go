package work

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
)

// Pace is how often a job's events are delivered: often enough to look alive, never once per megabyte.
const Pace = 80 * time.Millisecond

// cleanupTime is how long everything a job has to undo may take together.
const cleanupTime = 45 * time.Second

// ErrStopped is why a job ended when the person stopped it.
var ErrStopped = errors.New("stopped")

// Job is one running piece of work. The app owns at most one: every way of leaving the app stops it and waits for it.
type Job struct {
	plan    Plan
	steps   map[StepID]bool // known steps, and whether they ended
	cancel  context.CancelCauseFunc
	out     chan []Event
	done    chan struct{}
	gone    chan struct{}
	leave   sync.Once
	err     error
	now     func() time.Time
	sampler *procSampler

	mu      sync.Mutex
	queue   []Event
	latest  map[StepID]int // where the undelivered Progress of a step is in queue
	lines   []int          // where the undelivered lines are
	dropped int
	cleanup []undo
	queued  *queue
	keepers []Keeper

	attended bool
}

// Cleanup levels for Run.UndoAt: lower levels unwind before higher ones, LIFO within each level.
const (
	UndoTemp    = 10 // temporary files and scratch folders
	UndoMount   = 20 // mounted volumes
	UndoDetach  = 30 // attached disk images
	UndoDefault = 30 // default level used by Run.Undo (preserves pure LIFO among plain Undo calls)
	UndoWorkDir = 40 // top-level work directory and caffeinate
)

type undo struct {
	level int
	what  string
	fn    func(context.Context) error
}

// maxLines is how many undelivered log lines are kept; the oldest go first, and the log says how many.
const maxLines = 1000

// Begin starts FN as a job with PLAN. FN runs the plan's steps through Run.Step and returns when its context ends.
func Begin(parent context.Context, plan Plan, fn func(*Run) error, opts ...Option) *Job {
	t := time.NewTicker(Pace)
	return begin(parent, plan, fn, t.C, t.Stop, time.Now, opts...)
}

func begin(parent context.Context, plan Plan, fn func(*Run) error, tick <-chan time.Time, stopTick func(), now func() time.Time, opts ...Option) *Job {
	ctx, cancel := context.WithCancelCause(parent)
	j := &Job{plan: plan, steps: map[StepID]bool{}, cancel: cancel, out: make(chan []Event), done: make(chan struct{}),
		gone: make(chan struct{}), now: now, sampler: newProcSampler(), latest: map[StepID]int{}}
	for _, s := range plan.Steps {
		j.steps[s.ID] = false
	}
	for _, o := range opts {
		o(j)
	}
	j.put(Began{Plan: plan, At: now()})
	go j.deliver(tick, stopTick)
	go func() {
		err := guard(func() error { return fn(&Run{job: j, ctx: ctx}) })
		if err == nil {
			err = j.unfinished()
		}
		if ctx.Err() != nil && err != nil {
			err = errors.Join(context.Cause(ctx), err)
		}
		err = errors.Join(err, j.undoAll())
		j.err = err
		j.put(Finished{Err: err, At: now()})
		j.sampler.close()
		cancel(nil)
		j.mu.Lock()
		keepers := j.keepers
		j.mu.Unlock()
		for _, k := range keepers {
			_ = guard(k.Close)
		}
		close(j.done)
	}()
	return j
}

// Events delivers what happened since the last delivery, in order, and is closed after Finished.
func (j *Job) Events() <-chan []Event { return j.out }

// Plan is the job's plan.
func (j *Job) Plan() Plan { return j.plan }

// Stop asks the job to end. It returns at once: Finished arrives, and Wait returns, when everything is cleaned up.
func (j *Job) Stop() { j.cancel(ErrStopped) }

// Done is closed when the work has ended and cleaned up.
func (j *Job) Done() <-chan struct{} { return j.done }

// Wait waits for the end and returns how it ended. Nobody has to be reading Events.
func (j *Job) Wait() error {
	<-j.done
	j.leave.Do(func() { close(j.gone) })
	return j.err
}

// unfinished names planned steps that never ran: a job that skipped one has not done what it said.
func (j *Job) unfinished() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, s := range j.plan.Steps {
		if !j.steps[s.ID] {
			return fmt.Errorf("the step %q never ran", s.Name)
		}
	}
	return nil
}

func (j *Job) undoAll() error {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTime)
	defer cancel()
	var errs []error
	for {
		j.mu.Lock()
		n := len(j.cleanup)
		if n == 0 {
			j.mu.Unlock()
			return errors.Join(errs...)
		}
		// Pick the last-registered entry with the lowest cleanup level (ascending level, LIFO within level).
		pick := n - 1
		for i := n - 2; i >= 0; i-- {
			if j.cleanup[i].level < j.cleanup[pick].level {
				pick = i
			}
		}
		u := j.cleanup[pick]
		j.cleanup = append(j.cleanup[:pick], j.cleanup[pick+1:]...)
		j.mu.Unlock()
		if err := guard(func() error { return u.fn(ctx) }); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", u.what, err))
		}
	}
}

// Keeper gets every event of a job as it happens, in order, whoever reads the job. Event must not wait for anything. Close comes
// after Finished and before the job is done.
type Keeper interface {
	Event(Event)
	Close() error
}

// Keep gives every event from now on to K, and first the plan.
func (r *Run) Keep(k Keeper) {
	r.job.mu.Lock()
	defer r.job.mu.Unlock()
	k.Event(Began{Plan: r.job.plan, At: r.job.now()})
	r.job.keepers = append(r.job.keepers, k)
}

// put adds E to what is delivered next. A newer Progress takes the place of an undelivered one of the same step.
func (j *Job) put(e Event) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, k := range j.keepers {
		k.Event(e)
	}
	switch e := e.(type) {
	case Progress:
		if i, ok := j.latest[e.Step]; ok {
			j.queue[i] = e
			return
		}
		j.latest[e.Step] = len(j.queue)
	case Start:
		delete(j.latest, e.Step)
	case Held:
		delete(j.latest, e.Step)
	case End:
		delete(j.latest, e.Step)
		j.steps[e.Step] = true
	case Line:
		if len(j.lines) == maxLines {
			j.queue[j.lines[0]] = nil
			j.lines = j.lines[1:]
			j.dropped++
		}
		j.lines = append(j.lines, len(j.queue))
	}
	j.queue = append(j.queue, e)
}

func (j *Job) take() []Event {
	j.mu.Lock()
	defer j.mu.Unlock()
	var out []Event
	if j.dropped > 0 {
		out = append(out, Line{Level: Warn, Text: fmt.Sprintf("%d earlier lines are only in the log file", j.dropped), At: j.now()})
	}
	for _, e := range j.queue {
		if e != nil {
			out = append(out, e)
		}
	}
	j.queue, j.lines, j.dropped = nil, nil, 0
	clear(j.latest)
	return out
}

func (j *Job) deliver(tick <-chan time.Time, stopTick func()) {
	defer stopTick()
	defer close(j.out)
	send := func() bool {
		batch := j.take()
		if len(batch) == 0 {
			return true
		}
		select {
		case j.out <- batch:
			return true
		case <-j.gone:
			return false
		}
	}
	for {
		select {
		case <-tick:
			if !send() {
				return
			}
		case <-j.done:
			send()
			return
		}
	}
}

// guard turns a panic into an error: a fault in one step must not take the screen down with the drive half written.
func guard(fn func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("a fault in hao: %v\n%s", p, debug.Stack())
		}
	}()
	return fn()
}

// Run is the job as its work sees it.
type Run struct {
	job *Job
	ctx context.Context
}

// Context ends when the job is stopped.
func (r *Run) Context() context.Context { return r.ctx }

// Log adds a line to the log that belongs to no step.
func (r *Run) Log(level Level, text string) {
	r.job.put(Line{Level: level, Text: text, At: r.job.now()})
}

// Undo registers FN for the end of the job, whether it succeeds, fails or is stopped: detach an image, remove a half
// written file. The last one registered runs first within its cleanup level.
func (r *Run) Undo(what string, fn func(context.Context) error) {
	r.UndoAt(UndoDefault, what, fn)
}

// UndoAt registers FN at cleanup LEVEL (ascending level, LIFO within each level) so concurrent steps always unwind
// temp files before unmounts before disk detaches regardless of registration order.
func (r *Run) UndoAt(level int, what string, fn func(context.Context) error) {
	r.job.mu.Lock()
	defer r.job.mu.Unlock()
	r.job.cleanup = append(r.job.cleanup, undo{level: level, what: what, fn: fn})
}

// canRun says why ID cannot be run as a step, or nil.
func (j *Job) canRun(id StepID) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if ended, known := j.steps[id]; !known || ended {
		return fmt.Errorf("a fault in hao: step %q is not in the plan, or ran already", id)
	}
	return nil
}

// Step runs FN as the planned step ID. It sends the step's Start and, whatever happens, its End. An ID outside the plan
// is a fault in hao.
func (r *Run) Step(id StepID, fn func(context.Context, *Report) error) error {
	if err := r.job.canRun(id); err != nil {
		return err
	}
	r.job.put(Start{Step: id, At: r.job.now()})
	e := r.call(r.ctx, id, fn)
	r.job.put(e)
	return e.Err
}

// call runs FN for the step ID and says how it ended.
func (r *Run) call(ctx context.Context, id StepID, fn func(context.Context, *Report) error) End {
	rep := &Report{run: &Run{job: r.job, ctx: ctx}, step: id, phases: 1}
	sp := r.job.sampler.openSpan(r.job.now())
	err := context.Cause(ctx)
	if err == nil {
		err = guard(func() error { return fn(ctx, rep) })
	}
	at := r.job.now()
	rep.mu.Lock()
	defer rep.mu.Unlock()
	end := End{Step: id, State: Done, Err: err, Note: rep.note, At: at, Metrics: sp.finish(at, rep.reportedBytes())}
	switch {
	case err != nil && ctx.Err() != nil:
		end.State = Stopped
	case err != nil:
		end.State = Failed
	case rep.kept:
		end.State = Kept
	}
	return end
}

// Parallel runs FNS, at most LIMIT at a time. The first error stops the others, and is returned.
func (r *Run) Parallel(limit int, fns ...func(*Run) error) error {
	g, ctx := errgroup.WithContext(r.ctx)
	g.SetLimit(limit)
	for _, fn := range fns {
		g.Go(func() error { return guard(func() error { return fn(&Run{job: r.job, ctx: ctx}) }) })
	}
	return g.Wait()
}
