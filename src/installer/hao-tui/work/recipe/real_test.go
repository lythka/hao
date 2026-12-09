package recipe

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// The real proof: the Python engine and this one on the same inputs, compared. HAO_RECIPE_TOP is a hao tree whose rows
// are in its store; HAO_RECIPE_WORK a folder for what both make; HAO_RECIPE_SYSTEM the macOS 27 System (the row
// golden_gate_userspace's filesystem.dmg) and HAO_RECIPE_BASE the Tahoe BaseSystem's "macOS Base System" volume, both
// mounted read-only by the caller (proof/compare.sh mounts clones); HAO_RECIPE_KDK the Kernel Debug Kit's
// System/Library/Extensions expanded as tools/hao/src/recovery.py expands it. HAO_RECIPE_CASES names the cases to run.
type realCase struct {
	Name     string            `json:"-"`
	Top      string            `json:"top"`
	Set      string            `json:"set,omitempty"`
	Recovery bool              `json:"recovery,omitempty"`
	Target   string            `json:"target"`
	Donor    string            `json:"donor"`
	Golden   string            `json:"golden,omitempty"`
	Out      string            `json:"out"`
	System   string            `json:"system,omitempty"`
	BaseRoot string            `json:"base_root,omitempty"`
	Builds   string            `json:"builds"`
	Expanded map[string]string `json:"expanded,omitempty"`
	Store    string            `json:"store,omitempty"`
}

