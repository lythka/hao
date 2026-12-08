package pysite

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place"
)

// entry is one file of a test wheel.
type entry struct {
	name, data string
	mode       fs.FileMode
}

func file(t *testing.T, name string, b []byte) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return name
}

// makeWheel writes a wheel with ENTRIES at NAME.
func makeWheel(t *testing.T, name string, entries ...entry) string {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if !strings.HasSuffix(e.name, "/") {
			h.SetMode(e.mode)
		}
		w, err := z.CreateHeader(h)
		if err == nil {
			_, err = w.Write([]byte(e.data))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return file(t, name, b.Bytes())
}

// tree is a hao tree with two wheels, as the Python's own test has them, and a work folder.
type tree struct {
	top string
	t   *testing.T
}

// row writes the common row NAME for the file AT; an empty SUM is the file's own.
func (tr tree) row(name, at, sum string) {
	tr.t.Helper()
	if sum == "" {
		b, err := os.ReadFile(at)
		if err != nil {
			tr.t.Fatal(err)
		}
		sum = fmt.Sprintf("%x", sha256.Sum256(b))
	}
	file(tr.t, filepath.Join(tr.top, common, name), []byte("# a test row\n"+sum+" "+at+"\n"))
}

func (tr tree) config() Config {
	tr.t.Helper()
	t, err := place.OpenTree(tr.top, "a")
	if err != nil {
		tr.t.Fatal(err)
	}
	return Config{Top: tr.top, Tree: t, Work: filepath.Join(tr.top, "work"), Commit: "c0"}
}

// the site the two wheels make, as hao's rows hash a folder: each folder's entries by name, then its folders
var want = []struct {
	rel, data string
	mode      fs.FileMode
}{
	{"alpha", "dir", 0o755}, {"alpha-1.0.dist-info", "dir", 0o755}, {"alpha_extra.py", "X = 2\n", 0o644}, {"beta.py", "B = 2\n", 0o644},
	{"alpha/__init__.py", "A = 1\n", 0o644}, {"alpha/_speed.so", "\xcf\xfa\xed\xfe", 0o755}, {"alpha-1.0.dist-info/RECORD", "alpha/__init__.py,,\n", 0o644},
}

func pin() string {
	h := sha256.New()
	for _, w := range want {
		body := "dir"
		if w.data != "dir" {
			body = fmt.Sprintf("file %x", sha256.Sum256([]byte(w.data)))
		}
		fmt.Fprintf(h, "%s %04o %s\n", w.rel, w.mode, body)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

const rowPath = "store/artifacts/python-site-1/site"

func newTree(t *testing.T) tree {
	t.Helper()
	tr := tree{t.TempDir(), t}
	write := func(name, text string) { file(t, filepath.Join(tr.top, name), []byte(text)) }
	write("pipeline/release-classes.json", "{}")
	write("pipeline/assemblies/a.json", `{"golden_build": "27G", "donor_build": "26T"}`)
	write("pipeline/inputs/golden/27G/none", "- none\n")
	write("pipeline/inputs/26T/none", "- none\n")
	write(common+"/other_row", "- store\n") // not a wheel's row: not read
	write(common+"/"+Row, "# the site\n"+pin()+" "+rowPath+"\n")
	if err := os.Mkdir(filepath.Join(tr.top, "work"), 0o755); err != nil {
		t.Fatal(err)
	}
	a := makeWheel(t, filepath.Join(tr.top, "wheels/alpha-1.0-py3-none-any.whl"),
		entry{"alpha/", "", 0}, entry{"alpha/__init__.py", "A = 1\n", 0o664}, entry{"alpha/_speed.so", "\xcf\xfa\xed\xfe", 0o775},
		entry{"alpha-1.0.dist-info/RECORD", "alpha/__init__.py,,\n", 0o664}, entry{"alpha-1.0.data/scripts/alpha", "#!python\n", 0o755},
		entry{"alpha-1.0.data/data/testing/tox.ini", "[tox]\n", 0o644}, entry{"alpha-1.0.data/purelib/alpha_extra.py", "X = 2\n", 0o644},
		entry{"alpha-1.0.data/purelib", "not below it\n", 0o644})
	b := makeWheel(t, filepath.Join(tr.top, "wheels/beta-2.0-py3-none-any.whl"), entry{"beta.py", "B = 2\n", 0o644})
	tr.row(prefix+"alpha", a, "")
	tr.row(prefix+"beta", b, "")
	return tr
}

// run runs the step and gives its events to SEE.
func run(t *testing.T, c Config, see func(work.Event, *work.Job)) (work.End, error) {
	t.Helper()
	id := work.MakeStep(Row)
	plan := work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: id, Layer: "l", Name: "Python packages"}}}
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

// clean refuses a work folder that holds anything.
func clean(t *testing.T, c Config) {
	t.Helper()
	if left, err := os.ReadDir(c.Work); err != nil || len(left) > 0 {
		t.Errorf("left in the work folder: %v %v", left, err)
	}
}

// nothing refuses anything left of a run that did not end well.
func nothing(t *testing.T, c Config) {
	t.Helper()
	clean(t, c)
	if _, err := os.Lstat(filepath.Join(c.Top, "store")); err == nil {
		t.Error("something was put in place")
	}
}

func TestTheSiteIsMadeAndThenKept(t *testing.T) {
	old := syscall.Umask(0o077) // this user's umask does not reach the result
	defer syscall.Umask(old)
	tr := newTree(t)
	c := tr.config()
	end, err := run(t, c, func(e work.Event, _ *work.Job) { // the queue keeps a step's latest progress only: not every phase is seen
		if p, ok := e.(work.Progress); ok {
			if p.Done > p.Total {
				t.Errorf("%s: %d of %d", p.Phase, p.Done, p.Total)
			}
		}
	})
	if err != nil || end.State != work.Done {
		t.Fatalf("%v %v", end.State, err)
	}
	site := filepath.Join(tr.top, rowPath)
	seen := 0
	err = filepath.WalkDir(site, func(name string, d fs.DirEntry, err error) error {
		if err != nil || name == site {
			return err
		}
		rel, _ := filepath.Rel(site, name)
		st, _ := d.Info()
		for _, w := range want {
			if w.rel != rel {
				continue
			}
			seen++
			if st.Mode().Perm() != w.mode || d.IsDir() != (w.data == "dir") {
				t.Errorf("%s: %v", rel, st.Mode())
			}
			if b, _ := os.ReadFile(name); !d.IsDir() && string(b) != w.data {
				t.Errorf("%s holds %q", rel, b)
			}
			return nil
		}
		t.Errorf("%s was written", rel)
		return nil
	})
	if st, _ := os.Stat(site); err != nil || seen != len(want) || st.Mode().Perm() != 0o755 {
		t.Errorf("%v: %d of %d, the site %v", err, seen, len(want), st.Mode())
	}
	var record struct {
		Unit, Commit, Content string
		Files                 int
		Wheels                map[string]struct{ File, SHA256 string }
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(site), "build.json"))
	if err == nil {
		err = json.Unmarshal(bytes.Replace(b, []byte("content_sha256"), []byte("content"), 1), &record)
	}
	if err != nil || record.Files != 5 || record.Commit != "c0" || record.Content != pin() || len(record.Wheels) != 2 ||
		record.Wheels[prefix+"beta"].File != "beta-2.0-py3-none-any.whl" || len(record.Wheels[prefix+"beta"].SHA256) != 64 {
		t.Errorf("the record: %v %+v", err, record)
	}
	clean(t, c)

	// again: it is kept, and the wheels are not needed for that
	if err := os.RemoveAll(filepath.Join(tr.top, "wheels")); err != nil {
		t.Fatal(err)
	}
	if end, err := run(t, c, nil); err != nil || end.State != work.Kept {
		t.Fatalf("again: %v %v", end.State, err)
	}
	clean(t, c)

	// changed since: refused, and left as it is
	changed := file(t, filepath.Join(site, "beta.py"), []byte("B = 3\n"))
	end, err = run(t, c, nil)
	var s *work.Stop
	if end.State != work.Failed || !errors.As(err, &s) || !strings.Contains(s.Left, "not overwritten") || len(s.Do) == 0 {
		t.Fatalf("changed: %v %#v", end.State, err)
	}
	if b, _ := os.ReadFile(changed); string(b) != "B = 3\n" {
		t.Errorf("it was overwritten: %q", b)
	}
	clean(t, c)
}

