package identity

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// The Python and the Go on the same files. HAO_TEST_PYTHON names the Python.

const driver = `
import sys, json, os
from pathlib import Path
sys.path.insert(0, sys.argv[1])
import native_identities as ni
mode, system, spec = sys.argv[2], Path(sys.argv[3]), json.loads(sys.argv[4])
sources = [Path(p) for p in sys.argv[5:]]
def entry(e):
    data = ni.x86_64(system/e['path'])[1]
    prof = ni.signature_profile(data)
    one = dict(refs=ni.x86_64('/usr/bin/true')[0]['cdhash'], digests=ni.content_digest(data), ents=prof['entitlements'], policies=prof['policy'])
    one.update(e.get('change', {}))
    b = (one['refs'], one['digests'], one['ents'], one['policies'])
    return dict(recipe='test', libs=frozenset(e.get('libs', [])), arch=None, builds=frozenset({b}), **{k: frozenset({v}) for k, v in one.items()})
programs = None if spec is None else {e['path']: entry(e) for e in spec}
if mode == 'scan':
    rows, skipped, refused = ni.scan(system, sources, programs)
    sys.stdout.write(json.dumps(dict(rows=rows, skipped=skipped, refused=refused), indent=2) + '\n')
else:
    try:
        record = ni.install(system, sources, owner=(os.getuid(), os.getgid()), programs=programs)
        sys.stdout.write(json.dumps(record, indent=2) + '\n')
    except SystemExit as e:
        sys.stdout.write('EXIT ' + str(e) + '\n')
`

type spec struct {
	Path   string            `json:"path"`
	Libs   []string          `json:"libs,omitempty"`
	Change map[string]string `json:"change,omitempty"`
}

func python(t *testing.T, mode, system string, specs any, sources ...string) string {
	t.Helper()
	text, _ := json.Marshal(specs)
	src, _ := filepath.Abs(nativeRecipe + "/src")
	cmd := exec.Command(os.Getenv("HAO_TEST_PYTHON"), append([]string{"-I", "-B", "-c", driver, src, mode, system, string(text)}, sources...)...)
	var errs bytes.Buffer
	cmd.Stderr = &errs
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("python %s: %v: %s", mode, err, errs.String())
	}
	return string(out)
}

func (f *fixture) programs(t *testing.T, specs []spec) []*program {
	var out []*program
	for _, s := range specs {
		out = append(out, f.entry(t, s.Path, func(p *program) {
			p.libs = slices.Sorted(slices.Values(s.Libs))
			for k, v := range s.Change {
				switch k {
				case "refs":
					p.builds[0].ref = v
				case "digests":
					p.builds[0].digest = v
				case "ents":
					p.builds[0].ents = v
				case "policies":
					p.builds[0].policy = v
				}
			}
		}))
	}
	return out
}

// tree lists every entry under DIR with its type, mode, link target and content hash.
func tree(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		fmt.Fprintf(&b, "%s %v", rel, info.Mode())
		switch {
		case info.Mode().IsRegular():
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, " %d %s", len(data), work.SHA256(data))
		case info.Mode()&fs.ModeSymlink != 0:
			to, _ := os.Readlink(p)
			fmt.Fprintf(&b, " -> %s", to)
		}
		b.WriteString("\n")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestScanAndInstallPythonControl(t *testing.T) {
	if os.Getenv("HAO_TEST_PYTHON") == "" {
		t.Skip("Python required")
	}
	f := newFixture(t)
	sys, src := f.system.Name(), f.source.Name()
	f.system.WriteFile("usr/lib/libextra.dylib", nil, 0644)
	for _, c := range []struct {
		name  string
		specs []spec
	}{
		{"the listed program", []spec{{Path: "usr/bin/kept"}}},
		{"nothing listed", []spec{}},
		{"a library that is not inserted", []spec{{Path: "usr/bin/kept", Libs: []string{"/usr/lib/libextra.dylib"}}}},
		{"a line of a recipe that is not in the set", []spec{{Path: "usr/bin/kept", Libs: []string{"/usr/lib/libabsent.dylib"}}}},
		{"another original", []spec{{Path: "usr/bin/kept", Change: map[string]string{"refs": strings.Repeat("1", 40)}}}},
		{"another content", []spec{{Path: "usr/bin/kept", Change: map[string]string{"digests": strings.Repeat("2", 64)}}}},
		{"other entitlements", []spec{{Path: "usr/bin/kept", Change: map[string]string{"ents": strings.Repeat("3", 64)}}}},
		{"another policy", []spec{{Path: "usr/bin/kept", Change: map[string]string{"policies": strings.Repeat("4", 64)}}}},
		{"listed without an original", []spec{{Path: "usr/bin/kept"}, {Path: "usr/bin/orphan"}}},
		{"listed, another program at its path", []spec{{Path: "usr/bin/kept"}, {Path: "usr/bin/other"}}},
		{"listed, a hao stub", []spec{{Path: "usr/bin/stub"}, {Path: "usr/bin/kept"}}},
	} {
		want := python(t, "scan", sys, c.specs, src)
		got, err := scan(ctx, nil, f.system, []*os.Root{f.source}, f.programs(t, c.specs))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if string(got.JSON()) != want {
			t.Errorf("%s: scan differs\nGo:\n%s\nPython:\n%s", c.name, got.JSON(), want)
		}
		// install, each on its own copy of the fixture
		copies := [2]string{}
		for i := range copies {
			copies[i] = t.TempDir()
			sh(t, "cp", "-Rc", sys, copies[i]+"/system")
			sh(t, "cp", "-Rc", src, copies[i]+"/source")
		}
		wantRecord := strings.ReplaceAll(python(t, "install", copies[0]+"/system", c.specs, copies[0]+"/source"), copies[0], "DIR")
		gotSys, gotSrc := openRoot(t, copies[1]+"/system"), openRoot(t, copies[1]+"/source")
		clone := &fixture{copies[1], gotSys, gotSrc, f.trueHash}
		_, record, err := install(ctx, nil, gotSys, []*os.Root{gotSrc}, me(), clone.programs(t, c.specs))
		gotRecord := strings.ReplaceAll(string(record), copies[1], "DIR")
		if err != nil {
			var stop *work.Stop
			if !errors.As(err, &stop) {
				t.Fatalf("%s: %v", c.name, err)
			}
			gotRecord = "EXIT " + strings.ReplaceAll(stop.Why, copies[1], "DIR") + "\n"
		}
		if gotRecord != wantRecord {
			t.Errorf("%s: install differs\nGo:\n%s\nPython:\n%s", c.name, gotRecord, wantRecord)
		}
		if a, b := tree(t, copies[1]), tree(t, copies[0]); a != b {
			t.Errorf("%s: the trees differ\nGo:\n%s\nPython:\n%s", c.name, a, b)
		}
	}
}