func realCases(t *testing.T) (work string, cases []realCase) {
	t.Helper()
	top := os.Getenv("HAO_RECIPE_TOP")
	if top == "" {
		t.Skip("HAO_RECIPE_TOP is not set")
	}
	work = os.Getenv("HAO_RECIPE_WORK")
	system, base, kdk := os.Getenv("HAO_RECIPE_SYSTEM"), os.Getenv("HAO_RECIPE_BASE"), os.Getenv("HAO_RECIPE_KDK")
	if work == "" || system == "" || base == "" || kdk == "" {
		t.Fatal("HAO_RECIPE_WORK, HAO_RECIPE_SYSTEM, HAO_RECIPE_BASE and HAO_RECIPE_KDK must be set with HAO_RECIPE_TOP")
	}
	image := func(name, set, target string) realCase {
		return realCase{Name: name, Top: top, Set: set, Target: target, Donor: "25G342", Golden: "26B131", System: system,
			Builds: filepath.Join(work, "builds")}
	}
	recovery := func(name, target string) realCase {
		return realCase{Name: name, Top: top, Recovery: true, Target: target, Donor: "25G342", BaseRoot: base,
			Builds: filepath.Join(work, "builds"), Expanded: map[string]string{"kdk": kdk}}
	}
	all := []realCase{
		image("beta-v0.0.1", "beta-v0.0.1", "mbp92"),
		image("golden-gate-26B131", "golden-gate-26B131", "mbp92"),
		image("generic", "generic", "generic"),
		recovery("recovery-mbp92", "mbp92"),
		recovery("recovery-generic", "generic"),
	}
	want := os.Getenv("HAO_RECIPE_CASES")
	for _, c := range all {
		if want == "" || filepath.SplitList(want) != nil && contains(filepath.SplitList(want), c.Name) {
			cases = append(cases, c)
		}
	}
	return work, cases
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// python runs the Python engine on C into DIR/python (kept when it is there already and HAO_RECIPE_KEEP is set).
func (c realCase) python(t *testing.T, dir string) string {
	t.Helper()
	c.Out = filepath.Join(dir, "python")
	if c.Store != "" || !c.Recovery {
		c.Store = filepath.Join(dir, "python.store")
	}
	if _, err := os.Stat(c.Out + ".meta"); err == nil && os.Getenv("HAO_RECIPE_KEEP") != "" {
		return c.Out
	}
	for _, p := range []string{c.Out, c.Out + ".meta", c.Store} {
		if p != "" {
			if err := os.RemoveAll(p); err != nil {
				t.Fatal(err)
			}
		}
	}
	b, _ := json.Marshal(c)
	file := filepath.Join(dir, "case.json")
	if err := os.WriteFile(file, b, 0o644); err != nil {
		t.Fatal(err)
	}
	python := os.Getenv("HAO_RECIPE_PYTHON")
	if python == "" {
		python = "python3.14"
	}
	if out, err := exec.Command(python, "-I", filepath.Join(c.Top, "src/installer/hao-tui/work/recipe/proof/reference.py"), file).CombinedOutput(); err != nil {
		t.Fatalf("the Python engine: %v\n%s", err, out)
	}
	return c.Out
}

// setfile is the set as the Python caller gives it, and the packs.
func (c realCase) setfile(t *testing.T, tree *Tree, dir string) (setfile string, packs []string) {
	t.Helper()
	if !c.Recovery {
		return tree.SetPath(c.Set), nil
	}
	packs, err := tree.RecoveryPacks(tree.TargetPath(c.Target))
	if err != nil {
		t.Fatal(err)
	}
	setfile = filepath.Join(dir, "recovery-set.txt")
	if err := tree.RecoverySet(packs, setfile); err != nil {
		t.Fatal(err)
	}
	return setfile, packs
}

func (c realCase) build() string {
	if c.Golden != "" {
		return c.Golden + "/" + c.Donor
	}
	return c.Donor
}

func TestRealPlan(t *testing.T) {
	work, cases := realCases(t)
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			dir := filepath.Join(work, "proof", c.Name)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			ref := c.python(t, dir)
			tree, err := Open(c.Top)
			if err != nil {
				t.Fatal(err)
			}
			setfile, _ := c.setfile(t, tree, dir)
			type pyPlan struct {
				Plan   [][]any `json:"plan"`
				Record struct {
					Ran     map[string]string            `json:"ran"`
					Skipped map[string]map[string]string `json:"skipped"`
				} `json:"record"`
				Said []string `json:"said"`
			}
			var want struct {
				pyPlan
				Rows *pyPlan `json:"rows"`
				Skip *pyPlan `json:"skip"`
			}
			b, err := os.ReadFile(ref + ".meta/plan.json")
			if err == nil {
				err = json.Unmarshal(b, &want)
			}
			if err != nil {
				t.Fatal(err)
			}
			same := func(what string, o PlanOptions, want *pyPlan) int {
				plan, err := tree.Plan(context.Background(), setfile, tree.TargetPath(c.Target), c.build(), o)
				if err != nil {
					t.Fatal(err)
				}
				if len(want.Plan) != len(plan.Steps) {
					t.Fatalf("%s: %d recipes, Python plans %d", what, len(plan.Steps), len(want.Plan))
				}
				for i, s := range plan.Steps {
					var inputs []string
					for _, x := range want.Plan[i][2].([]any) {
						inputs = append(inputs, x.(string))
					}
					if s.Stage != want.Plan[i][0] || s.Name != want.Plan[i][1] || !reflect.DeepEqual(append([]string{}, s.Inputs...), append([]string{}, inputs...)) {
						t.Errorf("%s: step %d: %v, Python has %v", what, i, s, want.Plan[i])
					}
				}
				skipped := map[string]map[string]string{}
				for n, s := range plan.Skipped {
					skipped[n] = map[string]string{"group": s.Group, "reason": s.Reason}
				}
				if !reflect.DeepEqual(plan.Ran, want.Record.Ran) || !reflect.DeepEqual(skipped, want.Record.Skipped) {
					t.Errorf("%s: optional recipes: ran %v skipped %v, Python has %v %v", what, plan.Ran, skipped, want.Record.Ran, want.Record.Skipped)
				}
				if !reflect.DeepEqual(append([]string{}, plan.Said...), append([]string{}, want.Said...)) {
					t.Errorf("%s: said %q, Python says %q", what, plan.Said, want.Said)
				}
				return len(plan.Steps)
			}
			n := same("without rows", PlanOptions{}, &want.pyPlan)
			if want.Rows != nil {
				locks := []string{filepath.Join(c.Top, "pipeline/inputs/golden", c.Golden), filepath.Join(c.Top, "pipeline/inputs", c.Donor), filepath.Join(c.Top, "pipeline/inputs/common")}
				packs, err := tree.DetectPacks(tree.TargetPath(c.Target))
				if err != nil {
					t.Fatal(err)
				}
				m := same("with rows and packs", PlanOptions{Locks: locks, Packs: packs}, want.Rows)
				k := same("with a group left out", PlanOptions{Locks: locks, Packs: packs, Skip: []string{"caches", "none"}}, want.Skip)
				t.Logf("with the rows and the detected packs %d recipes, with the caches left out %d: as Python plans them", m, k)
			}
			t.Logf("%d recipes planned as Python plans them", n)
		})
	}
}

