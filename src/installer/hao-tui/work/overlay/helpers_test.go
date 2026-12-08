package overlay_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/assemble"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/overlay"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/vol"
)

// Both installers get the same folders, the same staged files and the same plan, and what they leave is compared:
// golden-overlays.py through proof/reference.py, and this package.

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func sum(data string) string {
	h := sha256.Sum256([]byte(data))
	return hex.EncodeToString(h[:])
}

type obj = map[string]any

// world is one set of folders an installer works on.
type world struct {
	t     *testing.T
	dir   string
	steps []obj
	roots map[string]string
	files string // the staged files
	plan  string // a plan file that is there already; "": made from steps
}

func newWorld(t *testing.T, dir string, volumes ...string) *world {
	t.Helper()
	w := &world{t: t, dir: dir, roots: map[string]string{}, files: filepath.Join(dir, "files")}
	for _, v := range volumes {
		w.roots[v] = filepath.Join(dir, "mnt", v)
		must(t, os.MkdirAll(w.roots[v], 0o755))
	}
	must(t, os.MkdirAll(w.files, 0o755))
	t.Cleanup(func() { unlockAll(dir) })
	return w
}

// unlockAll takes off the user flags a test set, so that its folder can be removed.
func unlockAll(dir string) {
	filepath.WalkDir(dir, func(p string, _ os.DirEntry, err error) error {
		var st unix.Stat_t
		if err == nil && unix.Lstat(p, &st) == nil && st.Mode&unix.S_IFMT != unix.S_IFLNK && st.Flags&^vol.UFCompressed != 0 {
			unix.Chflags(p, int(st.Flags&vol.UFCompressed))
		}
		return nil
	})
}

// put writes DATA to REL of the volume (or "files") with MODE.
func (w *world) put(volume, rel, data string, mode os.FileMode) string {
	w.t.Helper()
	p := filepath.Join(w.at(volume), rel)
	must(w.t, os.MkdirAll(filepath.Dir(p), 0o755))
	must(w.t, os.WriteFile(p, []byte(data), mode))
	must(w.t, os.Chmod(p, mode))
	return p
}

func (w *world) at(volume string) string {
	if volume == "files" {
		return w.files
	}
	return w.roots[volume]
}

func (w *world) mkdir(volume, rel string, mode os.FileMode) string {
	w.t.Helper()
	p := filepath.Join(w.at(volume), rel)
	must(w.t, os.MkdirAll(p, 0o755))
	must(w.t, os.Chmod(p, mode))
	return p
}

// stage puts DATA in the staged files and returns a plan entry for it on VOLUME.
func (w *world) stage(volume, rel, data string, more obj) obj {
	w.put("files", rel, data, 0o644)
	f := obj{"path": rel, "volume": volume, "sha256": sum(data), "flags": []any{}, "mode": "0644", "owner": "root:wheel", "pack": "base"}
	for k, v := range more {
		f[k] = v
	}
	return f
}

func (w *world) planFile() string {
	w.t.Helper()
	if w.plan != "" {
		return w.plan
	}
	data, err := json.Marshal(obj{"format": 1, "steps": w.steps})
	must(w.t, err)
	p := filepath.Join(w.dir, "overlay-plan.json")
	must(w.t, os.WriteFile(p, data, 0o644))
	return p
}

// outcome is what an installer did with a world.
type outcome struct {
	refused string            // why it stopped; "" when it did not
	records map[string]string // recipe: its record file
	calls   []string          // the owner and flag calls of a run told that it is root
}

// calls of one path, in their order: the two installers make the same calls for a path, and not all in the same order
// between paths (a new file gets its owner before it gets its name here, after in Python).
func byPath(calls []string) map[string][]string {
	out := map[string][]string{}
	for _, c := range calls {
		op, rest, _ := strings.Cut(c, " ")
		place, numbers, _ := strings.Cut(rest, "\t")
		out[op+" "+place] = append(out[op+" "+place], numbers)
	}
	return out
}

func (w *world) readRecords() map[string]string {
	out := map[string]string{}
	found, _ := filepath.Glob(filepath.Join(w.dir, "records", "*.json"))
	for _, f := range found {
		data, err := os.ReadFile(f)
		must(w.t, err)
		out[strings.TrimSuffix(filepath.Base(f), ".json")] = string(data)
	}
	return out
}

func top(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs("../../../../..")
	must(t, err)
	if _, err := os.Stat(filepath.Join(dir, "pipeline/stages/golden-overlays.py")); err != nil {
		t.Fatalf("this is not hao's tree: %v", err)
	}
	return dir
}

func python(t *testing.T) string {
	t.Helper()
	name := os.Getenv("HAO_OVERLAY_PYTHON")
	if name == "" {
		name = "python3.14"
	}
	p, err := exec.LookPath(name)
	if err != nil {
		t.Skip("no " + name + " on this Mac: golden-overlays.py cannot be asked")
	}
	return p
}

