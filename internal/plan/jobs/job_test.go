package jobs

import (
	"context"
	"errors"
	"fmt"
	"github.com/lythka/hao/internal/core/work"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var plan = work.Plan{Title: "test", Layers: []work.Layer{{ID: "a", Name: "A", Source: work.Hao}, {ID: "b", Name: "B", Source: work.Tahoe}, {ID: "empty", Name: "E", Source: work.OCLP}},
	Steps: []work.Step{{ID: "one", Layer: "a", Name: "One", Weight: 1}, {ID: "two", Layer: "a", Name: "Two", Weight: 3}, {ID: "three", Layer: "b", Name: "Three", Weight: 4}}}

// clock is a time that moves one second per reading, so tests need no wall clock.
func clock() func() time.Time {
	var n atomic.Int64
	return func() time.Time {
		return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC).Add(time.Duration(n.Add(1)) * time.Second)
	}
}

// all runs FN and returns every event in order, and how it ended. Without ticks everything comes in one batch.
func all(t *testing.T, fn func(*Run) error) ([]work.Event, error) {
	t.Helper()
	j := begin(context.Background(), plan, fn, nil, func() {}, clock())
	var out []work.Event
	for b := range j.Events() {
		out = append(out, b...)
	}
	return out, j.Wait()
}

func names(evs []work.Event) string {
	var s []string
	for _, e := range evs {
		switch e := e.(type) {
		case work.Began:
			s = append(s, "began")
		case work.Start:
			s = append(s, "+"+string(e.Step))
		case work.Progress:
			s = append(s, fmt.Sprintf("%s:%d/%d", e.Step, e.Done, e.Total))
		case work.End:
			s = append(s, fmt.Sprintf("-%s(%s)", e.Step, e.State))
		case work.Held:
			s = append(s, fmt.Sprintf("~%s(%s)", e.Step, e.State))
		case work.Line:
			s = append(s, "line")
		case work.Finished:
			s = append(s, "finished")
		}
	}
	return strings.Join(s, " ")
}

func quiet(context.Context, *work.Report) error { return nil }

func TestEveryStartHasAnEnd(t *testing.T) {
	boom := errors.New("boom")
	for name, c := range map[string]struct {
		fn   func(*Run) error
		want string
	}{
		"done": {func(r *Run) error {
			return errors.Join(r.Step("one", quiet), r.Step("two", func(_ context.Context, p *work.Report) error { p.Keep(); return nil }), r.Step("three", quiet))
		}, "began +one -one(done) +two -two(kept) +three -three(done) finished"},
		"failed": {func(r *Run) error { return r.Step("one", func(context.Context, *work.Report) error { return boom }) },
			"began +one -one(failed) finished"},
		"panic": {func(r *Run) error { return r.Step("one", func(context.Context, *work.Report) error { panic("x") }) },
			"began +one -one(failed) finished"},
		"skipped a step": {func(r *Run) error { return r.Step("one", quiet) }, "began +one -one(done) finished"},
		"twice": {func(r *Run) error { return errors.Join(r.Step("one", quiet), r.Step("one", quiet)) },
			"began +one -one(done) finished"},
	} {
		evs, err := all(t, c.fn)
		if got := names(evs); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, c.want)
		}
		if (name == "done") != (err == nil) {
			t.Errorf("%s: ended with %v", name, err)
		}
	}
}

func TestProgressIsCoalescedAndTheLastValueIsKept(t *testing.T) {
	evs, err := all(t, func(r *Run) error {
		err := r.Step("one", func(_ context.Context, p *work.Report) error {
			p.Phase("downloading", 10_000)
			for range 10_000 {
				p.Add(1)
			}
			return nil
		})
		return errors.Join(err, r.Step("two", quiet), r.Step("three", quiet))
	})
	if want := "began +one one:10000/10000 -one(done) +two -two(done) +three -three(done) finished"; err != nil || names(evs) != want {
		t.Fatalf("%v\n got %s\nwant %s", err, names(evs), want)
	}
}

