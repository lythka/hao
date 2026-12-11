package recipe

import (
	"reflect"
	"strings"
	"testing"
)

// stepped gives the recipe NAME a target step; WHOLE: the step installs every file itself.
func (f *fixture) stepped(name string, whole bool, files []any, specs map[string]any, more map[string]any) {
	f.write("patches/"+name+"/src/kc-hook.sh", "exit 0\n")
	m := base(map[string]any{"target_step": map[string]any{"script": "src/kc-hook.sh", "why": "x", "reads": []any{}, "writes": []any{}}})
	if whole {
		m["target_step"].(map[string]any)["whole"] = true
	}
	for k, v := range more {
		m[k] = v
	}
	f.files(name, files, specs, m)
}

func (f *fixture) installPlan(c Config, o InstallOptions, set ...string) (map[string]map[string]any, map[string]any, error) {
	f.t.Helper()
	m := f.make(c, set...)
	plan, err := f.tree.Plan(f.t.Context(), f.path("set.txt"), f.path("release/targets/m.json"), "25G342", PlanOptions{})
	if err != nil {
		f.t.Fatal(err)
	}
	got, err := f.tree.InstallPlan(plan.Steps, m.Result, m.out, o)
	if err != nil {
		return nil, nil, err
	}
	text, _ := encodeLine(got)
	var all map[string]any
	if err := jsonUnmarshal(text, &all); err != nil {
		f.t.Fatal(err)
	}
	steps := map[string]map[string]any{}
	for _, s := range all["steps"].([]any) {
		steps[s.(map[string]any)["name"].(string)] = s.(map[string]any)
	}
	return steps, all, nil
}

func paths(step map[string]any, key string) (out []string) {
	for _, x := range step[key].([]any) {
		out = append(out, x.(map[string]any)["path"].(string)+" on "+x.(map[string]any)["volume"].(string))
	}
	return out
}

