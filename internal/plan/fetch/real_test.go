package fetch

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/plan/jobs"
)

// A real release from a local mirror: HAO_TEST_RELEASE (release.json), HAO_TEST_CACHE, HAO_MIRROR, HAO_BUNDLE, and
// HAO_TEST_FILES, the names to fetch (empty: all but the files over 10 GB). It logs how long each phase took.
func TestARealRelease(t *testing.T) {
	path, cache := os.Getenv("HAO_TEST_RELEASE"), os.Getenv("HAO_TEST_CACHE")
	if path == "" || cache == "" {
		t.Skip("HAO_TEST_RELEASE and HAO_TEST_CACHE are not set")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Read(b, "")
	if err != nil {
		t.Fatal(err)
	}
	names := strings.Fields(os.Getenv("HAO_TEST_FILES"))
	s.Files = slices.DeleteFunc(s.Files, func(f File) bool {
		return len(names) > 0 && !slices.Contains(names, f.Name) || len(names) == 0 && f.Size > 10e9
	})
	if len(names) > 0 {
		s.Archive, s.Members = nil, nil
	}
	o := FromEnv(cache)
	t.Logf("the install command's archive is used: %v", o.CheckGiven(t.Context(), s))
	type key struct {
		step  work.StepID
		phase string
	}
	first, last, size := map[key]time.Time{}, map[key]time.Time{}, map[key]int64{}
	var order []key
	began := time.Now()
	e := job(t, s, o, func(run *jobs.Run) error {
		if err := All(run, s, o); err != nil || s.Members == nil {
			return err
		}
		return run.Step(jobs.StepPlace, func(ctx context.Context, rep *work.Report) error {
			rep.Phases(2)
			return Unpack(ctx, rep, s, o)
		})
	}, func(_ *jobs.Job, ev work.Event) {
		if p, ok := ev.(work.Progress); ok {
			k := key{p.Step, p.Phase}
			if first[k].IsZero() {
				first[k] = p.At
				order = append(order, k)
			}
			last[k], size[k] = p.At, p.Done
		}
	})
	for _, k := range order {
		if size[k] > 100e6 {
			d := last[k].Sub(first[k])
			t.Logf("%-60s %-12s %12d bytes %8.1f s %6.0f MB/s", k.step, k.phase, size[k], d.Seconds(), float64(size[k])/1e6/d.Seconds())
		}
	}
	states := map[work.State]int{}
	for _, st := range e.states {
		states[st]++
	}
	t.Logf("%v in %.1f s; %q", states, time.Since(began).Seconds(), e.lines)
	if e.err != nil {
		t.Fatal(e.err)
	}
}
