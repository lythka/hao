package jobs

import (
	"context"
	"errors"
	"github.com/lythka/hao/internal/core/work"
	"strings"
	"testing"
	"time"
)

// download is an Item that goes on until its gate opens, and remembers how often it was begun and how many ran together.
type download struct {
	id     work.StepID
	gate   chan error // what its call answers
	begins chan work.StepID
}

func (d download) item() Item {
	return Item{d.id, func(ctx context.Context, _ *work.Report) error {
		d.begins <- d.id
		select {
		case err := <-d.gate:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
}

func queueOf(begins chan work.StepID) (one, two, three download) {
	mk := func(id work.StepID) download { return download{id, make(chan error, 1), begins} }
	return mk("one"), mk("two"), mk("three")
}

// collect reads every event of J; the result is there when it has ended.
func collect(j *Job) func() ([]work.Event, error) {
	got := make(chan []work.Event)
	go func() {
		var out []work.Event
		for b := range j.Events() {
			out = append(out, b...)
		}
		got <- out
	}()
	return func() ([]work.Event, error) { evs := <-got; return evs, j.Wait() }
}

func next(t *testing.T, begins chan work.StepID, want work.StepID) {
	t.Helper()
	select {
	case id := <-begins:
		if id != want {
			t.Fatalf("%s began, want %s", id, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("%s never began", want)
	}
}

func TestAPausedItemGivesItsPlaceAwayAndGoesOn(t *testing.T) {
	begins := make(chan work.StepID, 10)
	one, two, three := queueOf(begins)
	j := begin(context.Background(), plan, func(r *Run) error { return r.Queue(1, one.item(), two.item(), three.item()) }, nil, func() {}, clock(), Attended)
	end := collect(j)
	next(t, begins, "one")
	j.Pause("three") // not begun yet: it stays where it is
	j.Pause("one")
	next(t, begins, "two")
	j.Resume("one") // its place is taken: it waits
	two.gate <- nil
	next(t, begins, "one")
	one.gate <- nil
	select {
	case id := <-begins:
		t.Fatalf("%s began although it is paused", id)
	case <-time.After(20 * time.Millisecond):
	}
	j.Resume("three")
	next(t, begins, "three")
	three.gate <- nil
	evs, err := end()
	want := "began +one ~three(paused) ~one(paused) +two ~one(waiting) -two(done) +one -one(done) ~three(waiting) +three -three(done) finished"
	if err != nil || names(evs) != want {
		t.Fatalf("%v\n got %s\nwant %s", err, names(evs), want)
	}
}

func TestAFailedItemIsKeptForAnotherTryWhenSomebodyWatches(t *testing.T) {
	begins := make(chan work.StepID, 10)
	one, two, three := queueOf(begins)
	boom := errors.New("boom")
	j := begin(context.Background(), plan, func(r *Run) error { return r.Queue(3, one.item(), two.item(), three.item()) }, nil, func() {}, clock(), Attended)
	end := collect(j)
	for range 3 {
		<-begins
	}
	one.gate <- boom
	two.gate <- nil
	three.gate <- nil
	for done := false; !done; time.Sleep(time.Millisecond) { // the failure is there before it can be tried again
		j.Resume("one")
		select {
		case <-begins:
			done = true
		default:
		}
	}
	one.gate <- nil
	evs, err := end()
	if s := names(evs); err != nil || !strings.Contains(s, "~one(failed)") || !strings.Contains(s, "-one(done)") || strings.Contains(s, "-one(failed)") {
		t.Fatalf("%v\n%s", err, s)
	}
}

func TestWithoutAnybodyTheFirstFailureEndsTheQueue(t *testing.T) {
	begins := make(chan work.StepID, 10)
	one, two, three := queueOf(begins)
	boom := errors.New("boom")
	one.gate <- boom
	evs, err := all(t, func(r *Run) error { return r.Queue(2, one.item(), two.item(), three.item()) })
	s := names(evs)
	if !errors.Is(err, boom) || !strings.Contains(s, "-one(failed)") || !strings.Contains(s, "-two(stopped)") {
		t.Fatalf("%v\n%s", err, s)
	}
}

func TestStoppingAPausedQueueEndsEveryItemThatBegan(t *testing.T) {
	begins := make(chan work.StepID, 10)
	one, two, three := queueOf(begins)
	j := begin(context.Background(), plan, func(r *Run) error { return r.Queue(2, one.item(), two.item(), three.item()) }, nil, func() {}, clock(), Attended)
	end := collect(j)
	<-begins
	<-begins
	j.Pause("one", "two", "three")
	j.Stop()
	evs, err := end()
	s := names(evs)
	if !errors.Is(err, work.ErrStopped) || !strings.Contains(s, "-one(stopped)") || !strings.Contains(s, "-two(stopped)") || strings.Contains(s, "-three") {
		t.Fatalf("%v\n%s", err, s)
	}
	j.Resume("one") // too late: nothing happens
}

func TestTheBoardKeepsWhatAPausedStepHasAndTakesThePauseOutOfThePace(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	var b Board
	for _, e := range []work.Event{work.Began{Plan: plan, At: t0}, work.Start{Step: "one", At: t0}, work.Progress{Step: "one", Done: 0, Total: 100, At: t0}, work.Progress{Step: "one", Done: 50, Total: 100, Fraction: 0.5, At: at(60)}} {
		b.Apply(e)
	}
	lo, hi, ok := b.Left(at(60))
	if !ok {
		t.Fatal("no estimate")
	}
	b.Apply(work.Held{Step: "one", State: work.Paused, At: at(60)})
	v := b.Step("one")
	if v.State != work.Paused || v.Fraction != 0.5 || v.Rate != 0 || !b.Idle() || b.Layers()[0].State != work.Paused {
		t.Errorf("%+v, idle %v, layer %s", v, b.Idle(), b.Layers()[0].State)
	}
	if _, _, ok := b.Left(at(600)); ok {
		t.Error("there is a time left although nothing runs")
	}
	b.Apply(work.Start{Step: "one", At: at(3660)})
	if l, h, ok := b.Left(at(3660)); !ok || l != lo || h != hi {
		t.Errorf("the hour it was paused counts: %s to %s, want %s to %s", l, h, lo, hi)
	}
	if v := b.Step("one"); v.State != work.Running || v.Start != t0 || v.Done != 50 {
		t.Errorf("%+v", v)
	}
}