// listing is every entry under ROOT: its type, mode, link target and sha256.
func listing(t *testing.T, root string, skip ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == root {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		for _, s := range skip {
			if rel == s {
				return filepath.SkipDir
			}
		}
		st, err := os.Lstat(p)
		if err != nil {
			return err
		}
		switch {
		case st.Mode()&fs.ModeSymlink != 0:
			target, _ := os.Readlink(p)
			out[rel] = fmt.Sprintf("link %04o -> %s", modeBits(st.Mode()), target)
		case st.IsDir():
			out[rel] = fmt.Sprintf("dir %04o", modeBits(st.Mode()))
		default:
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(b)
			out[rel] = fmt.Sprintf("file %04o %s", modeBits(st.Mode()), hex.EncodeToString(sum[:]))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestRealOverlays makes the overlays of every case with both engines and compares the two folders entry by entry.
func TestRealOverlays(t *testing.T) {
	workDir, cases := realCases(t)
	python := os.Getenv("HAO_RECIPE_PYTHON")
	if python == "" {
		python = "python3.14"
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			dir := filepath.Join(workDir, "proof", c.Name)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			ref := c.python(t, dir)
			tree, err := Open(c.Top)
			if err != nil {
				t.Fatal(err)
			}
			setfile, packs := c.setfile(t, tree, dir)
			if !c.Recovery { // as golden-run chooses them: the packs of the recipes the build runs
				locks := []string{filepath.Join(c.Top, "pipeline/inputs/golden", c.Golden), filepath.Join(c.Top, "pipeline/inputs", c.Donor), filepath.Join(c.Top, "pipeline/inputs/common")}
				detected, err := tree.DetectPacks(tree.TargetPath(c.Target))
				if err != nil {
					t.Fatal(err)
				}
				plan, err := tree.Plan(context.Background(), setfile, tree.TargetPath(c.Target), c.build(), PlanOptions{Locks: locks, Packs: detected})
				if err != nil {
					t.Fatal(err)
				}
				if packs, err = tree.PlanPacks(plan); err != nil {
					t.Fatal(err)
				}
			}
			out := filepath.Join(dir, "go")
			for _, p := range []string{out} {
				if err := os.RemoveAll(p); err != nil {
					t.Fatal(err)
				}
			}
			edits := &countedEdits{}
			builds := map[string]string{}
			made, _ := os.ReadDir(c.Builds)
			for _, d := range made {
				builds[d.Name()] = filepath.Join(c.Builds, d.Name(), "build")
			}
			conf := Config{Tree: tree, Set: setfile, Target: tree.TargetPath(c.Target), Donor: c.Donor, Golden: c.Golden, Out: out,
				System: c.System, BaseRoot: c.BaseRoot, Packs: packs, Builds: builds, Expanded: c.Expanded, Edits: edits}
			var res *Result
			id := work.StepID("overlays")
			plan := work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: id, Layer: "l", Name: "Overlays"}}}
			var counted int64
			j := work.Begin(context.Background(), plan, func(r *work.Run) error {
				return r.Step(id, func(ctx context.Context, rep *work.Report) (err error) {
					res, err = Make(ctx, rep, conf)
					return err
				})
			})
			for batch := range j.Events() {
				for _, e := range batch {
					if p, ok := e.(work.Progress); ok {
						counted = max(counted, p.Done)
					}
				}
			}
			if err := j.Wait(); err != nil {
				t.Fatal(err)
			}
			// the ledger and what ledger.py refuses in it
			wantLedger, err := os.ReadFile(ref + ".meta/ledger.json")
			if err != nil {
				t.Fatal(err)
			}
			gotLedger := append(pyjson.Dumps(res.Ledger.JSON(), 1, true), '\n')
			if !bytes.Equal(gotLedger, wantLedger) {
				os.WriteFile(out+".ledger.json", gotLedger, 0o644)
				t.Errorf("the ledger differs from Python's: compare %s with %s", out+".ledger.json", ref+".meta/ledger.json")
			}
			problems, err := tree.Lint(res.Ledger)
			if err != nil {
				t.Fatal(err)
			}
			gotLint := append(pyjson.Dumps(problems, 1, false), '\n')
			if wantLint, _ := os.ReadFile(ref + ".meta/lint.json"); !bytes.Equal(gotLint, wantLint) {
				t.Errorf("lint differs from Python's:\n%s\nwant:\n%s", gotLint, wantLint)
			}
			// the install plan of a build from these overlays
			if wantPlan, err := os.ReadFile(ref + ".meta/overlay-plan.json"); err == nil {
				locks := []string{filepath.Join(c.Top, "pipeline/inputs/golden", c.Golden), filepath.Join(c.Top, "pipeline/inputs", c.Donor), filepath.Join(c.Top, "pipeline/inputs/common")}
				detected, err := tree.DetectPacks(conf.Target)
				if err != nil {
					t.Fatal(err)
				}
				plan, err := tree.Plan(context.Background(), setfile, conf.Target, c.build(), PlanOptions{Locks: locks, Packs: detected})
				if err != nil {
					t.Fatal(err)
				}
				var gotPlan []byte
				install, err := tree.InstallPlan(plan.Steps, res, out, InstallOptions{System: c.System})
				if err != nil {
					gotPlan = append(pyjson.Dumps(pyjson.New().Set("refused", why(err)), 1, false), '\n')
				} else {
					gotPlan = append(pyjson.Dumps(install, 1, false), '\n')
				}
				if !bytes.Equal(gotPlan, wantPlan) {
					os.WriteFile(out+".overlay-plan.json", gotPlan, 0o644)
					t.Errorf("the install plan differs from Python's: compare %s with %s", out+".overlay-plan.json", ref+".meta/overlay-plan.json")
				} else {
					t.Logf("the install plan (%d bytes) is Python's: %s", len(gotPlan), firstLine(install))
				}
			}
			// the two folders
			want, got := listing(t, ref, "store"), listing(t, out)
			names := map[string]bool{}
			for n := range want {
				names[n] = true
			}
			for n := range got {
				names[n] = true
			}
			var differ []string
			manifests, files := 0, 0
			for n := range names {
				if strings.HasSuffix(n, "/manifest.json") {
					manifests++
				}
				if strings.HasPrefix(want[n], "file") {
					files++
				}
				if want[n] != got[n] {
					differ = append(differ, fmt.Sprintf("%s: Python %q, Go %q", n, want[n], got[n]))
				}
			}
			sort.Strings(differ)
			for i, d := range differ {
				if i < 40 {
					t.Error(d)
				}
			}
			// a Recovery's overlays with the EFI partition's files set apart, as recovery.py leaves them
			if wantSplit, err := os.ReadFile(ref + ".meta/split.json"); err == nil {
				copyTo := out + ".split"
				os.RemoveAll(copyTo)
				if b, err := exec.Command("/bin/cp", "-Rc", out, copyTo).CombinedOutput(); err != nil {
					t.Fatalf("%v: %s", err, b)
				}
				split, err := tree.SplitEFI(copyTo)
				if err != nil {
					t.Fatal(err)
				}
				var esp any
				if split.ESP != "" {
					esp = filepath.Base(split.ESP)
				}
				folders := []any{}
				for _, f := range split.Overlays {
					folders = append(folders, filepath.Base(f))
				}
				gotSplit := append(pyjson.Dumps(pyjson.New().Set("overlays", folders).Set("esp", esp).Set("order", append([]string{}, split.Kexts...)), 1, false), '\n')
				a, b := listing(t, ref+".meta/split"), listing(t, copyTo)
				if !bytes.Equal(gotSplit, wantSplit) || !reflect.DeepEqual(a, b) {
					t.Errorf("the split of the EFI files differs from recovery.py's:\n%s\nwant:\n%s\n(%d and %d entries)", gotSplit, wantSplit, len(b), len(a))
				} else {
					t.Logf("split as recovery.py splits it: %d entries, EFI overlay %v, %d kexts in order", len(b), esp, len(split.Kexts))
				}
			}
			if left, _ := filepath.Glob(filepath.Join(out, ".stage-*")); len(left) > 0 {
				t.Errorf("row copies were left: %v", left)
			}
			t.Logf("%d recipes, %d declared paths (%v), %d entries compared (%d files, %d manifest.json), %d differ; %d paths with %d edit specs were edited in Go; %d bytes counted",
				len(res.Ledger.recipes()), len(res.Report), res.Counts, len(names), files, manifests, len(differ), len(edits.changes), edits.specs, counted)
		})
	}
}

func firstLine(plan *pyjson.Object) string {
	b := pyjson.Dumps(get(plan, "counts"), -1, false)
	if len(b) == 4 {
		return "refused, as Python refuses it"
	}
	return string(b)
}

// countedEdits is SpecEdits with a count of what went through it.
type countedEdits struct {
	mu      sync.Mutex
	changes []string
	specs   int
}

func (e *countedEdits) Apply(ctx context.Context, c Change, w io.Writer) error {
	e.mu.Lock()
	e.changes = append(e.changes, c.Path)
	e.specs += len(c.Specs)
	e.mu.Unlock()
	return SpecEdits{}.Apply(ctx, c, w)
}
