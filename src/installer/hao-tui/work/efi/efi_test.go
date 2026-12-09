package efi

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/apple27"
)

const repository = "../../../../.."

// run runs the step and gives its events to SEE.
func run(t *testing.T, c Config, see func(work.Event, *work.Job)) (work.End, error) {
	t.Helper()
	id := work.MakeStep(Row)
	plan := work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: id, Layer: "l", Name: "OpenCore"}}}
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

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		f, err := w.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: time.Unix(1700000000, 0)})
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte(files[name]))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func tarOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		h := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(files[name])), ModTime: time.Unix(1700000000, 0), Typeflag: tar.TypeReg}
		if files[name] == "dir" {
			h.Typeflag, h.Size, h.Mode = tar.TypeDir, 0, 0o755
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			w.Write([]byte(files[name]))
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// The fixture's files, as OpenCore Legacy Patcher's builder would have left them for the model Test1,1.
const (
	config   = "<plist><!-- made by the builder for Test1,1 --></plist>\n"
	usbMap   = "<plist>ports</plist>\n"
	core     = "the release's OpenCore.efi"
	driver   = "a driver of OCLP's payloads"
	kextInfo = "<plist>K</plist>\n"
	kextCode = "K's code\x00\xff"
	hfs      = "HfsPlus.efi"
	smc      = "VirtualSMC"
)

// fixture is a record with two trees and the archives it names, in a folder of the test's.
type fixture struct {
	Config
	dir    string
	record map[string]any
	blobs  map[string]any
	files  map[string][]byte // the archives as written
}

type row = []any

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{dir: t.TempDir(), blobs: map[string]any{}, files: map[string][]byte{}}
	kext := zipOf(t, map[string]string{"K.kext/": "", "K.kext/Contents/Info.plist": kextInfo, "K.kext/Contents/MacOS/K": kextCode, "__MACOSX/K.kext/._x": "fork"})
	f.files[OCLPSource] = tarOf(t, map[string]string{"payloads": "dir", "payloads/Drivers/d.efi": driver, "payloads/Kexts/K-v1.zip": string(kext), "LICENSE.txt": "BSD"})
	f.files[OpenCore] = zipOf(t, map[string]string{"X64/EFI/OC/OpenCore.efi": core, "IA32/EFI/OC/OpenCore.efi": "32-bit"})
	f.files[VirtualSMC] = zipOf(t, map[string]string{"Kexts/VirtualSMC.kext/Contents/MacOS/VirtualSMC": smc})
	f.files[HFSPlus] = []byte(hfs)
	archives := map[string]any{}
	f.Archives = map[string]Archive{}
	for name, kind := range map[string]string{OCLPSource: kindTar, OpenCore: kindZip, VirtualSMC: kindZip, HFSPlus: kindFile} {
		p := filepath.Join(f.dir, name)
		if err := os.WriteFile(p, f.files[name], 0o644); err != nil {
			t.Fatal(err)
		}
		archives[name] = map[string]any{"sha256": work.SHA256(f.files[name]), "size": len(f.files[name]), "kind": kind}
		f.Archives[name] = Archive{Path: p, Pin: apple27.Pin{SHA256: work.SHA256(f.files[name])}}
	}
	from := func(content string, where ...string) string {
		f.blobs[work.SHA256([]byte(content))] = map[string]any{"size": len(content), "from": where}
		return work.SHA256([]byte(content))
	}
	text := func(content string) string {
		f.blobs[work.SHA256([]byte(content))] = map[string]any{"size": len(content), "text": content}
		return work.SHA256([]byte(content))
	}
	settings := map[string]any{"showpicker": false, "oc_timeout": 0, "serial_settings": "None"}
	f.record = map[string]any{
		"format": 1, "archives": archives, "blobs": f.blobs,
		"parts": map[string]any{
			"root": []row{{"EFI", 0o755, nil}, {"EFI/OC", 0o755, nil}, {"EFI/OC/Kexts", 0o755, nil}, {"EFI/OC/OpenCore.efi", 0o644, from(core, OpenCore, "X64/EFI/OC/OpenCore.efi")},
				{"EFI/OC/config.plist", 0o644, text(config)}, {"EFI/OC/empty", 0o644, text("")}},
			"drivers": []row{{"", 0o755, nil}, {"d.efi", 0o755, from(driver, OCLPSource, "payloads/Drivers/d.efi")}, {"copy.efi", 0o644, from(driver, OCLPSource, "payloads/Drivers/d.efi")}},
			"k": []row{{"", 0o755, nil}, {"Contents", 0o755, nil}, {"Contents/Info.plist", 0o644, from(kextInfo, OCLPSource, "payloads/Kexts/K-v1.zip", "K.kext/Contents/Info.plist")},
				{"Contents/MacOS", 0o700, nil}, {"Contents/MacOS/K", 0o644, from(kextCode, OCLPSource, "payloads/Kexts/K-v1.zip", "K.kext/Contents/MacOS/K")}},
			"usb": []row{{"", 0o755, nil}, {"Info.plist", 0o644, text(usbMap)}},
			"tested": []row{{"EFI", 0o755, nil}, {"EFI/HfsPlus.efi", 0o644, from(hfs, HFSPlus, "")}, {"EFI/VirtualSMC", 0o644, from(smc, VirtualSMC, "Kexts/VirtualSMC.kext/Contents/MacOS/VirtualSMC")},
				{"EFI/OpenCore.efi", 0o644, from(core, OpenCore, "X64/EFI/OC/OpenCore.efi")}},
		},
		"trees": map[string]any{
			"oclp/Test1,1": map[string]any{"base": "oclp", "model": "Test1,1", "settings": settings,
				"parts": map[string]string{"": "root", "EFI/OC/Drivers": "drivers", "EFI/OC/Kexts/K.kext": "k", "EFI/OC/Kexts/USB-Map.kext": "usb"}},
			"qemu_reference/generic": map[string]any{"base": "qemu_reference", "model": "iMac20,1", "parts": map[string]string{"": "tested"}},
		},
		"refused": map[string]string{"oclp/Odd1,1": "the builder has no data for it"},
	}
	f.Config.Record = filepath.Join(f.dir, "efi-record.json")
	f.Base, f.Name, f.Settings = BaseOCLP, "Test1,1", map[string]any{"showpicker": false, "oc_timeout": float64(0), "serial_settings": "None"}
	f.Work = filepath.Join(f.dir, "work")
	f.Out = filepath.Join(f.dir, "out", "esp")
	if err := errors.Join(os.Mkdir(f.Work, 0o755), os.Mkdir(filepath.Dir(f.Out), 0o755)); err != nil {
		t.Fatal(err)
	}
	f.save(t)
	return f
}