// With NATIVE_IDENTITIES_SYSTEM (a folder with the real re-signed programs at their system paths, the libraries they
// insert, a stub program's whole bundle) and NATIVE_IDENTITIES_SOURCES=ROOT:ROOT (the pristine System, the Tahoe
// donors): the real list, scan and install by both.
func TestRealProgramsPythonControl(t *testing.T) {
	system, roots := os.Getenv("NATIVE_IDENTITIES_SYSTEM"), os.Getenv("NATIVE_IDENTITIES_SOURCES")
	if system == "" || roots == "" || os.Getenv("HAO_TEST_PYTHON") == "" {
		t.Skip("set NATIVE_IDENTITIES_SYSTEM, NATIVE_IDENTITIES_SOURCES and HAO_TEST_PYTHON")
	}
	names := strings.Split(roots, ":")
	var sources []*os.Root
	for _, n := range names {
		sources = append(sources, openRoot(t, n))
	}
	want := python(t, "scan", system, nil, names...)
	got, err := Scan(ctx, nil, openRoot(t, system), sources...)
	if err != nil {
		t.Fatal(err)
	}
	if string(got.JSON()) != want {
		t.Fatalf("scan differs\nGo:\n%s\nPython:\n%s", got.JSON(), want)
	}
	if len(got.Refused.Paths) != 0 || len(got.Rows) == 0 {
		t.Fatalf("%s", got.JSON())
	}
	copies := [2]string{t.TempDir(), t.TempDir()}
	for _, c := range copies {
		sh(t, "cp", "-Rc", system, c+"/system")
	}
	wantRecord := strings.ReplaceAll(python(t, "install", copies[0]+"/system", nil, names...), copies[0], "DIR")
	gotSys := openRoot(t, copies[1]+"/system")
	listed, _ := loadPrograms(programsText)
	_, record, err := install(ctx, nil, gotSys, sources, me(), listed)
	if err != nil {
		t.Fatal(err)
	}
	if gotRecord := strings.ReplaceAll(string(record), copies[1], "DIR"); gotRecord != wantRecord {
		t.Errorf("install differs\nGo:\n%s\nPython:\n%s", gotRecord, wantRecord)
	}
	if a, b := tree(t, copies[1]), tree(t, copies[0]); a != b {
		t.Errorf("the trees differ\nGo:\n%s\nPython:\n%s", a, b)
	}
	list, _ := gotSys.ReadFile(List)
	t.Logf("%d rows, %d skipped; list sha256 %s\n%s", len(got.Rows), len(got.Skipped.Paths), work.SHA256(list), list)
	for _, r := range got.Rows {
		if ok, why, err := verifyApple(ctx, filepath.Join(gotSys.Name(), Originals, r.Path), r.arch()); !ok || err != nil {
			t.Errorf("%s: its original fails anchor apple: %s", r.Path, why)
		}
	}
}

// With NATIVE_IDENTITIES_WALK (a whole System, read only) and NATIVE_IDENTITIES_SOURCES: the scan of every executable
// by both. Nothing is written.
func TestWholeSystemScanPythonControl(t *testing.T) {
	system, roots := os.Getenv("NATIVE_IDENTITIES_WALK"), os.Getenv("NATIVE_IDENTITIES_SOURCES")
	if system == "" || roots == "" || os.Getenv("HAO_TEST_PYTHON") == "" {
		t.Skip("set NATIVE_IDENTITIES_WALK, NATIVE_IDENTITIES_SOURCES and HAO_TEST_PYTHON")
	}
	names := strings.Split(roots, ":")
	var sources []*os.Root
	for _, n := range names {
		sources = append(sources, openRoot(t, n))
	}
	got, err := Scan(ctx, nil, openRoot(t, system), sources...)
	if err != nil {
		t.Fatal(err)
	}
	want := python(t, "scan", system, nil, names...)
	if string(got.JSON()) != want {
		os.WriteFile(filepath.Join(os.TempDir(), "scan-go.json"), got.JSON(), 0644)
		os.WriteFile(filepath.Join(os.TempDir(), "scan-py.json"), []byte(want), 0644)
		t.Fatalf("the scans differ (%d bytes, Python %d)", len(got.JSON()), len(want))
	}
	t.Logf("%d entries, %d executables read; %d rows, %d skipped, %d refused; scan output sha256 %s", got.walk.entries, got.walk.executables,
		len(got.Rows), len(got.Skipped.Paths), len(got.Refused.Paths), work.SHA256(got.JSON()))
}
