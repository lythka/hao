package work

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"sync"
	"time"
)

// Capture collects the events, progress, logs, and cleanups of a standalone step without needing a full job runner.
type Capture struct {
	Events   []Event
	Log      []string
	State    State
	Phase    string
	Item     string
	Unit     string
	Done     int64
	Total    int64
	Fraction float64
	Note     string
	Err      error
	LastEnd  End

	mu      sync.Mutex
	ctx     context.Context
	now     func() time.Time
	onEvent func(Event)
	cleanup []captureUndo
}

type captureUndo struct {
	level int
	what  string
	fn    func(context.Context) error
}

// NewCapture creates a Capture with an optional event callback.
func NewCapture(ctx context.Context, onEvent func(Event)) *Capture {
	return &Capture{ctx: ctx, now: time.Now, onEvent: onEvent}
}

func (c *Capture) Put(e Event) {
	c.mu.Lock()
	c.Events = append(c.Events, e)
	switch ev := e.(type) {
	case Progress:
		c.Phase, c.Item, c.Unit = ev.Phase, ev.Item, ev.Unit
		c.Done, c.Total, c.Fraction = ev.Done, ev.Total, ev.Fraction
	case Line:
		c.Log = append(c.Log, ev.Text)
	case End:
		c.LastEnd = ev
		c.State, c.Note, c.Err = ev.State, ev.Note, ev.Err
		if ev.State.OK() {
			c.Fraction = 1
		}
	}
	cb := c.onEvent
	c.mu.Unlock()
	if cb != nil {
		cb(e)
	}
}

func (c *Capture) Now() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *Capture) Context() context.Context { return c.ctx }

func (c *Capture) UndoAt(level int, what string, fn func(context.Context) error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cleanup = append(c.cleanup, captureUndo{level: level, what: what, fn: fn})
}

func (c *Capture) OpenSpan(time.Time) func(time.Time, int64) *Metrics { return nil }

// Unwind runs all registered cleanups in ascending level order, LIFO within each level.
func (c *Capture) Unwind(ctx context.Context) error {
	var errs []error
	for {
		c.mu.Lock()
		n := len(c.cleanup)
		if n == 0 {
			c.mu.Unlock()
			return errors.Join(errs...)
		}
		pick := n - 1
		for i := n - 2; i >= 0; i-- {
			if c.cleanup[i].level < c.cleanup[pick].level {
				pick = i
			}
		}
		u := c.cleanup[pick]
		c.cleanup = append(c.cleanup[:pick], c.cleanup[pick+1:]...)
		c.mu.Unlock()
		if err := guardStep(func() error { return u.fn(ctx) }); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", u.what, err))
		}
	}
}

func guardStep(fn func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("a fault in hao: %v\n%s", p, debug.Stack())
		}
	}()
	return fn()
}

// RunStep runs FN as a single step, capturing its events, final state, and unwinding any registered cleanups.
func RunStep(ctx context.Context, id StepID, fn func(context.Context, *Report) error) (*Capture, error) {
	return RunStepWith(ctx, id, nil, fn)
}

// RunStepWith runs FN as a single step with an optional synchronous event callback, recovering panics and unwinding cleanups.
func RunStepWith(ctx context.Context, id StepID, onEvent func(Event), fn func(context.Context, *Report) error) (*Capture, error) {
	c := NewCapture(ctx, onEvent)
	c.Put(Start{Step: id, At: c.Now()})
	rep := NewReport(id, c)
	err := context.Cause(ctx)
	if err == nil {
		err = guardStep(func() error { return fn(ctx, rep) })
	}
	note, kept, _ := rep.Summary()
	state := Done
	switch {
	case err != nil && ctx.Err() != nil:
		state = Stopped
	case err != nil:
		state = Failed
	case kept:
		state = Kept
	}
	c.Put(End{Step: id, State: state, Err: err, Note: note, At: c.Now()})
	if ctx.Err() != nil && err != nil {
		err = errors.Join(context.Cause(ctx), err)
	}
	undoCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if uerr := c.Unwind(undoCtx); uerr != nil {
		err = errors.Join(err, uerr)
	}
	return c, err
}