// save writes the record as it is now and pins it.
func (f *fixture) save(t *testing.T) {
	t.Helper()
	b, err := json.MarshalIndent(f.record, "", " ")
	if err == nil {
		err = os.WriteFile(f.Config.Record, b, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	f.RecordPin = apple27.Pin{SHA256: work.SHA256(b)}
}

func (f *fixture) part(name string) []row { return f.record["parts"].(map[string]any)[name].([]row) }

// listing is every entry below TOP with its mode and content.
func listing(t *testing.T, top string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(top, func(name string, d fs.DirEntry, err error) error {
		if err != nil || name == top {
			return err
		}
		st, _ := d.Info()
		rel, _ := filepath.Rel(top, name)
		out[rel] = st.Mode().String()
		if !d.IsDir() {
			b, _ := os.ReadFile(name)
			out[rel] += " " + string(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// nothing refuses anything left of a run that did not end well.
func nothing(t *testing.T, c Config) {
	t.Helper()
	if left, err := os.ReadDir(c.Work); err != nil || len(left) > 0 {
		t.Errorf("left in the work folder: %v %v", left, err)
	}
	if _, err := os.Lstat(c.Out); err == nil {
		t.Error("a tree was put in place")
	}
}

func TestMakesTheTree(t *testing.T) {
	old := syscall.Umask(0o077) // the modes are the record's on any Mac
	defer syscall.Umask(old)
	f := newFixture(t)
	phases := []string{}
	end, err := run(t, f.Config, func(e work.Event, _ *work.Job) {
		if p, ok := e.(work.Progress); ok {
			if !slices.Contains(phases, p.Phase) {
				phases = append(phases, p.Phase)
			}
			if p.Total <= 0 || p.Done > p.Total {
				t.Errorf("%s: %d of %d", p.Phase, p.Done, p.Total)
			}
		}
	})
	if err != nil || end.State != work.Done {
		t.Fatalf("%v %v", end.State, err)
	}
	want := map[string]string{
		"EFI": "drwxr-xr-x", "EFI/OC": "drwxr-xr-x", "EFI/OC/Drivers": "drwxr-xr-x", "EFI/OC/Kexts": "drwxr-xr-x",
		"EFI/OC/OpenCore.efi": "-rw-r--r-- " + core, "EFI/OC/config.plist": "-rw-r--r-- " + config, "EFI/OC/empty": "-rw-r--r-- ",
		"EFI/OC/Drivers/d.efi": "-rwxr-xr-x " + driver, "EFI/OC/Drivers/copy.efi": "-rw-r--r-- " + driver,
		"EFI/OC/Kexts/K.kext": "drwxr-xr-x", "EFI/OC/Kexts/K.kext/Contents": "drwxr-xr-x", "EFI/OC/Kexts/K.kext/Contents/Info.plist": "-rw-r--r-- " + kextInfo,
		"EFI/OC/Kexts/K.kext/Contents/MacOS": "drwx------", "EFI/OC/Kexts/K.kext/Contents/MacOS/K": "-rw-r--r-- " + kextCode,
		"EFI/OC/Kexts/USB-Map.kext": "drwxr-xr-x", "EFI/OC/Kexts/USB-Map.kext/Info.plist": "-rw-r--r-- " + usbMap,
	}
	if got := listing(t, f.Out); !maps.Equal(got, want) {
		t.Errorf("the tree:\n%v\nwant\n%v", got, want)
	}
	// events are given in batches, so an early phase of a run this short may not be seen; the last one always is
	if len(phases) == 0 || phases[len(phases)-1] != "checking" || end.Note != "8 files for Test1,1, checked" {
		t.Errorf("%v %q", phases, end.Note)
	}
	if left, _ := os.ReadDir(f.Work); len(left) > 0 {
		t.Errorf("left in the work folder: %v", left)
	}

	// a second run keeps it, and reads no archive
	for name := range f.Archives {
		os.Remove(f.Archives[name].Path)
	}
	if end, err := run(t, f.Config, nil); err != nil || end.State != work.Kept {
		t.Errorf("the second run: %v %v", end.State, err)
	}
	// but not one that is different
	if err := os.WriteFile(filepath.Join(f.Out, "EFI/OC/config.plist"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	var s *work.Stop
	if _, err := run(t, f.Config, nil); !errors.As(err, &s) || !strings.Contains(s.What, "in the way") || !strings.Contains(s.Why, "EFI/OC/config.plist") {
		t.Errorf("a changed tree in the way: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(f.Out, "EFI/OC/config.plist")); string(b) != "mine" {
		t.Error("what was in the way was changed")
	}
}

func TestTheTestedTree(t *testing.T) {
	f := newFixture(t)
	f.Base, f.Name, f.Settings = BaseTested, "generic", nil
	os.Remove(f.Archives[OCLPSource].Path) // it is not needed, so it is not read
	if end, err := run(t, f.Config, nil); err != nil || end.State != work.Done {
		t.Fatalf("%v %v", end.State, err)
	}
	want := map[string]string{"EFI": "drwxr-xr-x", "EFI/HfsPlus.efi": "-rw-r--r-- " + hfs, "EFI/VirtualSMC": "-rw-r--r-- " + smc, "EFI/OpenCore.efi": "-rw-r--r-- " + core}
	if got := listing(t, f.Out); !maps.Equal(got, want) {
		t.Errorf("the tree:\n%v\nwant\n%v", got, want)
	}
}

// TestAgreesWithPython: pipeline/efi-record makes the same tree from the same record, and its compare finds no difference.
func TestAgreesWithPython(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	tool, _ := filepath.Abs(filepath.Join(repository, "pipeline/efi-record"))
	f := newFixture(t)
	if end, err := run(t, f.Config, nil); err != nil || end.State != work.Done {
		t.Fatalf("%v %v", end.State, err)
	}
	theirs := filepath.Join(f.dir, "python")
	for _, args := range [][]string{
		{"tree", f.Config.Record, "oclp/Test1,1", theirs, "--source", f.Archives[OCLPSource].Path, "--opencore", f.Archives[OpenCore].Path},
		{"compare", theirs, f.Out},
	} {
		if out, err := exec.Command(python, append([]string{"-I", "-B", tool}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("efi-record %s: %v\n%s", args[0], err, out)
		}
	}
}

func TestRefuses(t *testing.T) {
	blob := func(f *fixture, content string) map[string]any {
		return f.blobs[work.SHA256([]byte(content))].(map[string]any)
	}
	for name, c := range map[string]struct {
		change func(t *testing.T, f *fixture)
		what   string // in the Stop's What or Why
	}{
		"a model without a record":            {func(t *testing.T, f *fixture) { f.Name = "Other9,9" }, "no OpenCore files for Other9,9"},
		"a model the builder refused":         {func(t *testing.T, f *fixture) { f.Name = "Odd1,1" }, "the builder has no data for it"},
		"a machine's own OpenCore":            {func(t *testing.T, f *fixture) { f.Base = "user" }, `of the kind "user"`},
		"other settings":                      {func(t *testing.T, f *fixture) { f.Settings["showpicker"] = true }, "other OpenCore settings"},
		"settings where none were recorded":   {func(t *testing.T, f *fixture) { f.Base, f.Name = BaseTested, "generic" }, "other OpenCore settings"},
		"a record that is not the pinned one": {func(t *testing.T, f *fixture) { f.RecordPin.SHA256 = work.SHA256(nil) }, "not the file this release names"},
		"a record of another format":          {func(t *testing.T, f *fixture) { f.record["format"] = 2; f.save(t) }, "written for another hao"},
		"a record that is not JSON": {func(t *testing.T, f *fixture) {
			os.WriteFile(f.Config.Record, []byte("{"), 0o644)
			f.RecordPin.SHA256 = work.SHA256([]byte("{"))
		}, "cannot be read"},
		"an archive pinned otherwise than recorded": {func(t *testing.T, f *fixture) {
			a := f.Archives[OpenCore]
			a.Pin.SHA256 = work.SHA256(nil)
			f.Archives[OpenCore] = a
		}, "made from another"},
		"an archive that is not there":      {func(t *testing.T, f *fixture) { os.Remove(f.Archives[OpenCore].Path) }, "could not be opened"},
		"an archive this hao does not have": {func(t *testing.T, f *fixture) { delete(f.Archives, OCLPSource) }, "a download this hao does not know"},
		"an archive with other bytes": {func(t *testing.T, f *fixture) {
			os.WriteFile(f.Archives[OCLPSource].Path, tarOf(t, map[string]string{"payloads/Drivers/d.efi": driver}), 0o644)
		}, "not the file this release names"},
		"an archive that is cut short": {func(t *testing.T, f *fixture) {
			os.WriteFile(f.Archives[OCLPSource].Path, f.files[OCLPSource][:700], 0o644)
		}, "oclp_source cannot be used"},
		"a member the archive does not have": {func(t *testing.T, f *fixture) {
			blob(f, driver)["from"] = []string{OCLPSource, "payloads/Drivers/other.efi"}
			f.save(t)
		}, "a file the downloads do not have"},
		"a member with other bytes": {func(t *testing.T, f *fixture) {
			blob(f, kextCode)["from"] = []string{OCLPSource, "payloads/Kexts/K-v1.zip", "K.kext/Contents/Info.plist"}
			f.save(t)
		}, "not whole"},
		"a member of another size":               {func(t *testing.T, f *fixture) { blob(f, core)["size"] = 3; f.save(t) }, "a file the downloads do not have"},
		"carried content that is not its sha256": {func(t *testing.T, f *fixture) { blob(f, config)["text"] = "other"; f.save(t) }, "not whole"},
		"a path out of the tree":                 {func(t *testing.T, f *fixture) { f.part("usb")[1][0] = "../../../../../x"; f.save(t) }, "not whole"},
		"a whole path": {func(t *testing.T, f *fixture) {
			f.record["trees"].(map[string]any)["oclp/Test1,1"].(map[string]any)["parts"].(map[string]string)["/tmp/x"] = "usb"
			f.save(t)
		}, "not whole"},
		"a file without its folder":         {func(t *testing.T, f *fixture) { f.part("k")[3][0] = "Elsewhere"; f.save(t) }, "not whole"},
		"an entry named twice":              {func(t *testing.T, f *fixture) { f.part("usb")[1][0] = ""; f.save(t) }, "not whole"},
		"a set-id mode":                     {func(t *testing.T, f *fixture) { f.part("drivers")[1][1] = 0o4755; f.save(t) }, "not whole"},
		"a file this user could not read":   {func(t *testing.T, f *fixture) { f.part("drivers")[1][1] = 0o044; f.save(t) }, "not whole"},
		"a part that is not there":          {func(t *testing.T, f *fixture) { delete(f.record["parts"].(map[string]any), "k"); f.save(t) }, "not whole"},
		"a file the record says nothing of": {func(t *testing.T, f *fixture) { f.part("usb")[1][2] = work.SHA256([]byte("?")); f.save(t) }, "not whole"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			c.change(t, f)
			end, err := run(t, f.Config, nil)
			var s *work.Stop
			if !errors.As(err, &s) || end.State != work.Failed {
				t.Fatalf("%v %v", end.State, err)
			}
			if !strings.Contains(s.What+": "+s.Why, c.what) || s.Left == "" || len(s.Do) == 0 {
				t.Errorf("%q, %q, left %q, do %q; want %q", s.What, s.Why, s.Left, s.Do, c.what)
			}
			nothing(t, f.Config)
		})
	}
}

func TestStops(t *testing.T) {
	f := newFixture(t)
	stopped := make(chan struct{})
	var once sync.Once
	f.before = func(string) { <-stopped } // no file is written before the person's stop is in
	end, err := run(t, f.Config, func(e work.Event, j *work.Job) {
		if p, ok := e.(work.Progress); ok && p.Phase == "writing" {
			once.Do(func() { j.Stop(); close(stopped) })
		}
	})
	if end.State != work.Stopped || !errors.Is(err, work.ErrStopped) {
		t.Fatalf("%v %v", end.State, err)
	}
	nothing(t, f.Config)
}

// TestAWrittenFileIsChecked: what is on the disk is read again before the tree gets its place.
func TestAWrittenFileIsChecked(t *testing.T) {
	f := newFixture(t)
	f.before = func(rel string) {
		if rel == "EFI/OC/empty" {
			trees, _ := filepath.Glob(filepath.Join(f.Work, "efi-*", "tree"))
			os.WriteFile(filepath.Join(trees[0], "EFI/OC/config.plist"), []byte("changed while hao wrote"), 0o644)
		}
	}
	_, err := run(t, f.Config, nil)
	var s *work.Stop
	if !errors.As(err, &s) || !strings.Contains(s.What, "did not come out") || !strings.Contains(s.Why, "EFI/OC/config.plist") {
		t.Fatalf("%v", err)
	}
	nothing(t, f.Config)
}
