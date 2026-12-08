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
	plan   Plan
	steps  map[StepID]bool // known steps, and whether they ended
	cancel context.CancelCauseFunc
	out    chan []Event
	done   chan struct{}
	gone   chan struct{}
	leave  sync.Once
	err    error
	now    func() time.Time

	mu      sync.Mutex
	queue   []Event
	latest  map[StepID]int // where the undelivered Progress of a step is in queue
	lines   []int          // where the undelivered lines are
	dropped int
	cleanup []undo
}

type undo struct {
	what string
	fn   func(context.Context) error
}

// maxLines is how many undelivered log lines are kept; the oldest go first, and the log says how many.
const maxLines = 1000

// Begin starts FN as a job with PLAN. FN runs the plan's steps through Run.Step and returns when its context ends.
func Begin(parent context.Context, plan Plan, fn func(*Run) error) *Job {
	t := time.NewTicker(Pace)
	return begin(parent, plan, fn, t.C, t.Stop, time.Now)
}

func begin(parent context.Context, plan Plan, fn func(*Run) error, tick <-chan time.Time, stopTick func(), now func() time.Time) *Job {
	ctx, cancel := context.WithCancelCause(parent)
	j := &Job{plan: plan, steps: map[StepID]bool{}, cancel: cancel, out: make(chan []Event), done: make(chan struct{}),
		gone: make(chan struct{}), now: now, latest: map[StepID]int{}}
	for _, s := range plan.Steps {
		j.steps[s.ID] = false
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
		cancel(nil)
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
		u := j.cleanup[n-1]
		j.cleanup = j.cleanup[:n-1]
		j.mu.Unlock()
		if err := guard(func() error { return u.fn(ctx) }); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", u.what, err))
		}
	}
}

// put adds E to what is delivered next. A newer Progress takes the place of an undelivered one of the same step.
func (j *Job) put(e Event) {
	j.mu.Lock()
	defer j.mu.Unlock()
	switch e := e.(type) {
	case Progress:
		if i, ok := j.latest[e.Step]; ok {
			j.queue[i] = e
			return
		}
		j.latest[e.Step] = len(j.queue)
	case Start:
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
// written file. The last one registered runs first.
func (r *Run) Undo(what string, fn func(context.Context) error) {
	r.job.mu.Lock()
	defer r.job.mu.Unlock()
	r.job.cleanup = append(r.job.cleanup, undo{what, fn})
}

// Step runs FN as the planned step ID. It sends the step's Start and, whatever happens, its End. An ID outside the plan
// is a fault in hao.
func (r *Run) Step(id StepID, fn func(context.Context, *Report) error) error {
	r.job.mu.Lock()
	ended, known := r.job.steps[id]
	r.job.mu.Unlock()
	if !known || ended {
		return fmt.Errorf("a fault in hao: step %q is not in the plan, or ran already", id)
	}
	rep := &Report{run: r, step: id, phases: 1}
	r.job.put(Start{Step: id, At: r.job.now()})
	err := context.Cause(r.ctx)
	if err == nil {
		err = guard(func() error { return fn(r.ctx, rep) })
	}
	end := End{Step: id, State: Done, Err: err, At: r.job.now()}
	rep.mu.Lock()
	end.Note = rep.note
	switch {
	case err != nil && r.ctx.Err() != nil:
		end.State = Stopped
	case err != nil:
		end.State = Failed
	case rep.kept:
		end.State = Kept
	}
	rep.mu.Unlock()
	r.job.put(end)
	return err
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