func TestWhatIsRefused(t *testing.T) {
	other := func(entries ...entry) func(*testing.T, tree) {
		return func(t *testing.T, tr tree) {
			tr.row(prefix+"beta", makeWheel(t, filepath.Join(tr.top, "wheels/gamma-1-py3-none-any.whl"), entries...), "")
		}
	}
	for name, c := range map[string]struct {
		change func(*testing.T, tree)
		says   string
	}{
		"another wheel than the row's": {func(_ *testing.T, tr tree) {
			tr.row(prefix+"beta", filepath.Join(tr.top, "wheels/beta-2.0-py3-none-any.whl"), strings.Repeat("0", 64))
		}, "is not 0000"},
		"a wheel that is not there": {func(_ *testing.T, tr tree) {
			tr.row(prefix+"beta", filepath.Join(tr.top, "wheels/none.whl"), strings.Repeat("0", 64))
		}, "could not be opened"},
		"a folder for a wheel": {func(t *testing.T, tr tree) {
			file(t, filepath.Join(tr.top, "wheels/folder.whl/x"), nil)
			tr.row(prefix+"beta", filepath.Join(tr.top, "wheels/folder.whl"), strings.Repeat("0", 64))
		}, "is not a file"},
		"a row that is not a wheel": {func(t *testing.T, tr tree) {
			tr.row(prefix+"beta", file(t, filepath.Join(tr.top, "wheels/beta.tar"), []byte("x")), "")
		}, "is not a wheel"},
		"a wheel that is not a zip": {func(t *testing.T, tr tree) {
			tr.row(prefix+"beta", file(t, filepath.Join(tr.top, "wheels/text.whl"), []byte("not a zip")), "")
		}, "cannot be read as a wheel"},
		"no wheels": {func(t *testing.T, tr tree) {
			for _, n := range []string{"alpha", "beta"} {
				if err := os.Remove(filepath.Join(tr.top, common, prefix+n)); err != nil {
					t.Fatal(err)
				}
			}
		}, "no python_site_* rows"},
		"two wheels with one file":   {other(entry{"alpha/__init__.py", "other\n", 0o644}), "both write alpha/__init__.py"},
		"one file twice in a wheel":  {other(entry{"g.py", "1\n", 0o644}, entry{"g-1.data/purelib/g.py", "2\n", 0o644}), "both write g.py"},
		"a name that leaves":         {other(entry{"../escape.py", "x\n", 0o644}), "unsafe entry"},
		"a name that leaves later":   {other(entry{"g/../../escape.py", "x\n", 0o644}), "unsafe entry"},
		"a name with .. inside":      {other(entry{"g/../beta.py", "x\n", 0o644}), "unsafe entry"},
		"a whole path":               {other(entry{"/tmp/escape.py", "x\n", 0o644}), "unsafe entry"},
		"a second spelling":          {other(entry{"alpha/./__init__.py", "x\n", 0o644}), "unsafe entry"},
		"a name that leaves in data": {other(entry{"g-1.data/purelib/../../x.py", "x\n", 0o644}), "unsafe entry"},
		"a file where a folder is":   {other(entry{"alpha", "x\n", 0o644}), "alpha"},
		"a site that is not the pin": {other(entry{"beta.py", "B = 3\n", 0o644}), "did not come out"},
		"a mode that is not the pin": {other(entry{"beta.py", "B = 2\n", 0o755}), "did not come out"},
	} {
		t.Run(name, func(t *testing.T) {
			tr := newTree(t)
			c.change(t, tr)
			conf := tr.config()
			end, err := run(t, conf, nil)
			var s *work.Stop
			if end.State != work.Failed || !errors.As(err, &s) || len(s.Do) == 0 {
				t.Fatalf("%v %#v", end.State, err)
			}
			if text := fmt.Sprint(s, s.Err); !strings.Contains(text, c.says) {
				t.Errorf("it says %q", text)
			}
			nothing(t, conf)
			if _, err := os.Lstat(filepath.Join(filepath.Dir(tr.top), "escape.py")); err == nil {
				t.Error("a file was written outside")
			}
		})
	}
}

func TestStopped(t *testing.T) {
	for _, at := range []string{"alpha/__init__.py", "beta.py"} {
		tr := newTree(t)
		c := tr.config()
		var job *work.Job
		c.before = func(rel string) {
			if rel == at {
				job.Stop()
			}
		}
		id := work.MakeStep(Row)
		plan := work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: id, Layer: "l"}}}
		started := make(chan struct{})
		job = work.Begin(t.Context(), plan, func(r *work.Run) error {
			<-started
			return r.Step(id, func(ctx context.Context, rep *work.Report) error { return Make(ctx, rep, c) })
		})
		close(started)
		if err := job.Wait(); !errors.Is(err, work.ErrStopped) {
			t.Fatalf("stopped at %s: %v", at, err)
		}
		nothing(t, c)
	}
}
