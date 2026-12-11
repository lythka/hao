package quad

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lythka/hao/internal/core/artifact"
	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/core/worker/workertest"
)

type testRow struct {
	name, path, sha string
}

func (r testRow) Name() string          { return r.name }
func (r testRow) Path() string          { return r.path }
func (r testRow) SHA256() string        { return r.sha }
func (r testRow) At(p string) artifact.RowHandle {
	r.path = p
	return r
}
func (r testRow) Check(ctx context.Context, count func(int64)) error {
	got, err := r.HashKnown(ctx, r.path, nil, count)
	if err != nil {
		return err
	}
	if got != r.sha {
		return fmt.Errorf("%s: sha256 %s, want %s", r.name, got, r.sha)
	}
	return nil
}
func (r testRow) HashKnown(ctx context.Context, dir string, known map[string]string, count func(int64)) (string, error) {
	var lines []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		sum, ok := known[rel]
		if !ok {
			sum, err = work.HashFile(ctx, nil, p, count)
			if err != nil {
				return err
			}
		}
		var b bytes.Buffer
		work.TreeHashLine(&b, rel, 0o644, "file "+sum)
		lines = append(lines, b.String())
		return nil
	})
	if err != nil {
		return "", err
	}
	slices.Sort(lines)
	return work.SHA256([]byte(strings.Join(lines, ""))), nil
}
func (r testRow) Complete(rel, from string) error {
	dst := filepath.Join(r.path, rel)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.Rename(from, dst)
}

type testStore map[string]testRow

func (s testStore) Find(name string) (artifact.RowHandle, bool) {
	r, ok := s[name]
	return r, ok
}

func firstFatSlice(data []byte) []byte {
	be := binary.BigEndian
	off := be.Uint32(data[16:20])
	ln := be.Uint32(data[20:24])
	return data[off : off+ln]
}

// fixture is a store whose row is what a worker that makes "runtime" and an x86_64 program gives, signed; and
// that worker, which makes MADE instead of "runtime" when it is not empty, and counts its runs.
func fixture(t *testing.T, made string) (Config, string, *int) {
	t.Helper()
	fat, err := os.ReadFile("../../../internal/engine/codesig/testdata/corpus/macho/fat-x86_64-arm64e")
	if err != nil {
		t.Fatal(err)
	}
	program := firstFatSlice(fat)
	icbe := filepath.Join(t.TempDir(), "iCBE.dylib")
	if err := os.WriteFile(icbe, program, 0o644); err != nil {
		t.Fatal(err)
	}
	if outb, err := exec.Command("/usr/bin/codesign", "-f", "-s", "-", icbe).CombinedOutput(); err != nil {
		t.Skip("codesign:", err, string(outb))
	}
	signed, _ := os.ReadFile(icbe)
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
	tr := testRow{name: Row, path: filepath.Join(top, "row")}
	wantSHA, err := tr.HashKnown(context.Background(), want, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tr.sha = wantSHA
	store := testStore{Row: tr}
	runs := new(int)
	c := Config{Store: store, OCLP: "/oclp", Work: t.TempDir(),
		reserve: func(b []byte) ([]byte, error) { return b, nil },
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
	r, _ := c.Store.Find(Row)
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
