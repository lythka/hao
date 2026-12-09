package opencore

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// testdata/binder is one synthetic case of the recipe's Python tests (testdata/kc_bind_cases.py, case "binder"): a
// small collection, the row recorded from it, and in out/ what src/kc_bind.py wrote for it.

// IntelCommpage.kext of the case is kept once, in commpage/ (the repository ignores folders named *.kext): binderCase
// puts it into the row, the bound row and Python's result, where the case has it.
func binderCase(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("testdata/binder")); err != nil {
		t.Fatal(err)
	}
	for _, tree := range []string{"row", "bound", "out"} {
		for from, to := range map[string]string{"Info.plist": "Contents/Info.plist", "IntelCommpage": commpageBinary} {
			b, err := os.ReadFile(filepath.Join(dir, "commpage", from))
			if err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(dir, tree, commpageKext, to)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	return dir
}

const siteByte = 8225 // a byte of the early-VM initializer in testdata/binder/kc

var baseConfig = []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Kernel</key>
	<dict>
		<key>Add</key>
		<array/>
		<key>Patch</key>
		<array/>
	</dict>
</dict>
</plist>
`)

type call struct {
	argv  []string
	stdin string
}

type tree struct {
	t      *testing.T
	dir    string
	calls  []call
	failAt int // the call that fails, from 1; 0: none
}

func (tr *tree) path(parts ...string) string {
	return filepath.Join(append([]string{tr.dir}, parts...)...)
}

func (tr *tree) put(content []byte, parts ...string) {
	tr.t.Helper()
	p := tr.path(parts...)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		tr.t.Fatal(err)
	}
	if err := os.WriteFile(p, content, 0o644); err != nil {
		tr.t.Fatal(err)
	}
}

func (tr *tree) read(parts ...string) []byte {
	tr.t.Helper()
	b, err := os.ReadFile(tr.path(parts...))
	if err != nil {
		tr.t.Fatal(err)
	}
	return b
}

// newTree is a System, an EFI partition and the recipe's folder as the kit has it, from the synthetic case.
func newTree(t *testing.T) *tree {
	t.Helper()
	tr := &tree{t: t, dir: t.TempDir()}
	source := binderCase(t)
	data := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(source, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, d := range []string{"out", "tmp"} {
		if err := os.MkdirAll(tr.path(d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tr.put(data("kc"), "sys", bootCollection)
	edit, _ := hex.DecodeString(internalInstall)
	tr.put(append([]byte("dyld "), edit...), "sys/usr/lib/dyld")
	tr.put(baseConfig, "esp", Config)
	for _, pair := range [][2]string{{"row", "recipe/inputs/kernel_repair_efi"}, {"stage", "recipe/build"}} {
		if err := os.CopyFS(tr.path(pair[1]), os.DirFS(filepath.Join(source, pair[0]))); err != nil {
			t.Fatal(err)
		}
	}
	tr.put(data("profile.json"), "recipe/inputs/kernel_repair_binding/profile.json")
	tr.put(data("header.hpp"), "recipe/inputs/intel_commpage_abi")
	tr.put([]byte("executable"), "recipe/inputs/hao_runtime/HaoExec.kext", haoExecBinary)
	tr.put([]byte("# the profile's producer\n"), "recipe", bindingSource)
	tr.put([]byte("set -eu\n"+settingsOpen+"import sys\n# boot-args\nPYCONFIG\nplutil -lint x\n"), "recipe/apply.sh")
	reasons := pyjson.New().Set("kext:IntelCommpage.kext", "the test's").Set("nvram:WriteFlash=None", "the test's")
	for _, comment := range repairComments {
		reasons.Set("kernel-patch:"+comment, "the test's")
	}
	tr.put(pyjson.Dumps(reasons, 1, false), "recipe/src/config-reasons.json")
	tr.put([]byte(`{"IntelCommpage.kext": {"kind": "hao", "source": "hao"}}`), "recipe/src/kext-provenance.json")
	return tr
}

func (tr *tree) apply() error {
	tr.t.Helper()
	open := func(name string) *os.Root {
		r, err := os.OpenRoot(tr.path(name))
		if err != nil {
			tr.t.Fatal(err)
		}
		tr.t.Cleanup(func() { r.Close() })
		return r
	}
	tr.calls = nil
	run := func(_ context.Context, stdin []byte, argv ...string) error {
		tr.calls = append(tr.calls, call{argv, string(stdin)})
		if len(tr.calls) == tr.failAt {
			return errors.New("the program failed")
		}
		return nil
	}
	return Step{System: open("sys"), ESP: open("esp"), SystemPath: tr.path("sys"), ESPPath: tr.path("esp"),
		RecipePath: tr.path("recipe"), Output: tr.path("out"), Scratch: tr.path("tmp"), Kit: Kit{Python: "/kit/python", Run: run},
		Now: func() time.Time { return time.Unix(0, 0) }}.Apply(context.Background())
}

func (tr *tree) scratchEmpty() {
	tr.t.Helper()
	if left, _ := os.ReadDir(tr.path("tmp")); len(left) != 0 {
		tr.t.Fatalf("the folder of the bound repairs was left behind: %v", left)
	}
}

func TestStepBindsInstallsAndStartsTheScripts(t *testing.T) {
	tr := newTree(t)
	if err := tr.apply(); err != nil {
		t.Fatal(err)
	}
	tr.scratchEmpty()
	// the synthetic profile names no producer, so the recorded repairs do not bind and the binder binds alone
	record, err := pyjson.Decode(tr.read("out/kc-binder.json"))
	if err != nil || record.(*pyjson.Object).Str("mode") != "binder-only" {
		t.Fatal("not bound by the binder alone", err)
	}
	if _, err := os.Stat(tr.path("out/kernel-repair-binding.json")); err == nil {
		t.Fatal("a record of recorded repairs that did not bind")
	}
	config := string(tr.read("esp", Config))
	for _, comment := range repairComments {
		if strings.Count(config, comment) != 1 {
			t.Fatalf("the configuration lacks the repair %q", comment)
		}
	}
	if !strings.Contains(config, "<string>IntelCommpage.kext</string>") {
		t.Fatal("the configuration lacks IntelCommpage's entry")
	}
	want, _ := os.ReadFile("testdata/binder/commpage/IntelCommpage")
	if !bytes.Equal(tr.read("esp", commpageKext, commpageBinary), want) || string(tr.read("esp", haoExec, haoExecBinary)) != "executable" {
		t.Fatal("the kexts on the EFI partition are not the rows'")
	}
	kc, cfg := tr.path("sys", bootCollection), tr.path("esp", Config)
	wantCalls := [][]string{
		{"/kit/python", "-I", tr.path("recipe/inputs/hao_runtime/stamp_identity.py"), kc, tr.path("esp", haoExec)},
		{"/kit/python", "-I", tr.path("recipe/src/amfi_dyld.py"), "--binder", tr.path("recipe/build"), "--boot-kc", kc, "--config", cfg,
			"--record", tr.path("out/amfi-dyld.json")},
		{"/kit/python", "-", cfg},
		{"plutil", "-lint", cfg},
	}
	if len(tr.calls) != len(wantCalls) {
		t.Fatalf("%d programs were started: %v", len(tr.calls), tr.calls)
	}
	for i, want := range wantCalls {
		if strings.Join(tr.calls[i].argv, "\x00") != strings.Join(want, "\x00") {
			t.Errorf("program %d was started as %q, apply.sh starts %q", i+1, tr.calls[i].argv, want)
		}
	}
	if tr.calls[2].stdin != "import sys\n# boot-args\n" {
		t.Errorf("the boot settings were not apply.sh's own program: %q", tr.calls[2].stdin)
	}
	// a second run on its own result changes nothing
	if err := tr.apply(); err != nil || string(tr.read("esp", Config)) != config {
		t.Fatal("a second run changed the configuration", err)
	}
}

func TestARefusedCollectionLeavesTheEFIPartitionAsItWas(t *testing.T) {
	for name, spoil := range map[string]func(tr *tree){
		"the initializer's code differs": func(tr *tree) {
			kc := tr.read("sys", bootCollection)
			kc[siteByte] ^= 1
			tr.put(kc, "sys", bootCollection)
		},
		"dyld lacks its edit":       func(tr *tree) { tr.put([]byte("dyld"), "sys/usr/lib/dyld") },
		"the staged binder changed": func(tr *tree) { tr.put([]byte("{}"), "recipe/build/fixture/pv-alias.json") },
		"the header is not pinned":  func(tr *tree) { tr.put([]byte("// other\n"), "recipe/inputs/intel_commpage_abi") },
		"the kext is not the row's": func(tr *tree) {
			tr.put([]byte("other"), "recipe/inputs/kernel_repair_efi", commpageKext, commpageBinary)
		},
		"apply.sh has no settings":   func(tr *tree) { tr.put([]byte("set -eu\n"), "recipe/apply.sh") },
		"the configuration is empty": func(tr *tree) { tr.put([]byte("<plist version=\"1.0\"><dict/></plist>"), "esp", Config) },
	} {
		t.Run(name, func(t *testing.T) {
			tr := newTree(t)
			spoil(tr)
			before := tr.read("esp", Config)
			err := tr.apply()
			if err == nil {
				t.Fatal("accepted")
			}
			t.Log(err)
			if !bytes.Equal(tr.read("esp", Config), before) || len(tr.calls) != 0 {
				t.Fatal("the configuration changed or a program was started")
			}
			if _, err := os.Stat(tr.path("esp/EFI/OC/Kexts")); err == nil {
				t.Fatal("a kext was copied to the EFI partition")
			}
			tr.scratchEmpty()
		})
	}
}

func TestAStopLeavesAWholeConfiguration(t *testing.T) {
	for failAt, state := range map[int]string{1: "unchanged", 2: "repaired", 3: "repaired", 4: "repaired"} {
		tr := newTree(t)
		before := tr.read("esp", Config)
		tr.failAt = failAt
		if err := tr.apply(); err == nil {
			t.Fatalf("program %d failed and the step did not", failAt)
		}
		tr.scratchEmpty()
		after := tr.read("esp", Config)
		if (state == "unchanged") != bytes.Equal(before, after) {
			t.Fatalf("after program %d failed the configuration is not %s", failAt, state)
		}
		if _, err := os.Stat(tr.path("esp", Config+".new")); err == nil {
			t.Fatal("a half-written configuration was left")
		}
		tr.failAt = 0
		if err := tr.apply(); err != nil {
			t.Fatalf("the step cannot be run again after program %d failed: %v", failAt, err)
		}
	}
}

func TestBindingEqualsPythonsOnTheSyntheticCase(t *testing.T) {
	source := binderCase(t)
	open := func(name string) *os.Root {
		r, err := os.OpenRoot(filepath.Join(source, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.Close() })
		return r
	}
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(source, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	out := filepath.Join(t.TempDir(), "out")
	_, mode, err := Binding{Stage: open("stage"), Collection: read("kc"), Row: open("row"), Profile: read("profile.json"),
		Header: read("header.hpp"), RowBound: filepath.Join(source, "bound"), Out: out, Now: func() time.Time { return time.Unix(0, 0) }}.Bind()
	if err != nil || mode != "binder" {
		t.Fatal(mode, err)
	}
	mine, err := os.OpenRoot(out)
	if err != nil {
		t.Fatal(err)
	}
	defer mine.Close()
	names, want, _ := filesBelow(open("out"), ".")
	mineNames, have, _ := filesBelow(mine, ".")
	if len(names) != 6 || strings.Join(names, "\n") != strings.Join(mineNames, "\n") {
		t.Fatalf("files %v, Python wrote %v", mineNames, names)
	}
	for _, name := range names {
		if want[name] != have[name] {
			t.Errorf("%s differs from what Python wrote", name)
		}
	}
	kc := read("kc")
	kc[siteByte] ^= 1
	_, _, err = Binding{Stage: open("stage"), Collection: kc, Row: open("row"), Profile: read("profile.json"), Header: read("header.hpp"),
		Out: filepath.Join(t.TempDir(), "out"), Now: time.Now}.Bind()
	if err == nil || !strings.Contains(err.Error(), "site: bytes at") {
		t.Fatalf("a changed initializer: %v", err)
	}
}

func TestSmallRules(t *testing.T) {
	big := func(s string) any { v, _ := pyjson.Decode([]byte(s)); return v }
	if sameJSON(big("18446743523953737728"), big("18446743523953737729")) {
		t.Error("two addresses one apart are the same number")
	}
	if !sameJSON(big(`{"a": 1, "b": [2]}`), big(`{"b": [2], "a": 1}`)) || sameJSON(big(`{"a": 1}`), big(`{"a": 1, "b": null}`)) {
		t.Error("objects are not compared as Python compares them")
	}
	if comparePaths("a.b/x", "a/x") <= 0 || comparePaths("EFI/OC/Kexts/x", "EFI/OC/config.plist") >= 0 {
		t.Error("paths are not ordered name by name")
	}
	if got := pyTime(time.Date(2026, 12, 8, 1, 2, 3, 4000, time.UTC)); got != "2026-12-08T01:02:03.000004+00:00" {
		t.Error(got)
	}
	if got := pyTime(time.Date(2026, 12, 8, 1, 2, 3, 0, time.UTC)); got != "2026-12-08T01:02:03+00:00" {
		t.Error(got)
	}
	if _, err := userTrapPrologue(make([]byte, 64)); err == nil {
		t.Error("a user_trap without the saved-state accesses was taken")
	}
	if _, _, err := csrLayout(make([]byte, 40), 0, 0); err == nil {
		t.Error("another csr_get_active_config was taken")
	}
	if _, err := loadCommands([]byte{0xcf, 0xfa, 0xed, 0xfe}, 0, false); err == nil {
		t.Error("a file of four bytes was read as a Mach-O")
	}
}
