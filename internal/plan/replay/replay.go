// Package replay is a job that does nothing, at a real run's pace: the app is developed, recorded and tested against it.
package replay

import (
	"cmp"
	"context"
	_ "embed" // the recorded run
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"time"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/plan/jobs"
)

//go:embed run-20261202.json
var recorded []byte

// DownloadRate is the pace of replayed downloads, all together. The recorded run had every file already.
const DownloadRate = 60e6

// Options choose what the replayed run meets.
type Options struct {
	Speed    float64     // 60: a minute of the real run takes a second
	Password string      // asked for first, and asked again until it is right; empty: not asked
	FailAt   work.StepID // this step fails halfway
	Have     bool        // every download is there already
	Sizes    map[work.StepID]int64
	// Before runs at the start of a step, such as the check of the drive before it is erased. Its error fails the step.
	Before map[work.StepID]func(context.Context) error
	// Ask is asked in the same place, such as whether the two Macs show the same digits.
	Ask map[work.StepID]func(*jobs.Run) error
}

// record is the recorded run: how long each step took, and the bytes of those that count them.
type record struct {
	Measured, Split map[work.StepID]float64
	Bytes           map[work.StepID]int64
}

func readRecord() (rec record) {
	if err := json.Unmarshal(recorded, &rec); err != nil {
		panic(err) // embedded, and read by the test
	}
	return rec
}

// step is the bytes of S and its seconds in the real run.
func (rec record) step(s work.Step, o Options) (size int64, sec float64) {
	size = o.Sizes[s.ID]
	if n := rec.Bytes[s.ID]; n > 0 {
		size = n
	}
	sec, ok := rec.Measured[s.ID]
	if !ok {
		sec, ok = rec.Split[s.ID]
	}
	if !ok {
		sec = s.Weight * 60
	}
	return size, sec
}

// Events is the run as its events tell it up to FRACTION of the whole job, on a clock that starts at FROM and keeps the real
// run's pace: a moment of it, for a picture. With FailAt it ends there.
func Events(plan work.Plan, o Options, from time.Time, fraction float64) []work.Event {
	rec, at := readRecord(), from
	var b jobs.Board
	var out []work.Event
	put := func(e work.Event) { b.Apply(e); out = append(out, e) }
	put(work.Began{Plan: plan, At: at})
	type file struct {
		work.Step
		size, done float64
	}
	var active, waiting []*file
	for _, s := range downloads(plan, o) {
		waiting = append(waiting, &file{s, float64(o.Sizes[s.ID]), 0})
	}
	for len(active)+len(waiting) > 0 { // a second at a time, the line shared by those that are arriving
		for len(active) < jobs.DownloadsAtOnce && len(waiting) > 0 {
			put(work.Start{Step: waiting[0].ID, At: at})
			active, waiting = append(active, waiting[0]), waiting[1:]
		}
		at = at.Add(time.Second)
		share := DownloadRate / float64(len(active))
		active = slices.DeleteFunc(active, func(f *file) bool {
			f.done += share
			if f.done >= f.size || o.Have {
				state, note := work.Done, ""
				if o.Have {
					state, note = work.Kept, kept
				}
				put(work.End{Step: f.ID, State: state, Note: note, At: at})
				return true
			}
			put(work.Progress{Step: f.ID, Phase: f.Doing, Item: f.Name, Done: int64(f.done), Total: int64(f.size), Fraction: f.done / f.size, At: at})
			return false
		})
		if b.Fraction() >= fraction && fraction < 1 {
			return out
		}
	}
	for _, s := range plan.Steps {
		if jobs.IsDownload(s.ID) {
			continue
		}
		size, sec := rec.step(s, o)
		put(work.Start{Step: s.ID, At: at})
		began := at
		for i := 1; float64(i) <= sec; i++ {
			at = began.Add(time.Duration(i) * time.Second)
			f := float64(i) / sec
			if size > 0 {
				put(work.Progress{Step: s.ID, Phase: s.Doing, Item: s.Name, Done: int64(f * float64(size)), Total: size, Fraction: f, At: at})
			}
			if s.ID == o.FailAt && f >= 0.5 {
				err := failure(s)
				put(work.End{Step: s.ID, State: work.Failed, Err: err, At: at})
				put(work.Finished{Err: err, At: at})
				return out
			}
			if b.Fraction() >= fraction && fraction < 1 {
				return out
			}
		}
		at = began.Add(time.Duration(sec * float64(time.Second)))
		put(work.End{Step: s.ID, State: work.Done, At: at})
	}
	put(work.Finished{At: at})
	return out
}

const kept = "already on this Mac, checked"

