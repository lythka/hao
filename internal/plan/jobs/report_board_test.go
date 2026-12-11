package jobs

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"testing"

	"github.com/lythka/hao/internal/core/work"
)

// keep is a Keeper that has every event, also the Progress a slow reader would never see.
type keep struct {
	events []work.Event
	each   func(work.Event)
}

func (k *keep) Event(e work.Event) {
	k.events = append(k.events, e)
	if k.each != nil {
		k.each(e)
	}
}
func (k *keep) Close() error { return nil }

func actReport(p *work.Report, r *rand.Rand, first bool) {
	n := func(max int64) int64 { return r.Int64N(max+1) - max/8 }
	kind := r.IntN(12)
	if first {
		kind = 1
	}
	switch kind {
	case 0:
		p.Phases(r.IntN(6) - 1)
	case 1:
		shares := make([]float64, r.IntN(6))
		for i := range shares {
			shares[i] = r.Float64()*20 - 2
		}
		p.Weigh(shares...)
	case 2, 3:
		p.Phase("phase", n(1000))
	case 4, 5:
		p.PhaseOf("phase", "libraries", n(1000))
	case 6, 7, 8:
		p.Add(n(300))
	case 9, 10:
		p.Set(n(1200), n(1000))
	case 11:
		p.Item("item")
	}
}

// Whatever steps that weigh their phases do after that, a board's fraction never goes back, a step is whole only when
// it has ended well, and the job is whole only when every step has.
func TestTheBoardNeverGoesBackAndIsWholeOnlyAtTheEnd(t *testing.T) {
	boom := errors.New("boom")
	for seed := range uint64(300) {
		r := rand.New(rand.NewPCG(seed, 0x9a0))
		var steps []work.Step
		for i := range 1 + r.IntN(5) {
			steps = append(steps, work.Step{ID: work.StepID(fmt.Sprint("s", i)), Layer: work.LayerID(fmt.Sprint("l", i%2)), Weight: 0.01 + r.Float64()*100})
		}
		plan := work.Plan{Layers: []work.Layer{{ID: "l0"}, {ID: "l1"}}, Steps: steps}
		var b Board
		var problems []string
		last, lastOf, lastLayer := 0.0, map[work.StepID]float64{}, map[work.LayerID]float64{}
		k := keep{each: func(e work.Event) {
			b.Apply(e)
			whole := true
			for _, v := range b.Steps("") {
				if v.Fraction < lastOf[v.ID] || v.Fraction < 0 || v.Fraction > 1 || math.IsNaN(v.Fraction) {
					problems = append(problems, fmt.Sprintf("step %s went from %v to %v after %T", v.ID, lastOf[v.ID], v.Fraction, e))
				}
				if v.Fraction == 1 && !v.State.OK() {
					problems = append(problems, fmt.Sprintf("step %s is whole and %s", v.ID, v.State))
				}
				lastOf[v.ID] = v.Fraction
				whole = whole && v.State.OK()
			}
			for _, l := range b.Layers() {
				if l.Fraction < lastLayer[l.ID] {
					problems = append(problems, fmt.Sprintf("layer %s went back", l.ID))
				}
				lastLayer[l.ID] = l.Fraction
			}
			f := b.Fraction()
			if f < last || (f == 1) != whole {
				problems = append(problems, fmt.Sprintf("the job went from %v to %v after %T (every step done: %v)", last, f, e, whole))
			}
			last = f
		}}
		fails := r.IntN(4) == 0
		j := begin(context.Background(), plan, func(run *Run) error {
			run.Keep(&k)
			var fns []func(*Run) error
			for i, s := range steps {
				ops, seed2 := r.IntN(40), r.Uint64()
				bad := fails && i == len(steps)-1
				fns = append(fns, func(run *Run) error {
					return run.Step(s.ID, func(_ context.Context, p *work.Report) error {
						r := rand.New(rand.NewPCG(seed2, 1))
						for i := range ops {
							actReport(p, r, i == 0)
						}
						if bad {
							return boom
						}
						if r.IntN(5) == 0 {
							p.Keep()
						}
						return nil
					})
				})
			}
			if seed%2 == 0 {
				return run.Parallel(3, fns...)
			}
			var errs []error
			for _, fn := range fns {
				errs = append(errs, fn(run))
			}
			return errors.Join(errs...)
		}, nil, func() {}, clock())
		for range j.Events() {
		}
		err := j.Wait()
		if (err != nil) != fails {
			t.Fatalf("seed %d: %v", seed, err)
		}
		if !fails && b.Fraction() != 1 {
			problems = append(problems, fmt.Sprintf("every step is done and the job is at %v", b.Fraction()))
		}
		if len(problems) > 0 {
			t.Fatalf("seed %d: %d problems, the first: %s", seed, len(problems), problems[0])
		}
	}
}
