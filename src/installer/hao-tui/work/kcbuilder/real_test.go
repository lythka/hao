package kcbuilder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/apple27"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place"
)

// realConfig is the step on Tahoe's real cache: HAO_KCBUILDER_TOP is a hao tree of its own (not a checkout with a shared
// store: the row is written into its store/) that has the input row tahoe_os_cache_x86_64h in place.
func realConfig(t *testing.T) Config {
	t.Helper()
	top := os.Getenv("HAO_KCBUILDER_TOP")
	if top == "" {
		t.Skip("HAO_KCBUILDER_TOP is not set")
	}
	if st, err := os.Lstat(filepath.Join(top, "store")); err != nil || !st.IsDir() {
		t.Fatalf("%s/store is not a folder of its own: %v", top, err)
	}
	tree, err := place.OpenTree(top, "mbp92-26B131")
	if err != nil {
		t.Fatal(err)
	}
	r, ok := tree.Find("tahoe_os_cache_x86_64h")
	if !ok {
		t.Fatal("no row tahoe_os_cache_x86_64h")
	}
	c := Config{Top: top, Tree: tree, Cache: r.Path, CachePin: apple27.Pin{SHA256: r.SHA256}, Work: filepath.Join(top, "store/tmp"), Commit: "test"}
	if err := os.MkdirAll(c.Work, 0o755); err != nil {
		t.Fatal(err)
	}
	return c
}

// run runs the step and gives its events to SEE.
func run(t *testing.T, c Config, see func(work.Event, *work.Job)) (work.End, error) {
	t.Helper()
	id := work.MakeStep(Row)
	plan := work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: id, Layer: "l", Name: "Kernel collection builder"}}}
	j := work.Begin(context.Background(), plan, func(r *work.Run) error {
		return r.Step(id, func(ctx context.Context, rep *work.Report) error { return Make(ctx, rep, c) })
	})
	var end work.End
	for batch := range j.Events() {
		for _, e := range batch {
			if v, ok := e.(work.End); ok {
				end = v
			}
			if see != nil {
				see(e, j)
			}
		}
	}
	return end, j.Wait()
}

func fileThere(p string) bool { _, err := os.Lstat(p); return err == nil }

// TestTheRealRow makes the row from Tahoe's real cache; it is what hao's row says, or Make fails. A row that is there is
// kept, so a second making needs it moved away.
func TestTheRealRow(t *testing.T) {
	c := realConfig(t)
	start := time.Now()
	phase := ""
	end, err := run(t, c, func(e work.Event, _ *work.Job) {
		switch e := e.(type) {
		case work.Progress:
			if e.Phase != phase {
				t.Logf("%6.2f s  %s (%.1f MB)", time.Since(start).Seconds(), e.Phase, float64(e.Total)/1e6)
				phase = e.Phase
			}
			if e.Total > 0 && e.Done > e.Total {
				t.Errorf("%s: %d of %d", e.Phase, e.Done, e.Total)
			}
		case work.Line:
			t.Logf("%6.2f s  %.200s", time.Since(start).Seconds(), e.Text)
		}
	})
	t.Logf("%v in %.2f s", end.State, time.Since(start).Seconds())
	if err != nil || !end.State.OK() {
		var s *work.Stop
		if errors.As(err, &s) {
			err = fmt.Errorf("%w (%v)", err, s.Err)
		}
		t.Fatal(err)
	}
	if left, err := os.ReadDir(c.Work); err != nil || len(left) > 0 {
		t.Errorf("left in the work folder: %v %v", left, err)
	}
}

// TestStoppedOnTheRealCache stops the step while it reads the cache; nothing is left.
func TestStoppedOnTheRealCache(t *testing.T) {
	c := realConfig(t)
	row, _ := c.Tree.Find(Row)
	if fileThere(filepath.Dir(row.Path)) {
		t.Skipf("%s is there: it would be kept", row.Path)
	}
	var asked time.Time
	end, err := run(t, c, func(e work.Event, j *work.Job) {
		if p, ok := e.(work.Progress); ok && asked.IsZero() && p.Phase == "opening" && p.Done > p.Total/3 {
			asked = time.Now()
			j.Stop()
		}
	})
	t.Logf("%v %.2f s after the stop", end.State, time.Since(asked).Seconds())
	if end.State != work.Stopped || !errors.Is(err, work.ErrStopped) {
		t.Fatalf("%v %v", end.State, err)
	}
	if left, err := os.ReadDir(c.Work); err != nil || len(left) > 0 {
		t.Errorf("left in the work folder: %v %v", left, err)
	}
	if fileThere(filepath.Dir(row.Path)) {
		t.Errorf("%s is there", row.Path)
	}
}