func failure(s work.Step) error {
	if jobs.IsDownload(s.ID) {
		return &work.Stop{What: s.Name + " could not be downloaded", Why: "the connection was lost", Left: "what has arrived is kept", Do: []string{"try it again"}}
	}
	return &work.Stop{What: s.Name + " could not be made", Why: "the replay was told to fail here",
		Left: "the USB drive is erased and holds no installer", Do: []string{"run it again: what is done is kept"}}
}

// Work is the replayed job for PLAN (work.InstallerPlan).
func Work(plan work.Plan, o Options) func(*jobs.Run) error {
	rec := readRecord()
	if o.Speed <= 0 {
		o.Speed = 1
	}
	return func(r *jobs.Run) error {
		if err := ask(r, o.Password); err != nil {
			return err
		}
		var get []jobs.Item
		l := &line{speed: o.Speed}
		for _, s := range downloads(plan, o) {
			var have float64 // what a paused one goes on from
			fail := s.ID == o.FailAt
			get = append(get, jobs.Item{ID: s.ID, Fn: func(ctx context.Context, p *work.Report) error {
				if o.Have {
					p.Keep()
					p.Note(kept)
					return nil
				}
				err := l.get(ctx, p, s, &have, o.Sizes[s.ID], fail)
				fail = fail && ctx.Err() != nil // it works when it is tried again
				return err
			}})
		}
		if err := r.Queue(jobs.DownloadsAtOnce, get...); err != nil {
			return err
		}
		for _, s := range plan.Steps {
			if jobs.IsDownload(s.ID) {
				continue
			}
			size, sec := rec.step(s, o)
			err := r.Step(s.ID, func(ctx context.Context, p *work.Report) error {
				if check := o.Before[s.ID]; check != nil {
					if err := check(ctx); err != nil {
						return err
					}
				}
				if question := o.Ask[s.ID]; question != nil {
					if err := question(r); err != nil {
						return err
					}
				}
				return play(ctx, p, s, size, sec/o.Speed, s.ID == o.FailAt)
			})
			if err != nil {
				return err
			}
		}
		return nil
	}
}

// downloads are the plan's, the largest first, as work/fetch takes them.
func downloads(plan work.Plan, o Options) []work.Step {
	out := slices.DeleteFunc(slices.Clone(plan.Steps), func(s work.Step) bool { return !jobs.IsDownload(s.ID) })
	slices.SortStableFunc(out, func(a, b work.Step) int { return cmp.Compare(o.Sizes[b.ID], o.Sizes[a.ID]) })
	return out
}

// line is the replayed internet connection: DownloadRate, shared by the files that are arriving.
type line struct {
	speed  float64
	active atomic.Int64
}

// get adds to HAVE until it is SIZE.
func (l *line) get(ctx context.Context, p *work.Report, s work.Step, have *float64, size int64, fail bool) error {
	l.active.Add(1)
	defer l.active.Add(-1)
	p.Item(s.Name)
	p.Phase(s.Doing, size)
	p.Set(int64(*have), size)
	t := time.NewTicker(20 * time.Millisecond)
	defer t.Stop()
	for last := time.Now(); ; {
		select {
		case now := <-t.C:
			*have += now.Sub(last).Seconds() * l.speed * DownloadRate / float64(l.active.Load())
			last = now
		case <-ctx.Done():
			return ctx.Err()
		}
		if fail && *have >= float64(size)/2 {
			return failure(s)
		}
		if *have >= float64(size) {
			p.Set(size, size)
			return nil
		}
		p.Set(int64(*have), size)
	}
}

func ask(r *jobs.Run, want string) error {
	wrong := ""
	for want != "" {
		pw, err := r.Password(r.Context(), "hao erases the drive and prepares its startup files", wrong)
		if errors.Is(err, work.ErrNotGiven) {
			return &work.Stop{What: "the administrator password was not given", Left: "nothing was erased, downloaded or written",
				Do: []string{"start again and enter your password when hao asks"}, Err: err}
		}
		if err != nil {
			return err
		}
		if string(pw) == want {
			r.Accepted()
			return nil
		}
		wrong = "that password was not accepted"
	}
	return nil
}

// play takes SEC seconds, counting to SIZE bytes when the step has any.
func play(ctx context.Context, p *work.Report, s work.Step, size int64, sec float64, fail bool) error {
	p.Item(s.Name)
	if size > 0 {
		p.Phase(s.Doing, size)
	}
	total := time.Duration(sec * float64(time.Second))
	t := time.NewTicker(20 * time.Millisecond)
	defer t.Stop()
	for began := time.Now(); ; {
		f := 1.0
		if total > 0 {
			f = min(1, float64(time.Since(began))/float64(total))
		}
		if size > 0 {
			p.Set(int64(f*float64(size)), size)
		}
		if fail && f >= 0.5 {
			return failure(s)
		}
		if f >= 1 {
			return nil
		}
		select {
		case <-t.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
