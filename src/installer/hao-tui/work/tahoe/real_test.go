package tahoe

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/apple27"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place"
)

// realConfig is the step on Apple's files: HAO_TAHOE_TOP is a hao tree of its own (not a checkout with a shared store: the
// rows are written into its store/) that has the input rows in place. HAO_TAHOE_IMAGE keeps SharedSupport.dmg there.
func realConfig(t *testing.T) Config {
	t.Helper()
	top := os.Getenv("HAO_TAHOE_TOP")
	if top == "" {
		t.Skip("HAO_TAHOE_TOP is not set")
	}
	if st, err := os.Lstat(filepath.Join(top, "store")); err != nil || !st.IsDir() {
		t.Fatalf("%s/store is not a folder of its own: %v", top, err)
	}
	tree, err := place.OpenTree(top, "mbp92-26B131")
	if err != nil {
		t.Fatal(err)
	}
	row := func(name string) (string, apple27.Pin) {
		r, ok := tree.Find(name)
		if !ok {
			t.Fatalf("no row %s", name)
		}
		return r.Path, apple27.Pin{SHA256: r.SHA256}
	}
	c := Config{Top: top, Tree: tree, Python: "python3.14", Work: filepath.Join(top, "store/tmp"), Commit: "test", Image: os.Getenv("HAO_TAHOE_IMAGE")}
	if c.Image != "" {
		c.ImagePin.SHA256 = "c621a5067b95395910c78ec47075dd00cf50849d763bff93e0da9c72b4cc7001"
	}
	c.Package, c.PackagePin = row("installer")
	c.Tool, c.ToolPin = row("ipsw_tool")
	c.KDK, _ = row("kdk")
	c.Images, _ = row("golden_gate_userspace")
	return c
}

// run runs the step and gives its events to SEE.
func run(t *testing.T, c Config, see func(work.Event, *work.Job)) (work.End, error) {
	t.Helper()
	id := work.MakeStep(Rows[0])
	plan := work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: id, Layer: "l", Name: "Intel drivers"}}}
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

// clean refuses a work folder that holds anything, and an image under it that is still attached.
func clean(t *testing.T, c Config) {
	t.Helper()
	left, err := os.ReadDir(c.Work)
	if err != nil || len(left) > 0 {
		t.Errorf("left in the work folder: %v %v", left, err)
	}
	out, err := exec.Command("/usr/bin/hdiutil", "info").Output()
	if err != nil {
		t.Fatal(err)
	}
	for s := bufio.NewScanner(strings.NewReader(string(out))); s.Scan(); {
		if strings.Contains(s.Text(), c.Work) || strings.Contains(s.Text(), c.Images+"/") {
			t.Errorf("still attached: %s", s.Text())
		}
	}
}

func free(t *testing.T, dir string) float64 {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		t.Fatal(err)
	}
	return float64(st.Bavail) * float64(st.Bsize) / 1e9
}

// TestApplesFiles makes the eight rows from Apple's real files; they are what hao's rows say, or Make fails. Rows that are
// there are kept, so a second making needs them moved away.
func TestApplesFiles(t *testing.T) {
	c := realConfig(t)
	start, quiet, last := time.Now(), time.Duration(0), time.Now()
	phase, item, done := "", "", int64(0)
	end, err := run(t, c, func(e work.Event, _ *work.Job) {
		switch e := e.(type) {
		case work.Progress:
			if e.Phase != phase || e.Item != item {
				t.Logf("%6.1f s  %s %s (%.1f GB of %.1f)", time.Since(start).Seconds(), e.Phase, e.Item, float64(e.Done)/1e9, float64(e.Total)/1e9)
				phase, item = e.Phase, e.Item
			}
			if e.Done != done {
				quiet, last, done = max(quiet, time.Since(last)), time.Now(), e.Done
			}
			if e.Done > e.Total {
				t.Errorf("%s: %d of %d", e.Phase, e.Done, e.Total)
			}
		case work.Line:
			if !strings.Contains(e.Text, ": from macOS") {
				t.Logf("%6.1f s  %.200s", time.Since(start).Seconds(), e.Text)
			}
		}
	})
	t.Logf("%v in %.1f s; the longest time without progress %.1f s; %.1f GB free", end.State, time.Since(start).Seconds(), quiet.Seconds(), free(t, c.Work))
	if err != nil || !end.State.OK() {
		var s *work.Stop
		if errors.As(err, &s) {
			err = fmt.Errorf("%w (%v)", err, s.Err)
		}
		t.Fatal(err)
	}
	clean(t, c)
}

// TestStoppedOnApplesFiles stops the step in each phase, at several points of the long one.
func TestStoppedOnApplesFiles(t *testing.T) {
	c := realConfig(t)
	for _, r := range Rows {
		if row, _ := c.Tree.Find(r); fileThere(row.Path) {
			t.Skipf("%s is there: it would be kept", row.Path)
		}
	}
	for _, at := range []struct {
		phase string
		part  float64
	}{{"", 0}, {"opening", 0.3}, {"opening", 0.7}, {"unpacking", 0.01}, {"unpacking", 0.4}, {"unpacking", 0.7}, {"unpacking", 0.97}, {"checking", 0.1}} {
		var asked time.Time
		end, err := run(t, c, func(e work.Event, j *work.Job) {
			p, ok := e.(work.Progress)
			if ok && asked.IsZero() && p.Phase == at.phase && (p.Total == 0 || float64(p.Done) >= at.part*float64(p.Total)) {
				asked = time.Now()
				j.Stop()
			}
		})
		t.Logf("stopped at %.0f%% of %q: %v after %.1f s", 100*at.part, at.phase, end.State, time.Since(asked).Seconds())
		if end.State != work.Stopped || !errors.Is(err, work.ErrStopped) {
			t.Fatalf("%v %v", end.State, err)
		}
		clean(t, c)
		for _, r := range Rows {
			if row, _ := c.Tree.Find(r); fileThere(row.Path) {
				t.Errorf("%s is there", row.Path)
			}
		}
	}
}

func fileThere(p string) bool { _, err := os.Lstat(p); return err == nil }
