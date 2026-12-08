package recipe

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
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
			plan, err := tree.Plan(context.Background(), setfile, tree.TargetPath(c.Target), c.build(), PlanOptions{})
			if err != nil {
				t.Fatal(err)
			}
			var want struct {
				Plan   [][]any `json:"plan"`
				Record struct {
					Ran     map[string]string            `json:"ran"`
					Skipped map[string]map[string]string `json:"skipped"`
				} `json:"record"`
				Said []string `json:"said"`
			}
			b, err := os.ReadFile(ref + ".meta/plan.json")
			if err == nil {
				err = json.Unmarshal(b, &want)
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(want.Plan) != len(plan.Steps) {
				t.Fatalf("%d recipes, Python plans %d", len(plan.Steps), len(want.Plan))
			}
			for i, s := range plan.Steps {
				var inputs []string
				for _, x := range want.Plan[i][2].([]any) {
					inputs = append(inputs, x.(string))
				}
				if s.Stage != want.Plan[i][0] || s.Name != want.Plan[i][1] || !reflect.DeepEqual(append([]string{}, s.Inputs...), append([]string{}, inputs...)) {
					t.Errorf("step %d: %v, Python has %v", i, s, want.Plan[i])
				}
			}
			skipped := map[string]map[string]string{}
			for n, s := range plan.Skipped {
				skipped[n] = map[string]string{"group": s.Group, "reason": s.Reason}
			}
			if !reflect.DeepEqual(plan.Ran, want.Record.Ran) || !reflect.DeepEqual(skipped, want.Record.Skipped) {
				t.Errorf("optional recipes: ran %v skipped %v, Python has %v %v", plan.Ran, skipped, want.Record.Ran, want.Record.Skipped)
			}
			if !reflect.DeepEqual(append([]string{}, plan.Said...), append([]string{}, want.Said...)) {
				t.Errorf("said %q, Python says %q", plan.Said, want.Said)
			}
			t.Logf("%d recipes planned as Python plans them", len(plan.Steps))
		})
	}
}