// python runs golden-overlays.py on the world.
func (w *world) python(recipes []string, fake bool, overlays string) outcome {
	w.t.Helper()
	interpreter := python(w.t)
	c := obj{"top": top(w.t), "plan": w.planFile(), "files": w.files, "roots": w.roots,
		"records": filepath.Join(w.dir, "records"), "recipes": recipes, "fake": fake, "calls": filepath.Join(w.dir, "calls.json")}
	if overlays != "" {
		c["overlays"] = overlays
	}
	data, _ := json.Marshal(c)
	must(w.t, os.WriteFile(filepath.Join(w.dir, "case.json"), data, 0o644))
	cmd := exec.Command(interpreter, "-I", "-B", "proof/reference.py", filepath.Join(w.dir, "case.json"))
	said, err := cmd.CombinedOutput()
	out := outcome{records: w.readRecords()}
	if err != nil {
		refused, _ := filepath.Glob(filepath.Join(w.dir, "records", "*.refused"))
		if len(refused) != 1 {
			w.t.Fatalf("golden-overlays.py: %v\n%s", err, said)
		}
		why, _ := os.ReadFile(refused[0])
		out.refused = strings.TrimSpace(string(why))
	}
	var calls [][]any
	if data, err := os.ReadFile(filepath.Join(w.dir, "calls.json")); err == nil {
		must(w.t, json.Unmarshal(data, &calls))
	}
	for _, c := range calls {
		numbers := make([]string, len(c)-3)
		for i, n := range c[3:] {
			numbers[i] = fmt.Sprint(n)
		}
		// Python gives a new link its owner under the name it is made with, as this package does: the call is the link's
		place := newLink.ReplaceAllString(fmt.Sprint(c[2]), "$1$2")
		out.calls = append(out.calls, fmt.Sprintf("%v %v:%s\t%s", c[0], c[1], place, strings.Join(numbers, " ")))
	}
	return out
}

var newLink = regexp.MustCompile(`^(.*/)?\.hao-link-(.*)\.[0-9a-f]{12}$`)

// recorder is told what only root can do, and does not do it.
type recorder struct {
	mu    sync.Mutex
	calls []string
}

func (r *recorder) Chown(at overlay.Place, _ vol.Node, uid, gid int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, fmt.Sprintf("chown %s:%s\t%d %d", at.Volume, at.Path, uid, gid))
	return nil
}

func (r *recorder) Chflags(at overlay.Place, _ vol.Node, flags uint32) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, fmt.Sprintf("chflags %s:%s\t%d", at.Volume, at.Path, flags))
	return nil
}

// installer opens the world for this package.
func (w *world) installer(fake bool) (*overlay.Installer, *recorder, func()) {
	w.t.Helper()
	plan, err := overlay.ReadPlan(w.planFile())
	in := &overlay.Installer{Plan: plan, Volumes: map[string]*overlay.Volume{}}
	var opened []*os.Root
	enter := func(dir string) *overlay.Volume {
		root, err := os.OpenRoot(dir)
		must(w.t, err)
		opened = append(opened, root)
		return &overlay.Volume{Root: root, Path: dir}
	}
	for key, dir := range w.roots {
		in.Volumes[key] = enter(dir)
	}
	in.Files = enter(w.files)
	rec := &recorder{}
	if fake {
		in.Attr = &overlay.Attributes{Privileged: true, Set: rec}
	}
	if err != nil { // a refused plan: Install says so
		in.Plan = nil
	}
	return in, rec, func() {
		for _, r := range opened {
			r.Close()
		}
	}
}

