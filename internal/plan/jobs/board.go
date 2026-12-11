package jobs

import (
	"github.com/lythka/hao/internal/core/work"
	"time"
)

// Board is a job as its events tell it: what the app draws, what plain output prints and what tests check. It is the one
// place events are folded.
type Board struct {
	Plan     work.Plan
	Began    time.Time
	Finished bool
	Err      error
	At       time.Time // the newest event
	steps    map[work.StepID]*StepView
	still    time.Time     // since when everything is paused
	rested   time.Duration // how long it was before: not a part of the pace
}

// StepView is one step now.
type StepView struct {
	work.Step
	Source      work.Source // its layer's
	State       work.State
	Phase, Item string
	Done, Total int64
	Unit        string  // what Done and Total count: "libraries", "shaders"; empty: bytes
	Fraction    float64 // 0 to 1 of the step, from what it counts; 0 while nothing is countable
	Rate        float64 // bytes per second in this phase; 0 when it counts something else
	Note        string
	Err         error
	Start, End  time.Time
	rateAt      time.Time
	rateDone    int64
}

// Counted reports a running step with a real fraction to show.
func (v StepView) Counted() bool { return v.State == work.Running && v.Total > 0 }

// LayerView is one layer now.
type LayerView struct {
	work.Layer
	State    work.State
	Fraction float64    // finished steps by weight, plus the real fraction of running ones
	Running  []StepView // what is running in it
}

// Apply folds one event in.
func (b *Board) Apply(e work.Event) {
	switch e := e.(type) {
	case work.Began:
		*b = Board{Plan: e.Plan, Began: e.At, At: e.At, steps: map[work.StepID]*StepView{}}
		from := map[work.LayerID]work.Source{}
		for _, l := range e.Plan.Layers {
			from[l.ID] = l.Source
		}
		for _, s := range e.Plan.Steps {
			b.steps[s.ID] = &StepView{Step: s, Source: from[s.Layer]}
		}
	case work.Start:
		if v := b.step(e.Step, e.At); v != nil {
			v.State, v.Err = work.Running, nil
			if v.Start.IsZero() {
				v.Start = e.At
			}
		}
		b.rested += b.resting(e.At)
		b.still = time.Time{}
	case work.Held:
		if v := b.step(e.Step, e.At); v != nil {
			v.State, v.Err, v.Rate, v.rateAt = e.State, e.Err, 0, time.Time{}
		}
		if b.still.IsZero() && b.Idle() {
			b.still = e.At
		}
	case work.Progress:
		v := b.step(e.Step, e.At)
		if v == nil || v.State.Ended() {
			return
		}
		if e.Phase != v.Phase || e.Done < v.rateDone || v.rateAt.IsZero() || e.Unit != "" {
			v.Rate, v.rateAt, v.rateDone = 0, e.At, e.Done
		} else if dt := e.At.Sub(v.rateAt).Seconds(); dt >= 0.5 { // smoothed over a few seconds, so it can be read
			now := float64(e.Done-v.rateDone) / dt
			if v.Rate == 0 {
				v.Rate = now
			} else {
				v.Rate += (now - v.Rate) * min(1, dt/3)
			}
			v.rateAt, v.rateDone = e.At, e.Done
		}
		v.Phase, v.Item, v.Done, v.Total, v.Unit, v.Fraction = e.Phase, e.Item, e.Done, e.Total, e.Unit, e.Fraction
	case work.End:
		if v := b.step(e.Step, e.At); v != nil {
			v.State, v.Note, v.Err, v.End = e.State, e.Note, e.Err, e.At
			if e.State.OK() {
				v.Fraction = 1
			}
		}
	case work.Line:
		b.At = e.At
	case work.Finished:
		b.Finished, b.Err, b.At = true, e.Err, e.At
	}
}

// Idle reports a job in which nothing runs although it has not ended: it waits for the person.
func (b *Board) Idle() bool {
	held := false
	for _, v := range b.steps {
		if v.State == work.Running {
			return false
		}
		held = held || v.State == work.Paused || v.State == work.Failed
	}
	return held && !b.Finished
}

// resting is how long everything has been paused by NOW.
func (b *Board) resting(now time.Time) time.Duration {
	if b.still.IsZero() {
		return 0
	}
	return now.Sub(b.still)
}

func (b *Board) step(id work.StepID, at time.Time) *StepView {
	b.At = at
	return b.steps[id]
}

// Step is the step ID now.
func (b *Board) Step(id work.StepID) StepView {
	if v := b.steps[id]; v != nil {
		return *v
	}
	return StepView{}
}

// Steps are the steps of a layer, in plan order; LAYER "" is all of them.
func (b *Board) Steps(layer work.LayerID) []StepView {
	var out []StepView
	for _, s := range b.Plan.Steps {
		if layer == "" || s.Layer == layer {
			out = append(out, *b.steps[s.ID])
		}
	}
	return out
}

// Layers are the layers that have steps, bottom first. An empty layer is not drawn.
func (b *Board) Layers() []LayerView {
	var out []LayerView
	for _, l := range b.Plan.Layers {
		steps := b.Steps(l.ID)
		if len(steps) == 0 {
			continue
		}
		v := LayerView{Layer: l, Fraction: filled(steps), State: work.Done}
		kept := true
		for _, s := range steps {
			kept = kept && s.State == work.Kept
			if s.State == work.Running {
				v.Running = append(v.Running, s)
			}
		}
		for _, s := range steps { // the state that matters most wins
			switch {
			case s.State == work.Failed:
				v.State = work.Failed
			case s.State == work.Stopped && v.State != work.Failed:
				v.State = work.Stopped
			case s.State == work.Running && v.State != work.Failed && v.State != work.Stopped:
				v.State = work.Running
			case s.State == work.Paused && (v.State == work.Done || v.State == work.Waiting):
				v.State = work.Paused
			case s.State == work.Waiting && v.State == work.Done:
				v.State = work.Waiting
			}
		}
		if kept {
			v.State = work.Kept
		}
		out = append(out, v)
	}
	return out
}

func filled(steps []StepView) float64 {
	var have, all float64
	for _, s := range steps {
		w := max(s.Weight, 0.01)
		all += w
		have += w * s.Fraction
	}
	if all == 0 {
		return 0
	}
	return have / all
}

// Fraction is the whole job, by the steps' weights.
func (b *Board) Fraction() float64 { return filled(b.Steps("")) }

// Left is the time left as a range from this run's own pace, and false while there is too little to go on. Steps an
// earlier run did are not work, so they do not count.
func (b *Board) Left(now time.Time) (lo, hi time.Duration, ok bool) {
	var have, all float64
	for _, s := range b.Steps("") {
		if s.State == work.Kept {
			continue
		}
		w := max(s.Weight, 0.01)
		all += w
		have += w * s.Fraction
	}
	el := now.Sub(b.Began) - b.rested - b.resting(now)
	if b.Finished || b.Idle() || all == 0 || have/all < 0.03 || el < 20*time.Second {
		return 0, 0, false
	}
	f := have / all
	rest := el.Seconds() * (1 - f) / f
	spread := 0.15 + 0.35*(1-f) // wide at first, narrowing as the run goes
	sec := func(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }
	return sec(rest * (1 - spread)), sec(rest * (1 + spread)), true
}
