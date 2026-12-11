package metallib

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/metal/shaders/repair"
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
	readPin := func(rel, name string) testRow {
		raw, err := os.ReadFile(filepath.Join(top, rel))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			f := strings.Fields(line)
			if len(f) >= 2 {
				return testRow{name: name, sha: f[0], path: filepath.Join(top, f[1]), without: map[string]bool{"build.json": true}}
			}
		}
		t.Fatalf("no pin line in %s", rel)
		return testRow{}
	}
	store := testStore{
		shaderrepair.Row: readPin("release/inputs/common/"+shaderrepair.Row, shaderrepair.Row),
	}
	for _, row := range Rows {
		store[row] = readPin("release/inputs/golden/26B131/"+row, row)
	}
	w, err := shaderrepair.New(store)
	if err != nil {
		t.Fatal(err)
	}
	c := Config{Top: top, Store: store, Repair: w, Rows: Rows, Image: image, Work: filepath.Join(top, "store/tmp"), Commit: "test"}
	if err := os.MkdirAll(c.Work, 0o755); err != nil {
		t.Fatal(err)
	}
	return c
}

// run runs the step and gives its events to SEE.
func run(t *testing.T, c Config, see func(work.Event, func())) (work.End, error) {
	t.Helper()
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	stop := func() { cancel(work.ErrStopped) }
	id := work.StepID("make:" + Rows[0])
	cap, err := work.RunStepWith(ctx, id, func(e work.Event) {
		if see != nil {
			see(e, stop)
		}
	}, func(ctx context.Context, rep *work.Report) error { return Make(ctx, rep, c) })
	return cap.LastEnd, err
}

// TestTheRealRows makes both rows from the real System image: each is what hao's row says, or Make fails. Rows that are
// there are kept, so a second making needs them moved away.
func TestTheRealRows(t *testing.T) {
	c := realConfig(t)
	start := time.Now()
	phase, last := "", 0.0
	end, err := run(t, c, func(e work.Event, _ func()) {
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