func TestDeliveryIsPacedAndKeepsOrder(t *testing.T) {
	tick, step := make(chan time.Time), make(chan struct{})
	j := begin(context.Background(), plan, func(r *Run) error {
		err := r.Step("one", func(_ context.Context, p *work.Report) error {
			for i := range int64(3) {
				p.Set(i+1, 3)
			}
			step <- struct{}{}
			<-step
			return nil
		})
		return errors.Join(err, r.Step("two", quiet), r.Step("three", quiet))
	}, tick, func() {}, clock())
	<-step
	go func() { tick <- time.Time{} }()
	if got := names(<-j.Events()); got != "began +one one:3/3" {
		t.Errorf("first delivery: %s", got)
	}
	step <- struct{}{}
	var rest []work.Event
	for b := range j.Events() {
		rest = append(rest, b...)
	}
	if got := names(rest); got != "-one(done) +two -two(done) +three -three(done) finished" {
		t.Errorf("the rest: %s", got)
	}
}

func TestStopEndsTheStepAndUndoesNewestFirst(t *testing.T) {
	var undone []string
	in := make(chan struct{})
	j := begin(context.Background(), plan, func(r *Run) error {
		for _, n := range []string{"attached", "mounted"} {
			r.Undo(n, func(ctx context.Context) error {
				if ctx.Err() != nil {
					t.Error("cleaning up with an ended context")
				}
				undone = append(undone, n)
				return nil
			})
		}
		return r.Step("one", func(ctx context.Context, _ *work.Report) error { close(in); <-ctx.Done(); return ctx.Err() })
	}, nil, func() {}, clock())
	<-in
	j.Stop()
	err := j.Wait() // nobody reads the events: the app may be gone already
	if !errors.Is(err, work.ErrStopped) || strings.Join(undone, " ") != "mounted attached" {
		t.Fatalf("%v, undone %v", err, undone)
	}
}

func TestAStoppedStepSaysStopped(t *testing.T) {
	var j *Job
	ready := make(chan struct{})
	j = begin(context.Background(), plan, func(r *Run) error {
		<-ready
		return r.Step("one", func(ctx context.Context, _ *work.Report) error { j.Stop(); <-ctx.Done(); return ctx.Err() })
	}, nil, func() {}, clock())
	close(ready)
	var evs []work.Event
	for b := range j.Events() {
		evs = append(evs, b...)
	}
	if got := names(evs); got != "began +one -one(stopped) finished" {
		t.Error(got)
	}
}

func TestLinesAreBoundedAndTheLossIsSaid(t *testing.T) {
	evs, _ := all(t, func(r *Run) error {
		for i := range maxLines + 7 {
			r.Log(work.Info, fmt.Sprint(i))
		}
		return nil
	})
	var lines []string
	for _, e := range evs {
		if l, ok := e.(work.Line); ok {
			lines = append(lines, l.Text)
		}
	}
	if len(lines) != maxLines+1 || !strings.HasPrefix(lines[0], "7 earlier lines") || lines[1] != "7" || lines[maxLines] != fmt.Sprint(maxLines+6) {
		t.Errorf("%d lines: %q, %q … %q", len(lines), lines[0], lines[1], lines[len(lines)-1])
	}
}

func TestAPasswordReachesOnlyTheWorker(t *testing.T) {
	j := begin(context.Background(), plan, func(r *Run) error {
		pw, err := r.Password(r.Context(), "hao erases the drive", "")
		if err != nil || string(pw) != "hunter2" {
			t.Errorf("got %q, %v", pw, err)
		}
		_, err = r.Password(r.Context(), "hao erases the drive", "that password was not accepted")
		if !errors.Is(err, work.ErrNotGiven) {
			t.Errorf("closed the question, got %v", err)
		}
		return nil
	}, time.Tick(time.Millisecond), func() {}, clock())
	var seen strings.Builder
	for b := range j.Events() {
		for _, e := range b {
			if a, ok := e.(*work.Ask); ok {
				if a.Wrong == "" {
					a.Answer([]byte("hunter2"))
					a.Cancel() // too late: the first answer counts
				} else {
					a.Cancel()
				}
			}
			fmt.Fprintf(&seen, "%+v\n", e)
		}
	}
	if strings.Contains(seen.String(), "hunter2") {
		t.Error("the password is in an event")
	}
}

