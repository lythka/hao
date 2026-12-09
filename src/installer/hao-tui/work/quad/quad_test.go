package quad

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/codesig"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place/placetest"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/worker/workertest"
)

// fixture is a tree whose row is what a worker that makes "runtime" and codesig's x86_64 program gives, signed; and
// that worker, which makes MADE instead of "runtime" when it is not empty, and counts its runs.
func fixture(t *testing.T, made string) (Config, string, *int) {
	t.Helper()
	fat, err := os.ReadFile("../codesig/testdata/corpus/macho/fat-x86_64-arm64e")
	if err != nil {
		t.Fatal(err)
	}
	program := codesig.Slices(fat)[0].Data
	icbe := filepath.Join(t.TempDir(), "iCBE.dylib")
	if err := os.WriteFile(icbe, program, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := codesig.Codesign(context.Background(), "-f", "-s", "-", icbe); err != nil {
		t.Skip("codesign:", err)
	}
	signed, _ := os.ReadFile(icbe)
	if signed, err = codesig.Reserve(signed); err != nil {
		t.Fatal(err)
	}
	want, top := t.TempDir(), t.TempDir()
	for rel, f := range map[string]struct {
		b    []byte
		mode os.FileMode
	}{split: {[]byte("runtime"), 0o644}, compiler: {signed, 0o755},
		"SHA256SUMS": {[]byte(work.SHA256([]byte("runtime")) + "  " + split + "\n" + work.SHA256(signed) + "  " + compiler + "\n"), 0o644}} {
		p := filepath.Join(want, rel)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, f.b, f.mode)); err != nil {
			t.Fatal(err)
		}
	}
	runs := new(int)
	c := Config{Tree: placetest.Tree(t, top, map[string]placetest.Row{Row: {Path: "row", Want: want}}), OCLP: "/oclp", Work: t.TempDir(),
		run: func(_ context.Context, _ *work.Report, r Request, out string) (map[string]string, error) {
			*runs++
			if r.LLVM != "/oclp/"+llvm || r.Runtime != "/oclp/"+from+"/"+split || r.Compiler != "/oclp/"+from+"/"+compiler {
				return nil, errors.New("not OCLP's files")
			}
			b := []byte("runtime")
			if made != "" {
				b = []byte(made)
			}
			return map[string]string{"runtime.igil64.split": work.SHA256(b)},
				errors.Join(os.WriteFile(filepath.Join(out, "runtime.igil64.split"), b, 0o600), os.WriteFile(filepath.Join(out, "iCBE.dylib"), program, 0o600))
		}}
	return c, filepath.Join(top, "row"), runs
}

func makeIt(c Config) error {
	_, err := workertest.Step(context.Background(), func(ctx context.Context, rep *work.Report) error { return Make(ctx, rep, c) })
	return err
}

// TestMade: the worker's files are signed and listed, the row checks and takes its place over what was there; a second
// run keeps it without the worker.
func TestMade(t *testing.T) {
	c, row, runs := fixture(t, "")
	if err := os.MkdirAll(filepath.Join(row, "old"), 0o755); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := makeIt(c); err != nil {
			t.Fatal(err)
		}
	}
	r, _ := c.Tree.Find(Row)
	if err := r.Check(context.Background(), nil); err != nil || *runs != 1 {
		t.Fatal(err, *runs)
	}
	if left, _ := os.ReadDir(c.Work); len(left) != 0 {
		t.Errorf("left in the work folder: %v", left)
	}
}

// TestRefused: a runtime that is not the pinned one, a worker that stops, and no worker in the release put nothing in
// place.
func TestRefused(t *testing.T) {
	c, row, _ := fixture(t, "another")
	if err := makeIt(c); err == nil || !strings.Contains(err.Error(), "did not come out") {
		t.Errorf("another runtime: %v", err)
	}
	c2, row2, _ := fixture(t, "")
	c2.OCLP = "/elsewhere"
	if err := makeIt(c2); err == nil {
		t.Error("a worker that stopped")
	}
	c3, row3, _ := fixture(t, "")
	c3.run = nil
	if err := makeIt(c3); err == nil || !strings.Contains(fmt.Sprint(err, errors.Unwrap(err)), WorkerRow) {
		t.Errorf("no worker: %v", err)
	}
	for i, c := range []Config{c, c2, c3} {
		if _, err := os.Stat([]string{row, row2, row3}[i]); err == nil {
			t.Errorf("case %d: the row is there", i)
		}
		if left, _ := os.ReadDir(c.Work); len(left) != 0 {
			t.Errorf("case %d: left in the work folder: %v", i, left)
		}
	}
}