// golang runs this package on the world, each recipe as a step of a job, and writes the records.
func (w *world) golang(recipes []string, fake bool, prepare func(*overlay.Installer)) outcome {
	w.t.Helper()
	out := outcome{}
	if _, err := overlay.ReadPlan(w.planFile()); err != nil {
		var stop *work.Stop
		if !errors.As(err, &stop) {
			w.t.Fatalf("a failure that is no *work.Stop: %v", err)
		}
		out.refused = stop.Error() + " [" + stop.Left + "]"
		return out
	}
	in, rec, done := w.installer(fake)
	defer done()
	if prepare != nil {
		prepare(in)
	}
	if recipes == nil {
		for _, s := range in.Plan.Steps {
			if s.Mode == "overlay" {
				recipes = append(recipes, s.Name)
			}
		}
	}
	must(w.t, os.MkdirAll(filepath.Join(w.dir, "records"), 0o755))
	plan := work.Plan{Layers: []work.Layer{{ID: "l"}}}
	for _, name := range recipes {
		plan.Steps = append(plan.Steps, work.Step{ID: work.StepID(name), Layer: "l", Name: name})
	}
	job := work.Begin(context.Background(), plan, func(run *work.Run) error {
		for _, name := range recipes {
			err := run.Step(work.StepID(name), func(ctx context.Context, rep *work.Report) error {
				record, err := in.Install(ctx, rep, name)
				if err != nil {
					return err
				}
				return os.WriteFile(filepath.Join(w.dir, "records", name+".json"), record.JSON(), 0o644)
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
	go func() {
		for range job.Events() {
		}
	}()
	if err := job.Wait(); err != nil {
		var stop *work.Stop
		if !errors.As(err, &stop) {
			w.t.Fatalf("a failure that is no *work.Stop: %v", err)
		}
		out.refused = stop.Error() + " [" + stop.Left + "]"
	}
	out.records, out.calls = w.readRecords(), rec.calls
	return out
}

// list is a folder as cmd/hao-volumes lists it.
func list(t *testing.T, dir string) []assemble.Entry {
	t.Helper()
	var b bytes.Buffer
	must(t, assemble.ListVolume(context.Background(), dir, &b, nil))
	entries, err := assemble.ReadList(&b)
	must(t, err)
	return entries
}

// stamp is a plan's mtime as cmd/hao-volumes prints one.
func stamp(v any) string {
	switch n := v.(type) {
	case int:
		return fmt.Sprintf("%d.%09d", n, 0)
	case float64:
		sec := math.Floor(n)
		return fmt.Sprintf("%d.%09d", int64(sec), int64(math.Floor((n-sec)*1e9)))
	case json.Number:
		f, _ := n.Float64()
		return stamp(f)
	}
	return fmt.Sprint(v)
}

// dated are the paths the plan gives a date, by volume, each with the dates its steps give it. A path has one of them
// when the step that dates it was the last to touch it: a folder a later recipe writes into has the time of that write,
// with either installer.
func dated(steps []obj) map[string]map[string][]string {
	out := map[string]map[string][]string{}
	add := func(volume any, path string, meta obj) {
		v, _ := volume.(string)
		if t, ok := meta["mtime"]; ok && v != "" && v != "esp" {
			if out[v] == nil {
				out[v] = map[string][]string{}
			}
			out[v][path] = append(out[v][path], stamp(t))
		}
	}
	for _, s := range steps {
		for _, f := range rows(s["files"]) {
			add(f["volume"], f["path"].(string), f)
		}
		for _, l := range rows(s["links"]) {
			add(l["volume"], l["path"].(string), l)
		}
		if dirs, ok := s["dirs"].(obj); ok {
			for d, m := range dirs {
				add(m.(obj)["volume"], d, m.(obj))
			}
		}
	}
	return out
}

func rows(v any) []obj {
	var out []obj
	switch l := v.(type) {
	case []obj:
		return l
	case []any:
		for _, x := range l {
			out = append(out, x.(obj))
		}
	}
	return out
}

// sameTrees compares each volume of two worlds entry by entry: everything an ordinary account can set, and the dates
// the plan gives: a path has a date of the plan in both worlds, the same one, or in neither. It returns how many entries
// were compared and how many of them have the plan's date.
func sameTrees(t *testing.T, a, b *world, steps []obj) (entries, onDate int) {
	t.Helper()
	dates := dated(steps)
	for volume := range a.roots {
		x, y := list(t, a.roots[volume]), list(t, b.roots[volume])
		entries += len(x)
		differences := assemble.Compare{}.Differences(x, y)
		for i, d := range differences {
			if i < 20 {
				t.Errorf("%s: %s", volume, d)
			}
		}
		if len(differences) > 0 {
			t.Errorf("%s: %d paths differ between golden-overlays.py's folder and this package's", volume, len(differences))
		}
		theirs := map[string]assemble.Entry{}
		for _, e := range y {
			theirs[e.Path] = e
		}
		for _, e := range x {
			if planned, ok := dates[volume][e.Path]; ok {
				other := theirs[e.Path].Mtime
				switch here, there := slices.Contains(planned, e.Mtime), slices.Contains(planned, other); {
				case here != there || (here && e.Mtime != other):
					t.Errorf("%s: %s is dated %s by golden-overlays.py and %s here; the plan dates it %v", volume, e.Path, e.Mtime, other, planned)
				case here:
					onDate++
				}
			}
			if strings.Contains(filepath.Base(e.Path), ".hao-") {
				t.Errorf("%s: %s was left behind", volume, e.Path)
			}
		}
	}
	return entries, onDate
}

// sameCalls compares the owner and flag calls of two runs that were told they are root, path by path.
func sameCalls(t *testing.T, python, golang []string) {
	t.Helper()
	p, g := byPath(python), byPath(golang)
	var keys []string
	for k := range p {
		keys = append(keys, k)
	}
	for k := range g {
		if _, ok := p[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	bad := 0
	for _, k := range keys {
		if !slices.Equal(p[k], g[k]) {
			if bad++; bad <= 20 {
				t.Errorf("%s: golden-overlays.py calls %q, this package %q", k, p[k], g[k])
			}
		}
	}
	if bad > 0 {
		t.Errorf("%d paths get other owner or flag calls", bad)
	}
}

func sameRecords(t *testing.T, python, golang map[string]string) {
	t.Helper()
	if len(python) != len(golang) {
		t.Errorf("golden-overlays.py wrote %d records, this package %d", len(python), len(golang))
	}
	for name, want := range python {
		if got := golang[name]; got != want {
			t.Errorf("the record of %s differs\n--- python\n%.2000s\n--- go\n%.2000s", name, want, got)
		}
	}
}
