package cryptex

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

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/cryptex/cachefix"
)

// The tests in this file read Apple's files and the records of real builds, which are not in the repository. Each
// names what it needs in the environment and is skipped without it. None needs root or changes a volume.
//
//	HAO_CRYPTEX_RECIPE   a copy of golden-gate-userspace's staged folder (the kit's hooks/NN-golden-gate-userspace)
//	HAO_CRYPTEX_PYTHON   the kit's Python
//	HAO_CRYPTEX_ENTRY    entry.json of a stored image pair the Python step built from the same rows
//	HAO_CRYPTEX_WORK     a folder for this test's own files, on the volume of the files it copies
//	HAO_TARGET_MODEL, HAO_TARGET_DATA   the target

func need(t *testing.T, names ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, n := range names {
		if out[n] = os.Getenv(n); out[n] == "" {
			t.Skip("no " + n)
		}
	}
	return out
}

// realTools runs macOS's tools and the kit's Python as they are, with the recipes' environment.
func realTools(t *testing.T, python string) Tools {
	env := append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1")
	return Tools{Python: python, Say: func(s string) { t.Log(s) },
		Kit: func(ctx context.Context, argv ...string) ([]byte, error) {
			cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
			cmd.Env = env
			out, err := cmd.Output()
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				err = errors.New(err.Error() + ": " + string(exit.Stderr))
			}
			return out, err
		}}
}

func realTarget(t *testing.T) cachefix.Target {
	target := cachefix.Target{Model: os.Getenv("HAO_TARGET_MODEL")}
	if name := os.Getenv("HAO_TARGET_DATA"); name != "" {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		target.Data = data
	}
	return target
}

