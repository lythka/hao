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
	c := Config{Top: top, Tree: tree, Work: filepath.Join(top, "store/tmp"), Commit: "test", Image: os.Getenv("HAO_TAHOE_IMAGE")}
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

// TestTheCutOfApplesCache is the part of the step that cuts CoreWiFi out of Tahoe's real shared cache, alone: the signed
// library and the report of the cut are the files the row tahoe_native_donors pins. HAO_TAHOE_CACHE is a folder with the
// cache family; the hao tree is this checkout. Nothing is written but in the test's own folder.
func TestTheCutOfApplesCache(t *testing.T) {
	cache := os.Getenv("HAO_TAHOE_CACHE")
	if cache == "" {
		t.Skip("HAO_TAHOE_CACHE is not set")
	}
	const top = "../../../../.."
	r, err := readRecipe(top)
	if err != nil {
		t.Fatal(err)
	}
	id := work.MakeStep(Rows[0])
	plan := work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: id, Layer: "l", Name: "Intel drivers"}}}
	dir := t.TempDir()
	d := &donor{operation: "native", dir: filepath.Join(dir, "row")}
	start := time.Now()
	j := work.Begin(context.Background(), plan, func(run *work.Run) error {
		return run.Step(id, func(ctx context.Context, rep *work.Report) error {
			m := &maker{Config: Config{Top: top}, rep: rep, recipe: r, dir: dir}
			m.caches.cut = true
			if err := errors.Join(os.Symlink(cache, m.path("os-cache")), os.Mkdir(d.dir, 0o755)); err != nil {
				return err
			}
			if err := m.cutImages(ctx); err != nil {
				return err
			}
			return m.addCut(d)
		})
	})
	for range j.Events() {
	}
	if err := j.Wait(); err != nil {
		t.Fatal(err)
	}
	t.Logf("cut, signed and recorded in %.2f s", time.Since(start).Seconds())
	if len(d.records) != 1 || len(d.jobs) != 1 {
		t.Fatalf("%d records, %d files", len(d.records), len(d.jobs))
	}
	if r := d.records[0]; r.Path != "System/Library/PrivateFrameworks/CoreWiFi.framework/Versions/A/CoreWiFi" || r.Mode != "755" || r.Flags != "80000" ||
		r.Size != 5908288 || r.Source != "cache/dyld_shared_cache_x86_64h:/"+r.Path || r.MetaFrom != "recipe cache_images" || r.Extraction != "cache-images.json" {
		t.Errorf("the record: %+v", r)
	}
	for file, want := range map[string]string{
		d.jobs[0].src: "7d8694dd20f714e2f182afbd06296053d220fa6183355b2380dd557a0e64ef08",
		filepath.Join(d.dir, "cache-images.json"): "9f9f5e7e3d1babe4e4f8d67f1e55b7e187a31249c0183c384a45270c3de3add2",
	} {
		if got, err := hashFile(context.Background(), file, func(int64) {}); err != nil || got != want {
			t.Errorf("%s: sha256 %s %v, the row's file has %s", filepath.Base(file), got, err, want)
		}
	}
}
