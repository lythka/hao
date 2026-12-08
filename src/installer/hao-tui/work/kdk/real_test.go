package kdk

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/apple27"
)

// The Kernel Debug Kit of the donor build 25G342 (input row kdk).
const (
	realPin  = "219f27c7e039b6ab3426496e0d5852d55a31d00b3d3984d855cba04377c5dba0"
	realName = "Kernel_Debug_Kit_26.7.3_build_25G342.dmg"
)

// realConfig is the step on Apple's file: HAO_KDK_IMAGE is the kit's image (a copy: the row's own may be in use) and
// HAO_KDK_WORK an empty folder with 6 GB free around it.
func realConfig(t *testing.T) Config {
	t.Helper()
	image, dir := os.Getenv("HAO_KDK_IMAGE"), os.Getenv("HAO_KDK_WORK")
	if image == "" || dir == "" {
		t.Skip("HAO_KDK_IMAGE and HAO_KDK_WORK are not set")
	}
	if left := names(t, dir); len(left) != 0 {
		t.Fatalf("%s is not empty: %v", dir, left)
	}
	c := Config{Image: image, Pin: apple27.Pin{SHA256: realPin}, Work: filepath.Join(dir, "work"), Out: filepath.Join(dir, "out", "kdk")}
	for _, d := range []string{c.Work, filepath.Dir(c.Out)} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if err := errors.Join(removeAll(c.Work), removeAll(filepath.Dir(c.Out))); err != nil {
			t.Error(err)
		}
	})
	return c
}

// entry is what is compared of one file: its kind and mode, a link's target, a file's sha256, and the first of the names
// that are one file.
type entry struct {
	mode         fs.FileMode
	target, hash string
	same         string
}

