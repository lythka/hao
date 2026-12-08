package cacherebuild

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/worker"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/worker/conformance"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/worker/workertest"
)

// python is the interpreter the layer's tests run it with, and top the checkout. Without python3.14 they are skipped.
func python(t *testing.T) (path, top string) {
	t.Helper()
	found, err := exec.LookPath("python3.14")
	if err != nil {
		t.Skip("no python3.14")
	}
	if found, err = filepath.EvalSymlinks(found); err != nil {
		t.Fatal(err)
	}
	if top, err = workertest.Top(); err != nil {
		t.Fatal(err)
	}
	return found, top
}

// fixture makes the stand-in builder of the layer's own tests in a new folder and returns the request for it.
func fixture(t *testing.T, py, top string) (Request, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "fixture")
	out, err := exec.Command(py, "-I", "-B", filepath.Join(top, "src/worker/cache-rebuild/tests/fixture.py"), dir).Output()
	var r Request
	if err == nil {
		err = json.Unmarshal(out, &r)
	}
	if err != nil {
		t.Fatalf("the fixture: %v", err)
	}
	return r, dir
}

func TestEveryPhaseOfTheRebuildHasItsWords(t *testing.T) {
	py, top := python(t)
	out, err := exec.Command(py, "-I", "-B", "-c", `import json, runpy, sys
print(json.dumps(runpy.run_path(sys.argv[1], run_name="layer")["plan"](True)))`, filepath.Join(top, "src/worker/cache-rebuild/cache-rebuild")).Output()
	var plan []struct{ ID, Unit string }
	if err == nil {
		err = json.Unmarshal(out, &plan)
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(plan) != len(Phases) {
		t.Fatalf("the layer plans %d phases, the app has words for %d", len(plan), len(Phases))
	}
	seen := map[string]bool{}
	for i, p := range Phases {
		if plan[i].ID != p.ID || plan[i].Unit != p.Unit {
			t.Errorf("phase %d: the layer plans %+v, the app has %+v", i+1, plan[i], p)
		}
		// What a person reads: a few plain words in the voice of the app's other steps ("downloading", "reading back"),
		// and none of the rebuild's own terms.
		first := []rune(p.Doing)[0]
		if !unicode.IsLower(first) || strings.HasSuffix(p.Doing, ".") || len(p.Doing) > 48 || seen[p.Doing] || !strings.Contains(strings.Fields(p.Doing)[0], "ing") {
			t.Errorf("%s: %q", p.ID, p.Doing)
		}
		seen[p.Doing] = true
		for _, term := range []string{"emit", "bootstrap", "patch", "serializ", "sidecar", "producer", "toolchain", "metadata", "finaliz", "conformance",
			"audit", "views", "loader", "family", "Apple", "macOS", "dyld", "objc"} {
			if strings.Contains(strings.ToLower(p.Doing), strings.ToLower(term)) {
				t.Errorf("%s: %q has the term %q", p.ID, p.Doing, term)
			}
		}
	}
}

func TestTheLayerKeepsTheContract(t *testing.T) {
	py, top := python(t)
	r, _ := fixture(t, py, top)
	text, _ := json.Marshal(r)
	var request map[string]any
	json.Unmarshal(text, &request)
	s := conformance.Subject{Path: py, Args: []string{"-I", "-B", filepath.Join(top, "src/worker/cache-rebuild/cache-rebuild")}, Request: request}
	for _, f := range conformance.Check(context.Background(), s, t.TempDir()) {
		t.Error(f)
	}
}

func TestARebuildThroughTheAppWithTheStandInBuilder(t *testing.T) {
	py, top := python(t)
	r, dir := fixture(t, py, top)
	run := func(want map[string]string) (*worker.Result, *workertest.Ran, error) {
		w := Layer(py, workertest.SHA256(py), top, want)
		out := t.TempDir()
		var res *worker.Result
		ran, err := workertest.Step(context.Background(), func(ctx context.Context, rep *work.Report) (err error) {
			res, err = w.Run(ctx, rep, r, out)
			return err
		})
		return res, ran, err
	}
	res, ran, err := run(nil)
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(ran.Log, "\n"))
	}
	// The step showed every phase in the app's words, in order, and then the app's own reading back.
	var shown []string
	for _, e := range ran.Events {
		if p, ok := e.(work.Progress); ok && !slices.Contains(shown, p.Phase) {
			shown = append(shown, p.Phase)
		}
	}
	var want []string
	for _, p := range Phases[1:] { // no inventory was given, so the views were not checked first
		want = append(want, p.Doing)
	}
	if want = append(want, "reading back"); !slices.Equal(shown, want) {
		t.Errorf("shown\n%q\nwant\n%q", shown, want)
	}
	if log := strings.Join(ran.Log, "\n"); !strings.Contains(log, "program-finalize") || !strings.Contains(log, "Rebuilding the shared cache") {
		t.Errorf("the builder's lines are not in the log:\n%s", log)
	}
	// The release's checksums decide: the same family is taken, another one is refused in the app's words.
	pinned := map[string]string{}
	for _, f := range res.Files {
		if name := strings.TrimPrefix(f.Path, "family/"); strings.HasPrefix(name, "dyld_shared_cache_x86_64") {
			pinned[name] = f.SHA256
		}
	}
	if len(pinned) != 3 {
		t.Fatalf("%+v", res.Files)
	}
	if _, _, err := run(pinned); err != nil {
		t.Fatalf("the same family is refused: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "system/System/version"), []byte("another system\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err = run(pinned)
	var stop *work.Stop
	if !errors.As(err, &stop) || stop.What != "the rebuilt library cache is not the one this release expects" || stop.Why != "the file dyld_shared_cache_x86_64 differs" {
		t.Errorf("%#v", err)
	}
}

func TestTheRebuildsStopsInTheAppsWords(t *testing.T) {
	for code, facts := range map[string]map[string]string{
		"views-differ":   {"problems": "the views differ from the source inventory (1): differs /usr/lib/hao/libhao.dylib"},
		"refused":        {"what": "Swift catalog belongs to another source cache", "why": ""},
		"rebuild-failed": {"line": "disk: 12 GB free", "log": "/work/build.log"},
		"result-differs": {"file": "family/dyld_shared_cache_x86_64.07"},
	} {
		s := Stops[code](facts)
		if s.What == "" || s.Why == "" || s.Left == "" || len(s.Do) == 0 || strings.HasSuffix(s.Why, ": ") {
			t.Errorf("%s: %+v", code, s)
		}
	}
	if s := Stops["views-differ"](map[string]string{"problems": "the views differ from the source inventory (1): differs /usr/lib/hao/libhao.dylib"}); s.Why != "differs /usr/lib/hao/libhao.dylib" {
		t.Errorf("%q", s.Why)
	}
}
