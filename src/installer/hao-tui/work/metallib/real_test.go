package metallib

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/worker/shaderrepair"
)

// realConfig is the step on macOS 27's real System image: HAO_METALLIB_TOP is a hao tree of its own (not a checkout with a
// shared store: the rows are written into its store/) with the worker's row in place, and HAO_METALLIB_IMAGE a copy of
// golden_gate_userspace's filesystem.dmg.
func realConfig(t *testing.T) Config {
	t.Helper()
	top, image := os.Getenv("HAO_METALLIB_TOP"), os.Getenv("HAO_METALLIB_IMAGE")
	if top == "" || image == "" {
		t.Skip("HAO_METALLIB_TOP or HAO_METALLIB_IMAGE is not set")
	}
	if st, err := os.Lstat(filepath.Join(top, "store")); err != nil || !st.IsDir() {
		t.Fatalf("%s/store is not a folder of its own: %v", top, err)
	}
	tree, err := place.OpenTree(top, "mbp92-26B131")
	if err != nil {
		t.Fatal(err)
	}
	w, err := shaderrepair.New(tree)
	if err != nil {
		t.Fatal(err)
	}
	c := Config{Top: top, Tree: tree, Repair: w, Rows: Rows, Image: image, Work: filepath.Join(top, "store/tmp"), Commit: "test"}
	if err := os.MkdirAll(c.Work, 0o755); err != nil {
		t.Fatal(err)
	}
	return c
}

// run runs the step and gives its events to SEE.
func run(t *testing.T, c Config, see func(work.Event, *work.Job)) (work.End, error) {
	t.Helper()
	id := work.MakeStep(Rows[0])
	plan := work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: id, Layer: "l", Name: "Metal libraries"}}}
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

// TestTheRealRows makes both rows from the real System image: each is what hao's row says, or Make fails. Rows that are
// there are kept, so a second making needs them moved away.
func TestTheRealRows(t *testing.T) {
	c := realConfig(t)
	start := time.Now()
	phase, last := "", 0.0
	end, err := run(t, c, func(e work.Event, _ *work.Job) {
		switch e := e.(type) {
		case work.Progress:
			if e.Phase != phase {
				t.Logf("%6.2f s  %s (%d %s)", time.Since(start).Seconds(), e.Phase, e.Total, e.Unit)
				phase = e.Phase
			}
			if e.Total > 0 && e.Done > e.Total || e.Fraction < last {
				t.Errorf("%s: %d of %d, fraction %f after %f", e.Phase, e.Done, e.Total, e.Fraction, last)
			}
			last = e.Fraction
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