// entries are the entries of the folder TOP by path, TOP itself as ".".
func entries(t *testing.T, top string) map[string]entry {
	t.Helper()
	out, first := map[string]entry{}, map[uint64]string{}
	err := filepath.WalkDir(top, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(top, name)
		e := entry{mode: st.Mode()}
		switch {
		case st.Mode()&fs.ModeSymlink != 0:
			e.target, err = os.Readlink(name)
		case st.Mode().IsRegular():
			var f *os.File
			if f, err = os.Open(name); err == nil {
				h := sha256.New()
				_, err = io.Copy(h, f)
				f.Close()
				e.hash = hex.EncodeToString(h.Sum(nil))
			}
			if sys := st.Sys().(*syscall.Stat_t); sys.Nlink > 1 {
				if first[sys.Ino] == "" {
					first[sys.Ino] = rel
				}
				e.same = first[sys.Ino]
			}
		}
		out[rel] = e
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// attachedUnder lists the images attached from or at a path under DIR.
func attachedUnder(t *testing.T, dir string) (out []string) {
	t.Helper()
	b, err := exec.Command("/usr/bin/hdiutil", "info").Output()
	if err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(dir)
	for s := bufio.NewScanner(strings.NewReader(string(b))); s.Scan(); {
		if strings.Contains(s.Text(), dir+"/") || real != "" && strings.Contains(s.Text(), real+"/") {
			out = append(out, s.Text())
		}
	}
	return out
}

// TestApplesKit expands the real kit and, with HAO_KDK_PKGUTIL=1, compares it with what `pkgutil --expand-full` makes of
// the same image: every path, kind, mode, link and sha256 of Extensions and SystemVersion.plist. pkgutil's 5 GB are
// removed before the kit is expanded here.
func TestApplesKit(t *testing.T) {
	c := realConfig(t)
	var want map[string]entry
	if os.Getenv("HAO_KDK_PKGUTIL") != "" {
		ref := filepath.Join(filepath.Dir(c.Out), "pkgutil")
		start := time.Now()
		_, _, err := step(t, func(ctx context.Context, rep *work.Report) error {
			return apple27.Mounted(ctx, rep, c.Work, c.Image, func(root *os.Root) error {
				b, err := exec.CommandContext(ctx, "/usr/sbin/pkgutil", "--expand-full", filepath.Join(root.Name(), packageName), ref).CombinedOutput()
				if err != nil {
					return fmt.Errorf("pkgutil: %w: %s", err, b)
				}
				return nil
			})
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("pkgutil --expand-full: %.1f s", time.Since(start).Seconds())
		want = entries(t, filepath.Join(ref, "KDK.pkg/Payload"))
		maps.DeleteFunc(want, func(name string, _ entry) bool {
			return !slices.Contains([]string{".", "System", "System/Library", filepath.Dir(SystemVersion), SystemVersion, Extensions}, name) &&
				!strings.HasPrefix(name, Extensions+"/")
		})
		if err := removeAll(ref); err != nil {
			t.Fatal(err)
		}
	}

	start, phase, over := time.Now(), "", false
	end, last, err := step(t, func(ctx context.Context, rep *work.Report) error { return Expand(ctx, rep, c) }, func(p work.Progress, _ *work.Job) {
		if p.Phase != phase {
			t.Logf("%6.1f s  %s (%.2f GB)", time.Since(start).Seconds(), p.Phase, float64(p.Total)/1e9)
			phase = p.Phase
		}
		over = over || p.Done > p.Total
	})
	t.Logf("Expand: %v in %.1f s", end.State, time.Since(start).Seconds())
	if err != nil || !end.State.OK() {
		var s *work.Stop
		if errors.As(err, &s) {
			err = fmt.Errorf("%w (%v)", err, s.Err)
		}
		t.Fatal(err)
	}
	if over || last.Done != last.Total || last.Fraction != 1 {
		t.Errorf("progress: over %v, at the end %d of %d (%v)", over, last.Done, last.Total, last.Fraction)
	}
	if left, on := names(t, c.Work), attachedUnder(t, filepath.Dir(c.Work)); len(left) != 0 || len(on) != 0 {
		t.Errorf("left in the work folder: %v; attached: %v", left, on)
	}
	if left := names(t, filepath.Dir(c.Out)); !slices.Equal(left, []string{"kdk"}) {
		t.Errorf("beside the made folder: %v", left)
	}
	got := entries(t, c.Out)
	var files, size int64
	for name, e := range got {
		if e.mode.IsRegular() {
			st, _ := os.Lstat(filepath.Join(c.Out, name))
			files, size = files+1, size+st.Size()
		}
	}
	t.Logf("%d entries, %d files, %.2f GB", len(got), files, float64(size)/1e9)
	if top := os.Getenv("HAO_KDK_TOP"); top != "" { // a hao tree: its Python takes the folder as KDK_EXPANDED
		b, err := exec.Command("python3.14", "-I", filepath.Join(top, "pipeline/lock.py"), "expanded-kdk", c.Out, realName).CombinedOutput()
		if err != nil || strings.TrimSpace(string(b)) != c.Out {
			t.Errorf("lock.py expanded-kdk: %v: %s", err, b)
		}
	}
	if want == nil {
		return
	}
	differ := 0
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if g, ok := got[name]; !ok {
			differ++
			t.Errorf("%s: only pkgutil has it", name)
		} else if g != want[name] {
			differ++
			t.Errorf("%s: %+v, pkgutil %+v", name, g, want[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(got)) {
		if _, ok := want[name]; !ok {
			differ++
			t.Errorf("%s: pkgutil does not have it", name)
		}
	}
	t.Logf("compared with pkgutil: %d entries, %d differ", len(want), differ)
}

// TestStoppedOnApplesKit stops the step in each phase: it ends soon, and nothing is left or attached.
func TestStoppedOnApplesKit(t *testing.T) {
	c := realConfig(t)
	for _, at := range []struct {
		phase string
		part  float64
	}{{"checking", 0.5}, {"unpacking", 0}, {"unpacking", 0.5}} {
		var asked time.Time
		end, _, err := step(t, func(ctx context.Context, rep *work.Report) error { return Expand(ctx, rep, c) }, func(p work.Progress, j *work.Job) {
			if asked.IsZero() && p.Phase == at.phase && float64(p.Done) >= at.part*float64(p.Total) {
				asked = time.Now()
				j.Stop()
			}
		})
		t.Logf("stopped at %.0f%% of %s: %v after %.1f s", 100*at.part, at.phase, end.State, time.Since(asked).Seconds())
		if end.State != work.Stopped || !errors.Is(err, work.ErrStopped) {
			t.Fatalf("%v %v", end.State, err)
		}
		if left, on := names(t, c.Work), attachedUnder(t, filepath.Dir(c.Work)); len(left) != 0 || len(on) != 0 {
			t.Errorf("left in the work folder: %v; attached: %v", left, on)
		}
		if left := names(t, filepath.Dir(c.Out)); len(left) != 0 {
			t.Errorf("beside the folder to make: %v", left)
		}
	}
}
