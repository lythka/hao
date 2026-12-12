package oclp

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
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

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/producers/inputs/apple27"
)

const repository = "../../.."

func python(t *testing.T, code string, args ...string) string {
	t.Helper()
	p, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	out, err := exec.Command(p, append([]string{"-I", "-B", "-c", code}, args...)...).Output()
	if err != nil {
		t.Fatalf("python: %v %s", err, err.(*exec.ExitError).Stderr)
	}
	return string(out)
}

func put(t *testing.T, name string, b []byte, mode fs.FileMode) string {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(name), 0o755), os.WriteFile(name, b, 0o644), os.Chmod(name, mode)); err != nil {
		t.Fatal(err)
	}
	return name
}

const imageBytes = "a PatcherSupportPkg image, for the test"

// archive is a source archive with FILES; the repair program has the mode OpenCore Legacy Patcher's archive gives it.
func archive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		h := &tar.Header{Name: name, Mode: 0o775, Size: int64(len(files[name])), ModTime: time.Unix(1700000000, 0), Typeflag: tar.TypeReg}
		if target, ok := strings.CutPrefix(files[name], "link:"); ok {
			h.Typeflag, h.Linkname, h.Size = tar.TypeSymlink, target, 0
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

func sumOf(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

// fixture is the step in small.
type fixture struct {
	Config
	psp     string   // PatcherSupportPkg's files, as its attached image gives them
	options []string // what the image was attached with
}

// newConfig is the step on a small PatcherSupportPkg, with a hao tree of its own whose row has the checksum SUM.
func newConfig(t *testing.T, sum string) *fixture {
	t.Helper()
	top := t.TempDir()
	at := func(p string) string { return filepath.Join(top, p) }
	if sum == "" {
		sum = strings.Repeat("0", 64)
	}
	put(t, at("release/release-classes.json"), []byte("{}"), 0o644)
	put(t, at("release/assemblies/a.json"), []byte(`{"golden_build": "27G", "donor_build": "26T"}`), 0o644)
	put(t, at("release/inputs/golden/27G/none"), []byte("- none\n"), 0o644)
	put(t, at("release/inputs/common/none"), []byte("- none\n"), 0o644)
	put(t, at("release/inputs/26T/"+Row), []byte("# hash: without build.json  # the record\n"+sum+" store/rows/hardware\n"), 0o644)

	put(t, at(unit+"/oclp-hardware"), []byte("#!/usr/bin/env python3\n"), 0o700)
	put(t, at(unit+"/LICENSE.txt"), []byte("a licence\n"), 0o600)
	put(t, at(unit+"/README.md"), []byte("not in the row\n"), 0o644)
	put(t, at(unit+"/lib/installer.py"), []byte("pass\n"), 0o600)
	put(t, at(unit+"/lib/__pycache__/installer.pyc"), []byte("compiled"), 0o644)
	entry := func(p string) map[string]any {
		return map[string]any{"support_package_relative_path": p, "destination": "/" + p, "operation": "Overwrite System Volume"}
	}
	profile, _ := json.Marshal(map[string]any{"source_commit": "c1", "psp_sha256": sumOf([]byte(imageBytes)), "comment": "für é",
		"donor_policy": map[string]any{"darwin_major": 25}, "patches": map[string]any{},
		"entries": []any{entry("13/Frameworks/Old.framework"), entry("11/one.metallib"), entry("13/Frameworks/Old.framework")}})
	put(t, at(unit+"/profiles/mbp92.json"), profile, 0o644)

	f := &fixture{psp: at("psp")}
	put(t, at("psp/.signed"), nil, 0o644)
	put(t, at("psp/11/one.metallib"), []byte("a library"), 0o644)
	put(t, at("psp/11/other.metallib"), []byte("not selected"), 0o644)
	put(t, at("psp/13/Frameworks/Old.framework/Versions/A/Old"), []byte("old code"), 0o555)
	if err := errors.Join(os.Symlink("A", at("psp/13/Frameworks/Old.framework/Versions/Current")), os.Chmod(at("psp/13/Frameworks/Old.framework/Versions"), 0o775),
		os.Mkdir(at("work"), 0o755)); err != nil {
		t.Fatal(err)
	}
	source := archive(t, map[string]string{"payloads/Tools/RSRRepair": "repairs", "payloads/Tools/other": "other", "LICENSE.txt": "theirs"})
	store, err := artifact.OpenPinStore(top, "a")
	if err != nil {
		t.Fatal(err)
	}
	f.Config = Config{Top: top, Store: store, Image: put(t, at("psp.dmg"), []byte(imageBytes), 0o644), ImagePin: apple27.Pin{SHA256: sumOf([]byte(imageBytes))},
		Source: put(t, at("source.tar"), source, 0o644), SourcePin: apple27.Pin{SHA256: sumOf(source)}, Work: at("work"), Commit: "c0"}
	f.mounted = func(ctx context.Context, _ *work.Report, _, image string, fn func(*os.Root) error, options ...string) error {
		if image != f.Image {
			return fmt.Errorf("attached %s", image)
		}
		f.options = options
		root, err := os.OpenRoot(f.psp)
		if err != nil {
			return err
		}
		defer root.Close()
		return fn(root)
	}
	return f
}

// run runs the step and gives its events to SEE.
func run(t *testing.T, c Config, see func(work.Event, func())) (work.End, error) {
	t.Helper()
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	stop := func() { cancel(work.ErrStopped) }
	id := work.StepID("make:" + Row)
	cap, err := work.RunStepWith(ctx, id, func(e work.Event) {
		if see != nil {
			see(e, stop)
		}
	}, func(ctx context.Context, rep *work.Report) error { return Make(ctx, rep, c) })
	return cap.LastEnd, err
}

func fileThere(p string) bool { _, err := os.Lstat(p); return err == nil }

// nothing refuses anything left of a run that did not end well.
func nothing(t *testing.T, c Config) {
	t.Helper()
	left, err := os.ReadDir(c.Work)
	if err != nil || len(left) > 0 {
		t.Errorf("left in the work folder: %v %v", left, err)
	}
	if fileThere(filepath.Join(c.Top, "store")) {
		t.Error("a row was put in place")
	}
}

// rowSum is the sha256 hao's rows give a folder, as the Python says it.
func rowSum(t *testing.T, p string) string {
	return strings.TrimSpace(python(t, `import sys
sys.path.insert(0, sys.argv[1])
import lock
print(lock.row_sha256(sys.argv[2], None, ('build.json',)))`, filepath.Join(repository, "release"), p))
}

var (
	learnt sync.Mutex
	pin    string
)

// learn makes the row once against a checksum that cannot be, which is refused, and gives the one it has.
func learn(t *testing.T) string {
	t.Helper()
	learnt.Lock()
	defer learnt.Unlock()
	if pin != "" {
		return pin
	}
	f := newConfig(t, "")
	f.staged = func(r artifact.RowHandle) { pin = rowSum(t, r.Path()) }
	end, err := run(t, f.Config, nil)
	var s *work.Stop
	if end.State != work.Failed || !errors.As(err, &s) || !strings.Contains(s.What, "did not come out") {
		t.Fatalf("a row with another checksum: %v %v", end.State, err)
	}
	nothing(t, f.Config)
	if len(pin) != 64 {
		t.Fatal(pin)
	}
	return pin
}

func TestTheRowInSmall(t *testing.T) {
	f := newConfig(t, learn(t))
	old := syscall.Umask(0o077) // the checksum covers modes: a person's umask must not change them
	end, err := run(t, f.Config, func(e work.Event, _ func()) {
		if p, ok := e.(work.Progress); ok && p.Done > p.Total {
			t.Errorf("%s: %d of %d", p.Phase, p.Done, p.Total)
		}
	})
	syscall.Umask(old)
	if err != nil || end.State != work.Done {
		t.Fatalf("%v %v", end.State, errors.Unwrap(err))
	}
	if left, _ := os.ReadDir(f.Work); len(left) > 0 {
		t.Errorf("left in the work folder: %v", left)
	}
	if want := []string{"-owners", "on", "-passphrase", "password"}; !slices.Equal(f.options, want) {
		t.Errorf("attached with %v", f.options)
	}
	row := filepath.Join(f.Top, "store/rows/hardware")
	var got []string
	err = filepath.WalkDir(row, func(name string, d fs.DirEntry, err error) error {
		if err != nil || name == row {
			return err
		}
		st, _ := d.Info()
		rel, _ := filepath.Rel(row, name)
		got = append(got, fmt.Sprintf("%s %v", rel, st.Mode()))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"build.json -rw-r--r--", "install-map.json -rw-r--r--",
		"install-tools drwxr-xr-x", "install-tools/LICENSE.txt -rw-r--r--", "install-tools/apply -rwxr-xr-x",
		"install-tools/lib drwxr-xr-x", "install-tools/lib/installer.py -rw-r--r--",
		"payload drwxr-xr-x", "payload/11 drwxr-xr-x", "payload/11/one.metallib -rw-r--r--",
		"payload/13 drwxr-xr-x", "payload/13/Frameworks drwxr-xr-x", "payload/13/Frameworks/Old.framework drwxr-xr-x",
		"payload/13/Frameworks/Old.framework/Versions drwxrwxr-x", "payload/13/Frameworks/Old.framework/Versions/A drwxr-xr-x",
		"payload/13/Frameworks/Old.framework/Versions/A/Old -r-xr-xr-x", "payload/13/Frameworks/Old.framework/Versions/Current Lrwxr-xr-x",
		"payload/RSRRepair -rwxr-xr-x",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the row holds\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if st, err := os.Stat(filepath.Join(row, "payload/RSRRepair")); err != nil || st.ModTime().Unix() != 1700000000 {
		t.Errorf("the repair program's time: %v %v", st, err)
	}
	profile, _ := os.ReadFile(filepath.Join(f.Top, unit, "profiles/mbp92.json"))
	text, _ := os.ReadFile(filepath.Join(row, "install-map.json"))
	if want := python(t, "import json, sys; print(json.dumps(json.loads(sys.argv[1]), indent=2))", string(profile)); string(text) != want {
		t.Errorf("the map is\n%s\nwant\n%s", text, want)
	}

	var rec struct {
		Commit string `json:"commit"`
		Signed bool   `json:"psp_custom_signature"`
		OCLP   string `json:"oclp_source_commit"`
		Policy struct {
			Major int `json:"darwin_major"`
		} `json:"donor_policy"`
		Sources map[string]string `json:"source_files"`
		Inputs  struct {
			Image, Repair struct{ SHA256 string }
		}
		Files map[string]struct {
			Type, Target, SHA256 string
			Mode                 uint32
		}
	}
	b, err := os.ReadFile(filepath.Join(row, "build.json"))
	if err == nil {
		err = json.Unmarshal(bytes.ReplaceAll(bytes.ReplaceAll(b, []byte(`"psp_archive"`), []byte(`"image"`)), []byte(`"rsr_repair"`), []byte(`"repair"`)), &rec)
	}
	if err != nil {
		t.Fatal(err)
	}
	if rec.Commit != "c0" || !rec.Signed || rec.OCLP != "c1" || rec.Policy.Major != 25 || rec.Inputs.Image.SHA256 != f.ImagePin.SHA256 ||
		rec.Inputs.Repair.SHA256 != sumOf([]byte("repairs")) {
		t.Errorf("the record: %s", b)
	}
	if rec.Sources["lib/installer.py"] != sumOf([]byte("pass\n")) || len(rec.Sources) != 5 {
		t.Errorf("the record's sources: %v", rec.Sources)
	}
	if len(rec.Files) != 8 || rec.Files["payload/RSRRepair"].Mode != 0o755 || rec.Files["payload/11/one.metallib"].SHA256 != sumOf([]byte("a library")) ||
		rec.Files["payload/13/Frameworks/Old.framework/Versions/Current"].Target != "A" {
		t.Errorf("the record's files: %v", rec.Files)
	}

	// a second run keeps it, and reads nothing but the row
	f.Image, f.Source = "/nowhere", "/nowhere"
	if end, err := run(t, f.Config, nil); err != nil || end.State != work.Kept {
		t.Fatalf("%v %v", end.State, err)
	}
}

func TestWhatIsRefused(t *testing.T) {
	other := func(t *testing.T, f *fixture, files map[string]string) {
		b := archive(t, files)
		put(t, f.Source, b, 0o644)
		f.SourcePin.SHA256 = sumOf(b)
	}
	profile := func(t *testing.T, f *fixture, old, new string) {
		file := filepath.Join(f.Top, unit, "profiles/mbp92.json")
		b, _ := os.ReadFile(file)
		put(t, file, bytes.Replace(b, []byte(old), []byte(new), 1), 0o644)
	}
	for name, c := range map[string]struct {
		change func(*testing.T, *fixture)
		says   string
	}{
		"another image": {func(t *testing.T, f *fixture) { put(t, f.Image, []byte("another"), 0o644) }, "PatcherSupportPkg's image cannot be used: it is not the file"},
		"an image the map is not for": {func(t *testing.T, f *fixture) {
			put(t, f.Image, []byte("another"), 0o644)
			f.ImagePin.SHA256 = sumOf([]byte("another"))
		}, "PatcherSupportPkg's image cannot be used: it is not the file"},
		"an image the release does not name":  {func(_ *testing.T, f *fixture) { f.ImagePin.SHA256 = strings.Repeat("1", 64) }, "it is not the file this release names"},
		"no image":                            {func(_ *testing.T, f *fixture) { f.Image = "/nowhere" }, "could not be opened"},
		"another source":                      {func(_ *testing.T, f *fixture) { f.SourcePin.SHA256 = strings.Repeat("1", 64) }, "Patcher's source cannot be used: it is not the file"},
		"a source that is no archive":         {func(t *testing.T, f *fixture) { put(t, f.Source, bytes.Repeat([]byte("x"), 2000), 0o644) }, "could not be read"},
		"a source without the repair program": {func(t *testing.T, f *fixture) { other(t, f, map[string]string{"payloads/Tools/other": "x"}) }, "has no payloads/Tools/RSRRepair"},
		"a repair program that is a link":     {func(t *testing.T, f *fixture) { other(t, f, map[string]string{repair: "link:/bin/sh"}) }, "not one plain file"},
		"an image that does not open": {func(_ *testing.T, f *fixture) {
			f.mounted = func(context.Context, *work.Report, string, string, func(*os.Root) error, ...string) error {
				return apple27.Failed("an image could not be opened", errors.New("hdiutil: attach failed - Resource busy"))
			}
		}, "PatcherSupportPkg's image could not be opened: hdiutil: attach failed - Resource busy"},
		"a file PatcherSupportPkg lacks": {func(t *testing.T, f *fixture) { os.Remove(filepath.Join(f.psp, "11/one.metallib")) }, "lacks something hao needs: 11/one.metallib"},
		"a map that leaves PatcherSupportPkg": {func(t *testing.T, f *fixture) {
			profile(t, f, `"support_package_relative_path":"11/one.metallib"`, `"support_package_relative_path":"../psp.dmg"`)
		}, "not a path inside"},
		"a map with a fraction":    {func(t *testing.T, f *fixture) { profile(t, f, `"darwin_major":25`, `"darwin_major":25.5`) }, "25.5 is not written"},
		"no map":                   {func(t *testing.T, f *fixture) { os.Remove(filepath.Join(f.Top, unit, "profiles/mbp92.json")) }, "the hardware map"},
		"no program to install it": {func(t *testing.T, f *fixture) { os.Remove(filepath.Join(f.Top, unit, "oclp-hardware")) }, "oclp-hardware/oclp-hardware"},
		"a copy that fails": {func(t *testing.T, f *fixture) {
			os.Chmod(filepath.Join(f.psp, "13/Frameworks/Old.framework/Versions/A/Old"), 0)
		}, "ditto 13/Frameworks/Old.framework"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newConfig(t, "")
			c.change(t, f)
			end, err := run(t, f.Config, nil)
			var s *work.Stop
			if end.State != work.Failed || !errors.As(err, &s) || len(s.Do) == 0 {
				t.Fatalf("%v %#v", end.State, err)
			}
			if text := fmt.Sprint(s, s.Err); !strings.Contains(text, c.says) {
				t.Errorf("it says %q", text)
			}
			nothing(t, f.Config)
		})
	}
}

// What is at the row's place and is not the row stays: the Python refuses to make the row over it, too.
func TestSomethingElseAtTheRowsPlace(t *testing.T) {
	f := newConfig(t, "")
	theirs := put(t, filepath.Join(f.Top, "store/rows/hardware/payload/theirs"), []byte("theirs"), 0o644)
	end, err := run(t, f.Config, nil)
	var s *work.Stop
	if end.State != work.Failed || !errors.As(err, &s) || !strings.Contains(s.What, "in the way") || !strings.Contains(s.Do[0], "store/rows/hardware") {
		t.Fatalf("%v %v", end.State, err)
	}
	if b, err := os.ReadFile(theirs); err != nil || string(b) != "theirs" {
		t.Errorf("their file: %q %v", b, err)
	}
	if left, _ := os.ReadDir(f.Work); len(left) > 0 {
		t.Errorf("left in the work folder: %v", left)
	}
}

// The person stops the job while the image is attached: the step ends soon and leaves nothing.
func TestStopped(t *testing.T) {
	f := newConfig(t, "")
	mounted, up := f.mounted, make(chan struct{})
	f.mounted = func(ctx context.Context, rep *work.Report, dir, image string, fn func(*os.Root) error, options ...string) error {
		return mounted(ctx, rep, dir, image, func(root *os.Root) error {
			close(up)
			<-ctx.Done()
			return fn(root)
		}, options...)
	}
	id := work.StepID("make:" + Row)
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	done := make(chan error, 1)
	go func() {
		_, err := work.RunStep(ctx, id, func(ctx context.Context, rep *work.Report) error { return Make(ctx, rep, f.Config) })
		done <- err
	}()
	<-up
	cancel(work.ErrStopped)
	if err := <-done; !errors.Is(err, work.ErrStopped) {
		t.Fatal(err)
	}
	nothing(t, f.Config)
}

func TestPythonJSON(t *testing.T) {
	for in, want := range map[string]string{
		`{"b":1,"a":[true,false,null,-7,0],"e":{},"l":[],"s":"a\"b\\c\n\t/<>&"}`: "{\n  \"b\": 1,\n  \"a\": [\n    true,\n    false,\n    null,\n    -7,\n    0\n  ],\n  \"e\": {},\n  \"l\": [],\n  \"s\": \"a\\\"b\\\\c\\n\\t/<>&\"\n}\n",
		`"é\u0001\u007f😀"`: "\"\\u00e9\\u0001\\u007f\\ud83d\\ude00\"\n",
		` [ [ ] ] `:        "[\n  []\n]\n",
	} {
		got, err := pythonJSON([]byte(in))
		if err != nil || string(got) != want {
			t.Errorf("%s: %q %v, want %q", in, got, err, want)
		}
	}
	for _, in := range []string{`1.0`, `1e3`, `-0`, `{"a":1,"a":2}`, `{} {}`, `{`, ``} {
		if got, err := pythonJSON([]byte(in)); err == nil {
			t.Errorf("%s is written as %q", in, got)
		}
	}
}

// The maps in the hao tree come out as the Python writes them.
func TestPythonJSONOfTheMaps(t *testing.T) {
	names, err := filepath.Glob(filepath.Join(repository, unit, "profiles/*.json"))
	if err != nil || len(names) == 0 {
		t.Fatal(names, err)
	}
	for _, name := range append(names, filepath.Join(repository, unit, "models.json")) {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pythonJSON(b)
		want := python(t, "import json, sys; print(json.dumps(json.loads(open(sys.argv[1]).read()), indent=2))", name)
		if err != nil || string(got) != want {
			t.Errorf("%s is not written as the Python writes it: %v", name, err)
		}
	}
}

func TestCustomProfileAndTraversalRefusal(t *testing.T) {
	pin := learn(t)
	f := newConfig(t, pin)
	orig := filepath.Join(f.Top, unit, "profiles", "mbp92.json")
	custom := filepath.Join(f.Top, unit, "profiles", "synthetic99.json")
	data, err := os.ReadFile(orig)
	if err != nil {
		t.Fatal(err)
	}
	put(t, custom, data, 0o644)
	if err := os.Remove(orig); err != nil {
		t.Fatal(err)
	}
	f.Profile = "synthetic99"
	if end, err := run(t, f.Config, nil); err != nil || end.State != work.Done {
		t.Fatalf("custom profile failed: %v %v", end.State, err)
	}

	// Path traversal in Profile name must be refused.
	f2 := newConfig(t, pin)
	f2.Profile = "../evil"
	if _, err := run(t, f2.Config, nil); err == nil || !strings.Contains(err.Error(), "invalid OCLP hardware profile") {
		t.Fatalf("expected traversal refusal, got %v", err)
	}
}
