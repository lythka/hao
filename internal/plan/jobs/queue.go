package jobs

import (
	"context"
	"errors"
	"fmt"
	"github.com/lythka/hao/internal/core/work"
	"sync"
)

// ErrPaused is why a call of an Item ended when the person paused it.
var ErrPaused = errors.New("paused")

// Item is one step of a Queue. Fn may be ended and called again: each call goes on from what the last one left.
type Item struct {
	ID work.StepID
	Fn func(context.Context, *work.Report) error
}

// Attended says that somebody watches the job and can answer for a step that failed: a Queue then keeps it for Resume and goes
// on with the others. Without it the first failure ends the queue.
func Attended(j *Job) { j.attended = true }

// Option changes how a job runs.
type Option func(*Job)

type queue struct {
	mu     sync.Mutex
	items  []*queued
	wake   chan struct{} // there is something to look at
	closed bool
}

type queued struct {
	Item
	state   work.State
	paused  bool // what the person wants; a running call takes a moment to end
	started bool
	err     error
	end     context.CancelCauseFunc // ends the running call
}

func (q *queue) look() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// Pause holds steps of the running Queue: what they have is kept, and the next waiting one takes the free place. Other steps
// do not change.
func (j *Job) Pause(ids ...work.StepID) { j.steer(true, ids) }

// Resume lets paused steps go on, and failed ones try again, as soon as there is a place.
func (j *Job) Resume(ids ...work.StepID) { j.steer(false, ids) }

func (j *Job) steer(pause bool, ids []work.StepID) {
	j.mu.Lock()
	q := j.queued
	j.mu.Unlock()
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	for _, id := range ids {
		for _, x := range q.items {
			if x.ID != id {
				continue
			}
			switch {
			case pause && x.state == work.Waiting:
				x.paused = true
				j.hold(x, work.Paused, nil)
			case pause && x.state == work.Running:
				x.paused = true
				x.end(ErrPaused)
			case !pause && x.state == work.Running:
				x.paused = false // it goes back to waiting when its call has ended
			case !pause && (x.state == work.Paused || x.state == work.Failed):
				x.paused = false
				j.hold(x, work.Waiting, nil)
			}
		}
	}
	q.look()
}

// hold sets X to a state in which it does not run and has not ended; its queue is locked.
func (j *Job) hold(x *queued, s work.State, err error) {
	x.state, x.err = s, err
	j.put(work.Held{Step: x.ID, State: s, Err: err, At: j.now()})
}

// Queue runs ITEMS as steps, at most LIMIT at a time, the first ones first. Job.Pause and Job.Resume steer it. It returns when
// every item is done, when one failed and nobody can have it tried again, or when the job is stopped. A job has one queue at a
// time.
func (r *Run) Queue(limit int, items ...Item) error {
	j := r.job
	q := &queue{wake: make(chan struct{}, 1)}
	seen := map[work.StepID]bool{}
	for _, it := range items {
		if err := j.canRun(it.ID); err != nil {
			return err
		}
		if seen[it.ID] {
			return fmt.Errorf("a fault in hao: step %q is in the queue twice", it.ID)
		}
		seen[it.ID] = true
		q.items = append(q.items, &queued{Item: it})
	}
	ctx, stop := context.WithCancelCause(r.ctx)
	defer stop(nil)
	j.mu.Lock()
	j.queued = q
	j.mu.Unlock()

	ended := make(chan struct{}, len(items))
	running := 0
	var failed error
	for {
		q.mu.Lock()
		for _, x := range q.items {
			if x.state == work.Failed && !j.attended && failed == nil {
				failed = x.err
				stop(failed)
			}
		}
		open := false
		for _, x := range q.items {
			if x.state == work.Waiting && running < limit && ctx.Err() == nil {
				running++
				r.start(ctx, q, x, ended)
			}
			open = open || !x.state.Ended() || x.state == work.Failed
		}
		if running == 0 && (!open || ctx.Err() != nil) {
			q.closed = true
			q.finish(j)
			q.mu.Unlock()
			if failed == nil && ctx.Err() != nil {
				failed = context.Cause(ctx)
			}
			return failed
		}
		q.mu.Unlock()
		select {
		case <-ended:
			running--
		case <-q.wake:
		case <-ctx.Done():
			if running > 0 {
				<-ended
				running--
			}
		}
	}
}

// start calls X; its queue is locked.
func (r *Run) start(ctx context.Context, q *queue, x *queued, ended chan<- struct{}) {
	j := r.job
	ctx, x.end = context.WithCancelCause(ctx)
	x.state, x.started = work.Running, true
	j.put(work.Start{Step: x.ID, At: j.now()})
	go func() {
		e := r.call(ctx, x.ID, x.Fn)
		q.mu.Lock()
		switch {
		case e.State.OK():
			x.state = e.State
			j.put(e)
		case errors.Is(context.Cause(ctx), ErrPaused) && x.paused:
			j.hold(x, work.Paused, nil)
		case errors.Is(context.Cause(ctx), ErrPaused):
			j.hold(x, work.Waiting, nil)
		case e.State == work.Stopped:
			x.state = work.Stopped
			j.put(e)
		default:
			j.hold(x, work.Failed, e.Err)
		}
		q.mu.Unlock()
		x.end(nil)
		ended <- struct{}{}
	}()
}

// finish gives every item that was begun its end; the queue is locked.
func (q *queue) finish(j *Job) {
	for _, x := range q.items {
		switch {
		case x.state == work.Failed:
			j.put(work.End{Step: x.ID, State: work.Failed, Err: x.err, At: j.now()})
		case x.started && !x.state.Ended():
			x.state = work.Stopped
			j.put(work.End{Step: x.ID, State: work.Stopped, At: j.now()})
		}
	}
}