func TestInstallPlanFollowsWhatWasMade(t *testing.T) {
	f := editFixture(t)
	f.row("one", "one", "")
	f.write("system/usr/share/firmlinks", "/Library\tLibrary\n/private/var\tprivate/var\n")
	kc := map[string]any{"format": 1, "path": "System/kc", "origin": map[string]any{"kind": "apple"},
		"edits": []any{map[string]any{"id": "l", "kind": "op", "op": "kc.link", "args": map[string]any{}, "reason": "x"}}}
	file := func(path string) map[string]any { return map[string]any{"path": path, "origin": rowOrigin("one")} }
	f.stepped("kernel", true, []any{map[string]any{"path": "System/kc", "edits": "edits/kc.json"}}, map[string]any{"kc.json": kc}, nil)
	f.stepped("userspace", true, nil, nil, nil)
	f.files("fix", []any{file("usr/lib/a"), map[string]any{"path": metal, "edits": "edits/m.json"}}, metalSpec,
		base(map[string]any{"preconditions": []any{map[string]any{"path": "usr/lib/old", "present": false, "why": "an older fix"}}}))
	f.stepped("later", true, []any{file("usr/lib/b"), map[string]any{"path": "usr/lib/gone", "origin": rowOrigin("nosuchrow")}}, nil, nil)
	f.stepped("identities", false, []any{file("usr/lib/c"), map[string]any{"path": "usr/lib/list", "origin": map[string]any{"kind": "hao"}, "after": []string{"overlays"}}}, nil, nil)
	f.files("drivers", []any{map[string]any{"path": metalFramework, "tree": true, "layer": "hardware", "origin": map[string]any{"kind": "oclp"}}}, nil, base(nil))
	f.files("caches", []any{file("Library/Caches/x"), file("EFI/OC/x")}, nil, base(map[string]any{"stage": "post"}))
	set := []string{"kernel", "userspace", "drivers", "fix", "later", "identities", "caches"}
	conf := Config{System: f.path("system"), Edits: &fakeEdits{}}
	steps, all, err := f.installPlan(conf, InstallOptions{System: f.path("system")}, set...)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][2]string{
		"kernel":     {"hook", "System/kc is deferred: System/kc is made on the target (kc.link)"},
		"userspace":  {"hook", "declares no files"},
		"drivers":    {"overlay", "its files come with a layer before the recipes"},
		"fix":        {"overlay", "every declared file made on the host (2)"},
		"later":      {"hook", "usr/lib/gone is unresolved: row nosuchrow is not resolved"},
		"identities": {"overlay", "every declared file made on the host (2)"},
		"caches":     {"overlay", "every declared file made on the host (2)"},
	} {
		if got := [2]string{steps[name]["mode"].(string), steps[name]["reason"].(string)}; got != want {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
	if got, want := paths(steps["caches"], "files"), []string{"EFI/OC/x on esp", "Library/Caches/x on data"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%v", got)
	}
	if got, want := paths(steps["fix"], "files"), []string{metal + " on system", "usr/lib/a on system"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%v", got)
	}
	// the file an overlay recipe edits is checked to be the one the edit started from
	first := steps["fix"]["files"].([]any)[0].(map[string]any)
	if want := map[string]any{"path": metal, "sha256": sum("oclp-metal"), "edited": true}; !reflect.DeepEqual(first["base"], want) || first["pack"] != "base" || first["mode"] != "0644" {
		t.Errorf("%v", first)
	}
	if want := []any{map[string]any{"path": "usr/lib/old", "present": false, "why": "an older fix", "volume": "system"}}; !reflect.DeepEqual(steps["fix"]["preconditions"], want) {
		t.Errorf("%v", steps["fix"]["preconditions"])
	}
	// a step that makes only what the target can: its other files from the overlays, then the step
	if steps["identities"]["step"] != true || steps["kernel"]["step"] != nil || len(steps["identities"]["files"].([]any)) != 1 {
		t.Errorf("%v", steps["identities"])
	}
	if want := map[string]any{"overlay": 4.0, "hook": 3.0, "files": 5.0}; !reflect.DeepEqual(all["counts"], want) {
		t.Errorf("counts %v", all["counts"])
	}
	var runs []string
	for _, d := range all["deferred"].([]any) {
		runs = append(runs, d.(map[string]any)["path"].(string)+" in "+d.(map[string]any)["runs_in"].(string))
	}
	if want := []string{"System/kc in kernel", "usr/lib/list in identities"}; !reflect.DeepEqual(runs, want) {
		t.Errorf("deferred %v", runs)
	}
	// kept on its step by name; a recipe without one has nothing to fall back on
	steps, _, err = f.installPlan(conf, InstallOptions{System: f.path("system"), ForceHook: []string{"later"}}, set...)
	if err != nil || steps["later"]["reason"] != "kept on its hook (--hook)" {
		t.Errorf("%v %v", steps["later"], err)
	}
	if _, _, err = f.installPlan(conf, InstallOptions{System: f.path("system"), ForceHook: []string{"fix"}}, set...); why(err) != "no hook to fall back on: fix (kept on its hook (--hook))" {
		t.Errorf("%v", err)
	}
	// without the firmlinks a post recipe's file counts as System's, which is read-only by then
	if _, _, err = f.installPlan(conf, InstallOptions{}, set...); !strings.Contains(why(err), "caches (Library/Caches/x: a post recipe cannot install it here (System is read-only after the snapshot))") {
		t.Errorf("%v", err)
	}
	// a file a later step requires byte for byte keeps its writer on its step when the overlay holds other bytes
	_, _, err = f.installPlan(conf, InstallOptions{System: f.path("system"), Pinned: map[string]string{"usr/lib/a": strings.Repeat("ab", 32)}}, set...)
	if want := "no hook to fall back on: fix (usr/lib/a is pinned by sha256 (abababababab) and the overlay holds other bytes (" + sum("one")[:12] + "))"; why(err) != want {
		t.Errorf("%v", err)
	}
}

func TestAnOverlayWriterNeverPrecedesAStepThatEditsTheFile(t *testing.T) {
	f := editFixture(t)
	f.row("one", "one", "")
	f.stepped("a", true, metalEdit, metalSpec, nil)
	f.stepped("b", true, append([]any{map[string]any{"path": "usr/lib/gone", "origin": rowOrigin("nosuchrow")}}, metalEdit...), metalSpec, nil)
	steps, _, err := f.installPlan(Config{Edits: &fakeEdits{}}, InstallOptions{}, "a", "b")
	if err != nil {
		t.Fatal(err)
	}
	if got := steps["a"]["reason"]; steps["a"]["mode"] != "hook" || got != metal+": b edits it after on its hook" {
		t.Errorf("%v", steps["a"])
	}
}

func TestADeferredPathMustComeAfterWhatItWaitsFor(t *testing.T) {
	f := editFixture(t)
	f.row("one", "one", "")
	f.stepped("identities", false, []any{map[string]any{"path": "usr/lib/list", "origin": map[string]any{"kind": "hao"}, "after": []string{"overlays"}}}, nil, nil)
	f.files("late", []any{map[string]any{"path": "usr/lib/z", "origin": rowOrigin("one")}}, nil, base(nil))
	_, _, err := f.installPlan(Config{}, InstallOptions{}, "identities", "late")
	if want := "usr/lib/list waits for every overlay file, but late install System files after identities runs"; why(err) != want {
		t.Errorf("%v", err)
	}
	if _, _, err := f.installPlan(Config{}, InstallOptions{}, "late", "identities"); err != nil {
		t.Errorf("%v", err)
	}
}

func TestInstallPlanAcceptsDecodedSchema3Patch(t *testing.T) {
	f := newFixture(t)
	f.write("patches/system/s3-only.patch.json", `{"schema": 3, "id": "s3-only", "stage": "oclp-hook", "pack": "base", "requires": {"os": "any", "donor": "any", "cpu": "any", "gpu": "any", "firmware": "any"}}`)
	steps, _, err := f.installPlan(Config{}, InstallOptions{}, "s3-only")
	if err != nil {
		t.Fatalf("InstallPlan rejected decoded schema 3 patch: %v", err)
	}
	if steps["s3-only"] == nil {
		t.Fatalf("expected s3-only in install plan: %v", steps)
	}
}
