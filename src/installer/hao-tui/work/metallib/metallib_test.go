package metallib

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/worker"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/worker/shaderrepair"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/worker/workertest"
)

// The libraries of the test's System, by row, as the lists name them.
var libs = map[string][]string{
	"hello_metallib_golden_gate": {"System/Library/PrivateFrameworks/S.framework/Versions/A/Resources/default.metallib"},
	"metallib_repairs_golden_gate": {"System/Library/Frameworks/M.framework/Versions/A/Resources/default.metallib",
		"System/Library/Frameworks/M.framework/Versions/A/Resources/more/C.metallib"},
}

var rowPath = map[string]string{
	"hello_metallib_golden_gate":   "store/artifacts/hello",
	"metallib_repairs_golden_gate": "store/artifacts/repairs/payload",
}

func repaired(b []byte) []byte { return append([]byte("repaired "), b...) }

// fixture is a hao tree with the two rows' lists and pins, a System folder for the image, and the Config to make them.
func fixture(t *testing.T) (Config, string) {
	t.Helper()
	top := t.TempDir()
	sys := filepath.Join(t.TempDir(), "system")
	files := map[string]string{
		"pipeline/assemblies/a.json":                        `{"golden_build": "26B131", "donor_build": "25G342"}`,
		"pipeline/release-classes.json":                     `{"rows": {}}`,
		"pipeline/inputs/25G342/.keep":                      "",
		"pipeline/inputs/common/" + shaderrepair.Row:        strings.Repeat("a", 64) + " store/artifacts/worker/shader-repair\n",
		"src/cache/metallib/profiles/hello-golden-gate.txt": "# the hello\nrewrite " + libs["hello_metallib_golden_gate"][0] + "\n",
		"src/cache/metallib/profiles/metallib-repairs-golden-gate.txt": "golden-gate " + libs["metallib_repairs_golden_gate"][0] +
			"\ngolden-gate " + libs["metallib_repairs_golden_gate"][1] + "\n",
	}
	for name, text := range files {
		writeFile(t, filepath.Join(top, name), text)
	}
	ref := t.TempDir()
	for _, row := range Rows {
		var sums, sources strings.Builder
		for i, l := range libs[row] {
			data := []byte(fmt.Sprintf("%s library %d", row, i))
			writeFile(t, filepath.Join(sys, l), string(data))
			writeFile(t, filepath.Join(ref, row, l), string(repaired(data)))
			fmt.Fprintf(&sums, "%s  %s\n", work.SHA256(repaired(data)), l)
			fmt.Fprintf(&sources, "%s  %s\n", work.SHA256(data), l)
		}
		writeFile(t, filepath.Join(ref, row, "SHA256SUMS"), sums.String())
		writeFile(t, filepath.Join(ref, row, "SOURCES"), sources.String())
		pin(t, top, row, filepath.Join(ref, row))
	}
	tree, err := place.OpenTree(top, "a")
	if err != nil {
		t.Fatal(err)
	}
	w, err := shaderrepair.New(tree)
	if err != nil {
		t.Fatal(err)
	}
	c := Config{Top: top, Tree: tree, Repair: w, Rows: Rows, Image: "/the/image.dmg", Work: t.TempDir(), Commit: "c0ffee", Threads: 3,
		mount: func(ctx context.Context, rep *work.Report, dir, image string, fn func(*os.Root) error, _ ...string) error {
			if image != "/the/image.dmg" {
				return fmt.Errorf("attached %s", image)
			}
			root, err := os.OpenRoot(sys)
			if err != nil {
				return err
			}
			defer root.Close()
			return fn(root)
		},
		run: stand(nil)}
	return c, sys
}

// pin writes ROW's lock file with the sha256 of the folder REF, as hao's rows have it.
func pin(t *testing.T, top, row, ref string) {
	t.Helper()
	file := filepath.Join(top, "pipeline/inputs/golden/26B131", row)
	writeFile(t, file, "# hash: without build.json\n- x\n")
	r, err := place.NewTree(top)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := r.Rows(filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	sum, err := rows[row].Hash(context.Background(), ref, nil)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, file, "# hash: without build.json\n"+sum+" "+rowPath[row]+"\n")
}