func entryOf(t *testing.T, path string) *pyjson.Object {
	t.Helper()
	o, err := readObject(path)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// TestRealRepair makes every repair of Apple's x86_64 family as the step makes them, with the recipe's own programs
// for the three planners that stay Python, and compares the files with the Python step's on the same family and the
// record with the one the Python step wrote in a real build.
//
//	HAO_CRYPTEX_FAMILY     the x86_64 family as RosettaOS ships it
//	HAO_CRYPTEX_ARM64E     the folder of the arm64e family of the same build
//	HAO_CRYPTEX_REFERENCE  cachefix/testdata/reference.py's result for the same family
func TestRealRepair(t *testing.T) {
	e := need(t, "HAO_CRYPTEX_FAMILY", "HAO_CRYPTEX_ARM64E", "HAO_CRYPTEX_REFERENCE", "HAO_CRYPTEX_RECIPE", "HAO_CRYPTEX_PYTHON", "HAO_CRYPTEX_ENTRY", "HAO_CRYPTEX_WORK")
	dir := filepath.Join(e["HAO_CRYPTEX_WORK"], "repair")
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	names, _ := filepath.Glob(filepath.Join(e["HAO_CRYPTEX_FAMILY"], cachefix.Stem+"*"))
	for _, n := range names { // a new copy every run
		if out, err := exec.Command("/bin/cp", "-c", n, filepath.Join(dir, filepath.Base(n))).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	u := &Userspace{Tools: realTools(t, e["HAO_CRYPTEX_PYTHON"]), Recipe: e["HAO_CRYPTEX_RECIPE"], Target: realTarget(t)}
	counts := pyjson.New()
	if err := u.repair(context.Background(), dir, e["HAO_CRYPTEX_ARM64E"], counts); err != nil {
		t.Fatal(err)
	}
	var reference struct{ Files map[string]string }
	if err := readJSON(e["HAO_CRYPTEX_REFERENCE"], &reference); err != nil {
		t.Fatal(err)
	}
	equal := 0
	for name, want := range reference.Files {
		got, err := fileSHA256(context.Background(), filepath.Join(dir, name))
		if err != nil || got != want {
			t.Errorf("%s: sha256 %s, the Python step's %s (%v)", name, got, want, err)
		} else {
			equal++
		}
	}
	built := entryOf(t, e["HAO_CRYPTEX_ENTRY"]).Obj("counts")
	var same []string
	for _, key := range counts.Keys() {
		got, want := pyjson.Dumps(counts.Get(key), 1, false), pyjson.Dumps(built.Get(key), 1, false)
		if string(got) != string(want) {
			t.Errorf("%s:\n%s\nthe build's record:\n%s", key, got, want)
		} else {
			same = append(same, key)
		}
	}
	// the keys come in the order the Python step records them
	order := slices.DeleteFunc(slices.Clone(built.Keys()), func(k string) bool { return !counts.Has(k) })
	if !slices.Equal(order, counts.Keys()) {
		t.Errorf("order of the record: %v, the build's %v", counts.Keys(), order)
	}
	t.Logf("%d of %d files as the Python step's; %d record entries byte for byte as the real build's: %s", equal, len(reference.Files), len(same), strings.Join(same, " "))
}

// TestRealStore takes the image pair a real Python build stored, by the key and lines of that build, copies it out and
// checks it: the store's key, the copy with its holes filled, the sha256 of 14 GB, the record.
//
//	HAO_CRYPTEX_STORE  a store folder of this test's own: key.json and in/KEY/ as the host stages them
func TestRealStore(t *testing.T) {
	e := need(t, "HAO_CRYPTEX_STORE", "HAO_CRYPTEX_WORK")
	keys, _ := filepath.Glob(filepath.Join(e["HAO_CRYPTEX_STORE"], "in/*/entry.json"))
	if len(keys) != 1 {
		t.Fatal("the store has not one staged entry")
	}
	entry := entryOf(t, keys[0])
	host := entryOf(t, filepath.Join(e["HAO_CRYPTEX_STORE"], "key.json")).List("host_lines")
	var builder []string
	for _, l := range entry.List("lines")[len(host):] { // what the builder of that build added
		builder = append(builder, l.(string))
	}
	s, err := OpenStore(e["HAO_CRYPTEX_STORE"], builder)
	if err != nil {
		t.Fatal(err)
	}
	s.say = t.Logf
	if s.Key != entry.Str("key") || s.Key != filepath.Base(filepath.Dir(keys[0])) {
		t.Fatalf("key %s, the build's %s", s.Key, entry.Str("key"))
	}
	if lines, err := TargetLines(realTarget(t)); err != nil || !slices.Equal(lines, builder[len(builder)-2:]) {
		t.Errorf("target lines %v, the build's %v (%v)", lines, builder[len(builder)-2:], err)
	}
	out := filepath.Join(e["HAO_CRYPTEX_WORK"], "restored")
	if err := os.RemoveAll(out); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	osWork, appWork := filepath.Join(out, osWorkName), filepath.Join(out, appWorkName)
	counts, app, err := s.Restore(context.Background(), nil, osWork, appWork, "")
	if err != nil || counts == nil {
		t.Fatal("no hit", err)
	}
	if string(pyjson.Dumps(counts, 2, false)) != string(pyjson.Dumps(entry.Get("counts"), 2, false)) || !pyjson.Equal(app, entry.Get("app")) {
		t.Error("the record returned is not the entry's")
	}
	var result struct {
		Outcome string
		Files   map[string]struct {
			SHA256 string
			Size   int64
		}
	}
	if err := readJSON(filepath.Join(e["HAO_CRYPTEX_STORE"], "result.json"), &result); err != nil || result.Outcome != "hit" {
		t.Fatal(result, err)
	}
	for name, path := range map[string]string{"os.dmg": osWork, "app.dmg": appWork} {
		filled, err := Allocate(context.Background(), nil, path)
		st, _ := os.Stat(path)
		if err != nil || filled != 0 || st.Size() != result.Files[name].Size {
			t.Errorf("%s: %d bytes of holes after the copy, size %d (%v)", name, filled, st.Size(), err)
		}
		t.Logf("%s: %d bytes, sha256 %s as recorded, no hole", name, st.Size(), result.Files[name].SHA256)
	}
	// one byte changed in the stored image: nothing is left, and the images are built
	bad := filepath.Join(e["HAO_CRYPTEX_WORK"], "bad-store")
	os.RemoveAll(bad)
	if err := os.MkdirAll(filepath.Join(bad, "in", s.Key), 0o755); err != nil {
		t.Fatal(err)
	}
	for from, to := range map[string]string{filepath.Join(e["HAO_CRYPTEX_STORE"], "key.json"): "key.json", keys[0]: "in/" + s.Key + "/entry.json",
		filepath.Join(filepath.Dir(keys[0]), "app.dmg"): "in/" + s.Key + "/os.dmg"} { // the App image under the OS image's name
		if o, err := exec.Command("/bin/cp", "-c", from, filepath.Join(bad, to)).CombinedOutput(); err != nil {
			t.Fatal(err, string(o))
		}
	}
	s2, _ := OpenStore(bad, builder)
	s2.say = t.Logf
	os.RemoveAll(out)
	os.MkdirAll(out, 0o755)
	counts, _, err = s2.Restore(context.Background(), nil, osWork, appWork, "")
	if err != nil || counts != nil || exists(osWork) || exists(appWork) {
		t.Fatal("a stored image that is not the recorded one was taken", err)
	}
	if err := readJSON(filepath.Join(bad, "result.json"), &result); err != nil || result.Outcome != "corrupt" {
		t.Fatal(result, err)
	}
}

// TestRealMerge merges Apple's RosettaOS into the files of Apple's SystemOS that both have and compares what is
// added and merged with the Python step's record of a real build, and each merged program with the Python module's.
//
//	HAO_CRYPTEX_OS, HAO_CRYPTEX_ROSETTA  the two images, attached read-only
func TestRealMerge(t *testing.T) {
	e := need(t, "HAO_CRYPTEX_OS", "HAO_CRYPTEX_ROSETTA", "HAO_CRYPTEX_RECIPE", "HAO_CRYPTEX_PYTHON", "HAO_CRYPTEX_ENTRY", "HAO_CRYPTEX_WORK")
	target := filepath.Join(e["HAO_CRYPTEX_WORK"], "merge")
	if err := os.RemoveAll(target); err != nil {
		t.Fatal(err)
	}
	// the part of SystemOS that RosettaOS has too: its folders, and the files of the same path
	var both []string
	err := filepath.WalkDir(e["HAO_CRYPTEX_ROSETTA"], func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(e["HAO_CRYPTEX_ROSETTA"], p)
		there, err := os.Lstat(filepath.Join(e["HAO_CRYPTEX_OS"], rel))
		if err != nil {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		switch {
		case there.IsDir():
			if err := os.MkdirAll(filepath.Join(target, rel), 0o755); err != nil || !d.IsDir() {
				return err
			}
			return nil
		case there.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(filepath.Join(e["HAO_CRYPTEX_OS"], rel))
			if err != nil {
				return err
			}
			if err := os.Symlink(link, filepath.Join(target, rel)); err != nil {
				return err
			}
		case there.Mode().IsRegular():
			both = append(both, rel)
			if err := copyFile(filepath.Join(e["HAO_CRYPTEX_OS"], rel), filepath.Join(target, rel)); err != nil {
				return err
			}
		}
		if d.IsDir() {
			return filepath.SkipDir
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var added []string
	tools := realTools(t, e["HAO_CRYPTEX_PYTHON"])
	// The step gives SystemOS's arm64-only programs their launchers before it merges, so a program that has one takes
	// no slice from RosettaOS. The programs and the bundle files their launchers are bound to are added to the copy,
	// and the recipe's own program embeds them, as in the step.
	hao := filepath.Join(e["HAO_CRYPTEX_RECIPE"], "inputs/hao_runtime")
	listed, err := tools.python(context.Background(), e["HAO_CRYPTEX_RECIPE"], "import cryptex_stubs\nrows = [cryptex_stubs.rebase(x, 'OS') for x in cryptex_stubs.entries(sys.argv[2], 'OS')]\n"+
		"answer(sorted({r['path'] for r in rows} | {b['file'] for r in rows for b in r.get('bound', []) if 'file' in b}))\n", hao)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range listed.([]any) {
		rel := v.(string)
		if exists(filepath.Join(target, rel)) {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(target, rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := copyFile(filepath.Join(e["HAO_CRYPTEX_OS"], rel), filepath.Join(target, rel)); err != nil {
			t.Fatal(err)
		}
	}
	stubs, err := tools.embedStubs(context.Background(), e["HAO_CRYPTEX_RECIPE"], hao, "OS", target)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(pyjson.Dumps(stubs, -1, false)), string(pyjson.Dumps(entryOf(t, e["HAO_CRYPTEX_ENTRY"]).Obj("counts").Get("hao_stubs"), -1, false)); got != want {
		t.Errorf("launchers embedded: %s, the real build: %s", got, want)
	}
	tools.Apple = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if filepath.Base(name) == "ditto" && len(args) == 5 || filepath.Base(name) == "cp" { // a subtree only RosettaOS has: noted, not copied
			rel, _ := filepath.Rel(e["HAO_CRYPTEX_ROSETTA"], args[len(args)-2])
			added = append(added, rel)
			return nil, nil
		}
		return apple(ctx, name, args...)
	}
	before := filepath.Join(e["HAO_CRYPTEX_WORK"], "merge-before") // the copy as it is before the merge, for the reference
	os.RemoveAll(before)
	if out, err := exec.Command("/bin/cp", "-c", "-R", target, before).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	m, err := tools.mergeRosetta(context.Background(), e["HAO_CRYPTEX_ROSETTA"], target)
	if err != nil {
		t.Fatal(err)
	}
	built := entryOf(t, e["HAO_CRYPTEX_ENTRY"]).Obj("counts")
	wantAdded, _ := built.Int("added_subtrees")
	wantUniversal, _ := built.Int("universal_files")
	if m.added != wantAdded || m.universal != wantUniversal {
		t.Errorf("added %d and merged %d, the real build %d and %d", m.added, m.universal, wantAdded, wantUniversal)
	}
	// each merged program against the recipe's module on the same two files
	code := "import sys, hashlib\nsys.path.insert(0, sys.argv[1])\nimport macho\nfor rel in sys.argv[4:]:\n" +
		"    a, b = open(sys.argv[2] + '/' + rel, 'rb').read(), open(sys.argv[3] + '/' + rel, 'rb').read()\n" +
		"    m = macho.combine(a, b)\n    print(rel, 'same' if m is None or m == a else hashlib.sha256(m).hexdigest())\n"
	out, err := tools.Kit(context.Background(), append([]string{e["HAO_CRYPTEX_PYTHON"], "-I", "-B", "-c", code, e["HAO_CRYPTEX_RECIPE"], before, e["HAO_CRYPTEX_ROSETTA"]}, both...)...)
	if err != nil {
		t.Fatal(err)
	}
	merged := 0
	for line := range strings.Lines(string(out)) {
		f := strings.Fields(line)
		original, _ := fileSHA256(context.Background(), filepath.Join(before, f[0]))
		got, _ := fileSHA256(context.Background(), filepath.Join(target, f[0]))
		if f[1] == "same" && got != original || f[1] != "same" && got != f[1] {
			t.Errorf("%s: sha256 %s, the Python module: %s", f[0], got, f[1])
		}
		if f[1] != "same" {
			merged++
		}
	}
	t.Logf("%d subtrees only RosettaOS has: %s", len(added), strings.Join(added, " "))
	t.Logf("%d files both have, %d merged, each as the Python module merges it", len(both), merged)
}

// TestRealGate asks the gate about Apple's System and cache and compares the answer with the Python module's.
//
//	HAO_CRYPTEX_SYSTEM   a mounted System volume
//	HAO_CRYPTEX_ROSETTA  RosettaOS, attached read-only
func TestRealGate(t *testing.T) {
	e := need(t, "HAO_CRYPTEX_SYSTEM", "HAO_CRYPTEX_ROSETTA", "HAO_CRYPTEX_RECIPE", "HAO_CRYPTEX_PYTHON")
	var data cachefix.Prespecialization
	if err := readJSON(filepath.Join(e["HAO_CRYPTEX_RECIPE"], "prespecialization-26B131.json"), &data); err != nil {
		t.Fatal(err)
	}
	dyld := filepath.Join(e["HAO_CRYPTEX_ROSETTA"], dyldDir)
	g, err := cachefix.GatePrespecialization(e["HAO_CRYPTEX_SYSTEM"], dyld, &data)
	code := "import json, sys\nsys.path.insert(0, sys.argv[1])\nimport prespecialization\ntry:\n    print(json.dumps(prespecialization.gate(sys.argv[2], sys.argv[3])))\n" +
		"except SystemExit as error:\n    print(json.dumps({'refused': str(error)}))\n"
	out, kitErr := realTools(t, e["HAO_CRYPTEX_PYTHON"]).Kit(context.Background(), e["HAO_CRYPTEX_PYTHON"], "-I", "-B", "-c", code, e["HAO_CRYPTEX_RECIPE"], e["HAO_CRYPTEX_SYSTEM"], dyld)
	if kitErr != nil {
		t.Fatal(kitErr)
	}
	var want struct {
		Refused    string
		Overridden int
		Dropped    int64    `json:"descriptor_slots_dropped"`
		Without    []string `json:"ignored_without_swift"`
		Gone       []string `json:"gone_null_slots"`
	}
	if err := json.Unmarshal(out, &want); err != nil {
		t.Fatal(err, string(out))
	}
	if want.Refused != "" {
		if err == nil || err.Error() != want.Refused {
			t.Fatalf("the gate: %v\nthe Python module refuses: %s", err, want.Refused)
		}
		t.Logf("refused in the Python module's words: %s", want.Refused)
		return
	}
	if err != nil || g.Overridden != want.Overridden || g.Dropped != want.Dropped || !slices.Equal(g.Without, want.Without) || !slices.Equal(g.Gone, want.Gone) {
		t.Fatalf("the gate: %+v %v\nthe Python module: %s", g, err, out)
	}
	t.Logf("as the Python module: %s", strings.TrimSpace(string(out)))
}

func copyFile(from, to string) error {
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	return os.WriteFile(to, data, 0o755)
}