func TestAQuestionClosesWhenTheJobStops(t *testing.T) {
	j := begin(context.Background(), plan, func(r *Run) error { _, err := r.Password(r.Context(), "", ""); return err },
		time.Tick(time.Millisecond), func() {}, clock())
	for b := range j.Events() {
		for _, e := range b {
			if a, ok := e.(*work.Ask); ok {
				j.Stop()
				<-a.Gone()
			}
		}
	}
	if err := j.Wait(); !errors.Is(err, work.ErrStopped) {
		t.Error(err)
	}
}

func TestParallelStopsTheOthersOnAnError(t *testing.T) {
	evs, err := all(t, func(r *Run) error {
		return r.Parallel(2,
			func(r *Run) error {
				return r.Step("one", func(ctx context.Context, _ *work.Report) error { <-ctx.Done(); return ctx.Err() })
			},
			func(r *Run) error {
				return r.Step("two", func(context.Context, *work.Report) error { return errors.New("boom") })
			})
	})
	if got := names(evs); err == nil || !strings.Contains(got, "-two(failed)") || !strings.Contains(got, "-one(stopped)") {
		t.Errorf("%v: %s", err, got)
	}
}

func TestBoardFoldsARun(t *testing.T) {
	var b Board
	at := func(s int) time.Time { return time.Date(2026, 12, 8, 12, 0, s, 0, time.UTC) }
	for _, e := range []work.Event{work.Began{Plan: plan, At: at(0)}, work.Start{Step: "one", At: at(0)}, work.End{Step: "one", State: work.Done, At: at(10)}, work.Start{Step: "two", At: at(10)},
		work.Progress{Step: "two", Phase: "downloading", Done: 0, Total: 100, At: at(10)},
		work.Progress{Step: "two", Phase: "downloading", Done: 50, Total: 100, Fraction: 0.5, At: at(20)}} {
		b.Apply(e)
	}
	ls := b.Layers()
	if len(ls) != 2 || ls[0].State != work.Running || ls[0].Fraction != 0.625 || len(ls[0].Running) != 1 || ls[1].State != work.Waiting {
		t.Fatalf("%+v", ls)
	}
	if v := b.Step("two"); v.Rate != 5 || !v.Counted() {
		t.Errorf("rate %v", v.Rate)
	}
	if f := b.Fraction(); f != 2.5/8 {
		t.Errorf("whole job %v", f)
	}
	lo, hi, ok := b.Left(at(40))
	if !ok || lo >= hi || lo < 40*time.Second || hi > 140*time.Second {
		t.Errorf("left %v to %v, %v", lo, hi, ok)
	}
	b.Apply(work.End{Step: "two", State: work.Failed, At: at(50)})
	if l := b.Layers()[0]; l.State != work.Failed || l.Fraction != 0.625 {
		t.Errorf("a failed layer keeps what it reached: %+v", l)
	}
}

func TestPhasesShareAStep(t *testing.T) {
	var got []float64
	j := begin(context.Background(), plan, func(r *Run) error {
		return r.Step("one", func(_ context.Context, p *work.Report) error {
			p.Phases(2)
			p.Phase("downloading", 10)
			p.Add(5)
			got = append(got, fraction(r))
			p.Phase("checking", 10)
			p.Add(5)
			got = append(got, fraction(r))
			return nil
		})
	}, nil, func() {}, clock())
	_ = j.Wait()
	if fmt.Sprint(got) != "[0.25 0.75]" {
		t.Error(got)
	}
}

func fraction(r *Run) float64 {
	r.job.mu.Lock()
	defer r.job.mu.Unlock()
	return r.job.queue[r.job.latest["one"]].(work.Progress).Fraction
}