func writeFile(t *testing.T, file, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(file, 0o644); err != nil {
		t.Fatal(err)
	}
}

// stand is a stand-in for the worker: it repairs each library of the request as the test's repair does, the folders
// 0755 and the files 0644. SEEN gets the request.
func stand(seen *shaderrepair.Request) func(ctx context.Context, rep *work.Report, w worker.Worker, req any, out string) (*worker.Result, error) {
	return func(ctx context.Context, rep *work.Report, w worker.Worker, req any, out string) (*worker.Result, error) {
		r := req.(shaderrepair.Request)
		if seen != nil {
			*seen = r
		}
		if w.SHA256 != strings.Repeat("a", 64) || !strings.HasSuffix(w.Path, "store/artifacts/worker/shader-repair") {
			return nil, fmt.Errorf("the worker %s %s", w.Path, w.SHA256)
		}
		res := &worker.Result{Counts: map[string]int64{"libraries": int64(len(r.Libraries))}}
		for _, l := range r.Libraries {
			data, err := os.ReadFile(l.Source)
			if err != nil {
				return nil, err
			}
			file := filepath.Join(out, l.Path)
			for dir := filepath.Dir(file); dir != out; dir = filepath.Dir(dir) {
				if err := errors.Join(os.MkdirAll(dir, 0o755), os.Chmod(dir, 0o755)); err != nil {
					return nil, err
				}
			}
			if err := errors.Join(os.WriteFile(file, repaired(data), 0o644), os.Chmod(file, 0o644)); err != nil {
				return nil, err
			}
			res.Files = append(res.Files, worker.File{Path: l.Path, Size: int64(len(data)) + 9, SHA256: work.SHA256(repaired(data))})
		}
		return res, nil
	}
}

func make1(t *testing.T, c Config) (*workertest.Ran, error) {
	t.Helper()
	return workertest.Step(context.Background(), func(ctx context.Context, rep *work.Report) error { return Make(ctx, rep, c) })
}

func empty(t *testing.T, dir string) {
	t.Helper()
	if left, err := os.ReadDir(dir); err != nil || len(left) > 0 {
		t.Errorf("left in %s: %v %v", dir, left, err)
	}
}

func TestBothRowsFromOneRunOfTheWorker(t *testing.T) {
	c, sys := fixture(t)
	var req shaderrepair.Request
	c.run = stand(&req)
	old := syscall.Umask(0o077) // the records are 0644 all the same: the rows' sha256 has their modes
	_, err := make1(t, c)
	syscall.Umask(old)
	if err != nil {
		t.Fatal(err)
	}
	// One request: every library of both rows, in the lists' order, with the worker's profile for each recipe.
	var got []string
	for _, l := range req.Libraries {
		if !strings.HasPrefix(l.Source, sys+"/") {
			t.Errorf("%s is not in the System", l.Source)
		}
		got = append(got, l.Profile+" "+l.Path)
	}
	want := []string{"hello hello_metallib_golden_gate/" + libs["hello_metallib_golden_gate"][0],
		"golden-gate metallib_repairs_golden_gate/" + libs["metallib_repairs_golden_gate"][0],
		"golden-gate metallib_repairs_golden_gate/" + libs["metallib_repairs_golden_gate"][1]}
	if !slices.Equal(got, want) || req.Threads != 3 {
		t.Errorf("%d threads\n%q\nwant\n%q", req.Threads, got, want)
	}
	for _, name := range Rows {
		row, _ := c.Tree.Find(name)
		if err := row.Check(context.Background(), nil); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		var record map[string]any
		b, err := os.ReadFile(filepath.Join(row.Path, "build.json"))
		if err == nil {
			err = json.Unmarshal(b, &record)
		}
		if err != nil || record["commit"] != "c0ffee" || record["content_sha256"] != row.SHA256 || record["worker_sha256"] != strings.Repeat("a", 64) {
			t.Errorf("%s: the record %v %v", name, record, err)
		}
		if st, err := os.Stat(filepath.Join(row.Path, "SOURCES")); err != nil || st.Mode().Perm() != 0o644 {
			t.Errorf("%s: SOURCES %v %v", name, st, err)
		}
	}
	empty(t, c.Work)
}

