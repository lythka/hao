package work

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
)

// one runs FN as the step "one" and returns every Progress it sent, in order.
func one(t *testing.T, fn func(*Report)) []Progress {
	t.Helper()
	c, err := RunStep(context.Background(), "one", func(_ context.Context, p *Report) error {
		fn(p)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var out []Progress
	for _, e := range c.Events {
		if p, ok := e.(Progress); ok {
			out = append(out, p)
		}
	}
	return out
}

func TestWeighedPhasesAndUnits(t *testing.T) {
	got := one(t, func(p *Report) {
		p.Weigh(1, 6, 3)
		p.PhaseOf("listing", "files", 0) // no total: nothing to show yet
		p.Set(7, 0)
		p.Set(7, 10)
		p.PhaseOf("arranging libraries", "libraries", 400)
		p.Add(100)
		p.Item("QuartzCore")
		p.Add(300)
		p.Phase("checking", 1000)
		p.Add(500)
		p.Add(500)
	})
	var said []string
	for _, e := range got {
		said = append(said, fmt.Sprintf("%s %d/%d %q %.3f", e.Phase, e.Done, e.Total, e.Unit, e.Fraction))
	}
	want := []string{
		`listing 0/0 "files" 0.000`, `listing 7/0 "files" 0.000`, `listing 7/10 "files" 0.070`,
		`arranging libraries 0/400 "libraries" 0.100`, `arranging libraries 100/400 "libraries" 0.250`,
		`arranging libraries 100/400 "libraries" 0.250`, `arranging libraries 400/400 "libraries" 0.700`,
		`checking 0/1000 "" 0.700`, `checking 500/1000 "" 0.850`, `checking 1000/1000 "" 1.000`,
	}
	if fmt.Sprint(said) != fmt.Sprint(want) {
		t.Errorf("got\n%v\nwant\n%v", said, want)
	}
	if last := got[len(got)-1].Fraction; last >= 1 {
		t.Errorf("a step that still runs is whole: %v", last)
	}
}

// The callers from before weights and units get what they always got: the same share for each phase, and bytes.
func TestEqualSharesAndBytesAsBefore(t *testing.T) {
	got := one(t, func(p *Report) {
		p.Phases(2)
		p.Phase("downloading", 100)
		p.Add(50)
		p.Phase("checking", 100)
		p.Set(25, 100)
	})
	for i, want := range []float64{0, 0.25, 0.5, 0.625} {
		if e := got[i]; e.Unit != "" || math.Abs(e.Fraction-want) > 1e-12 {
			t.Errorf("%d: %+v, want fraction %v in bytes", i, e, want)
		}
	}
	got = one(t, func(p *Report) { p.Set(30, 40) }) // no phases at all: one
	if e := got[0]; e.Fraction != 0.75 || e.Unit != "" || e.Phase != "" {
		t.Errorf("%+v", e)
	}
	// Such a step is also whole as soon as its count is, and a count that starts again takes it back: callers and their
	// tests rely on the first. Only a step that weighs its phases or names a unit promises otherwise.
	got = one(t, func(p *Report) {
		p.Set(40, 40)
		p.Set(10, 40)
	})
	if got[0].Fraction != 1 || got[1].Fraction != 0.25 {
		t.Errorf("%v then %v", got[0].Fraction, got[1].Fraction)
	}
}

func TestSharesThatAreNoShares(t *testing.T) {
	for _, shares := range [][]float64{{0, 0}, {-1, -2, -3}, {math.NaN(), 1}, {math.Inf(1), 1}, {}} {
		got := one(t, func(p *Report) {
			p.Weigh(shares...)
			p.Phase("a", 10)
			p.Add(10)
			p.Phase("b", 10)
			p.Add(5)
		})
		for _, e := range got {
			if math.IsNaN(e.Fraction) || e.Fraction < 0 || e.Fraction >= 1 {
				t.Errorf("%v: fraction %v", shares, e.Fraction)
			}
		}
	}
}

// act does one thing a step may do with its Report, some of it wrong: totals that change, counts that go back or pass
// the total, more phases than it said, shares that are none. The first thing is always to weigh its phases.
func act(p *Report, r *rand.Rand, first bool) {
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

// FuzzReportFraction: no order of calls makes a step's fraction go back, pass 1 or reach it before the step has ended.
func FuzzReportFraction(f *testing.F) {
	f.Add(uint64(1), 30)
	f.Add(uint64(99), 200)
	f.Fuzz(func(t *testing.T, seed uint64, ops int) {
		r := rand.New(rand.NewPCG(seed, 2))
		got := one(t, func(p *Report) {
			for i := range min(max(ops, 0), 500) {
				act(p, r, i == 0)
			}
		})
		last := 0.0
		for _, e := range got {
			if e.Fraction < last || e.Fraction >= 1 || math.IsNaN(e.Fraction) {
				t.Fatalf("fraction %v after %v", e.Fraction, last)
			}
			last = e.Fraction
		}
	})
}
