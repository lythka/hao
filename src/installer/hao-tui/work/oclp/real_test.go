package oclp

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/apple27"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place"
)

// realConfig is the step on the real PatcherSupportPkg: HAO_OCLP_TOP is a hao tree of its own (not a checkout with a shared
// store: the row is written into its store/) that has the input rows psp_2.0.5 and oclp_source in place.
func realConfig(t *testing.T) Config {
	t.Helper()
	top := os.Getenv("HAO_OCLP_TOP")
	if top == "" {
		t.Skip("HAO_OCLP_TOP is not set")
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
	c := Config{Top: top, Tree: tree, Work: filepath.Join(top, "store/tmp"), Commit: "test"}
	c.Image, c.ImagePin = row("psp_2.0.5")
	c.Source, c.SourcePin = row("oclp_source")
	if err := os.MkdirAll(c.Work, 0o755); err != nil {
		t.Fatal(err)
	}
	return c
}

// clean refuses a work folder that holds anything, and an image that is still attached.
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
		if strings.Contains(s.Text(), c.Work) || strings.Contains(s.Text(), resolved(c.Image)) {
			t.Errorf("still attached: %s", s.Text())
		}
	}
}

// TestTheRealRow makes the row from the real PatcherSupportPkg; it is what hao's row says, or Make fails. A row that is
// there is kept, so a second making needs it moved away.
func TestTheRealRow(t *testing.T) {
	c := realConfig(t)
	start := time.Now()
	phase := ""
	end, err := run(t, c, func(e work.Event, _ *work.Job) {
		switch e := e.(type) {
		case work.Progress:
			if e.Phase != phase {
				t.Logf("%6.1f s  %s (%.2f GB)", time.Since(start).Seconds(), e.Phase, float64(e.Total)/1e9)
				phase = e.Phase
			}
			if e.Done > e.Total {
				t.Errorf("%s: %d of %d", e.Phase, e.Done, e.Total)
			}
		case work.Line:
			t.Logf("%6.1f s  %.200s", time.Since(start).Seconds(), e.Text)
		}
	})
	t.Logf("%v in %.1f s", end.State, time.Since(start).Seconds())
	if err != nil || !end.State.OK() {
		var s *work.Stop
		if errors.As(err, &s) {
			err = fmt.Errorf("%w (%v)", err, s.Err)
		}
		t.Fatal(err)
	}
	clean(t, c)
}

// TestStoppedOnTheRealImage stops the step as soon as it copies; the image is detached and nothing is left.
func TestStoppedOnTheRealImage(t *testing.T) {
	c := realConfig(t)
	if row, _ := c.Tree.Find(Row); fileThere(row.Path) {
		t.Skipf("%s is there: it would be kept", row.Path)
	}
	var asked time.Time
	end, err := run(t, c, func(e work.Event, j *work.Job) {
		if p, ok := e.(work.Progress); ok && asked.IsZero() && p.Phase == "copying" {
			asked = time.Now()
			j.Stop()
		}
	})
	t.Logf("%v %.1f s after the stop", end.State, time.Since(asked).Seconds())
	if end.State != work.Stopped || !errors.Is(err, work.ErrStopped) {
		t.Fatalf("%v %v", end.State, err)
	}
	clean(t, c)
	if row, _ := c.Tree.Find(Row); fileThere(row.Path) {
		t.Errorf("%s is there", row.Path)
	}
}