func TestRowsThatAreThereAreKept(t *testing.T) {
	c, _ := fixture(t)
	if _, err := make1(t, c); err != nil {
		t.Fatal(err)
	}
	c.run = func(context.Context, *work.Report, worker.Worker, any, string) (*worker.Result, error) {
		t.Error("the worker ran for rows that are there")
		return nil, errors.New("no")
	}
	ran, err := make1(t, c)
	if err != nil {
		t.Fatal(err)
	}
	if s := ran.Board.Step("s"); s.State != work.Kept {
		t.Errorf("%v", s.State)
	}
}

func TestOnlyTheRowsAsked(t *testing.T) {
	c, _ := fixture(t)
	c.Rows = Rows[1:]
	var req shaderrepair.Request
	c.run = stand(&req)
	if _, err := make1(t, c); err != nil {
		t.Fatal(err)
	}
	hello, _ := c.Tree.Find(Rows[0])
	if _, err := os.Lstat(hello.Path); !errors.Is(err, fs.ErrNotExist) || len(req.Libraries) != 2 {
		t.Errorf("%v %d", err, len(req.Libraries))
	}
}

func TestARowThatIsThereAndWrongIsNotMadeOver(t *testing.T) {
	c, _ := fixture(t)
	repairs, _ := c.Tree.Find(Rows[1])
	writeFile(t, filepath.Join(repairs.Path, "SOURCES"), "something else\n")
	_, err := make1(t, c)
	var s *work.Stop
	if !errors.As(err, &s) || !strings.Contains(s.What, "that are there are not the ones") {
		t.Fatalf("%v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(repairs.Path, "SOURCES")); string(b) != "something else\n" {
		t.Error("it was made over")
	}
	hello, _ := c.Tree.Find(Rows[0])
	if _, err := os.Lstat(hello.Path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the hello row was put in place: %v", err)
	}
}

func TestARepairThatDiffersIsNotPutInPlace(t *testing.T) {
	c, _ := fixture(t)
	honest := stand(nil)
	c.run = func(ctx context.Context, rep *work.Report, w worker.Worker, req any, out string) (*worker.Result, error) {
		res, err := honest(ctx, rep, w, req, out)
		if err != nil {
			return nil, err
		}
		// Another repair of the last library, as the worker reads it back: the row's sha256 decides.
		last := &res.Files[len(res.Files)-1]
		data := []byte("another repair")
		last.SHA256 = work.SHA256(data)
		return res, os.WriteFile(filepath.Join(out, last.Path), data, 0o644)
	}
	ran, err := make1(t, c)
	var s *work.Stop
	if !errors.As(err, &s) || s.What != "the repaired Metal libraries did not come out as this release expects" {
		t.Fatalf("%v", err)
	}
	// The log says each file's sha256, for a report.
	if !slices.ContainsFunc(ran.Log, func(l string) bool { return strings.Contains(l, work.SHA256([]byte("another repair"))) }) {
		t.Errorf("%q", ran.Log)
	}
	for _, name := range Rows {
		row, _ := c.Tree.Find(name)
		if _, err := os.Lstat(row.Path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s was put in place: %v", name, err)
		}
	}
	empty(t, c.Work)
}

func TestAListTheWorkerCannotUseIsRefusedFirst(t *testing.T) {
	for _, line := range []string{"lower System/a.metallib", "golden-gate ../a.metallib", "golden-gate /System/a.metallib", "# nothing"} {
		c, _ := fixture(t)
		writeFile(t, filepath.Join(c.Top, profiles, "metallib-repairs-golden-gate.txt"), line+"\n")
		c.run = func(context.Context, *work.Report, worker.Worker, any, string) (*worker.Result, error) {
			t.Error("the worker ran")
			return nil, errors.New("no")
		}
		_, err := make1(t, c)
		var s *work.Stop
		if !errors.As(err, &s) || s.Why != "hao's list of them cannot be used" {
			t.Errorf("%s: %v", line, err)
		}
		empty(t, c.Work)
	}
}
