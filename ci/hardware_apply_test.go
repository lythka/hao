package ci_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	coreplist "github.com/lythka/hao/core/plist"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/pyjson"
	diskimg "github.com/lythka/hao/disk/image"
	"github.com/lythka/hao/producers/inputs/hardware"
)

const (
	hwProfileFile = "../release/host-tools/oclp-hardware/profiles/mbp92.json"
	hwRecordPath  = "System/Library/CoreServices/OpenCore-Legacy-Patcher.plist"
)

func putHW(t *testing.T, base, rel string, data []byte) string {
	t.Helper()
	p := filepath.Join(base, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// hwFixture is test_hardware.py's: the real MacBookPro9,2 map with a made-up payload, and a target with each
// destination's parent, a version and a kernel.
type hwFixture struct {
	dir, artifact, system, data string
	profile                     *pyjson.Object
}

func newHWFixture(t *testing.T) *hwFixture {
	t.Helper()
	raw, err := os.ReadFile(hwProfileFile)
	if err != nil {
		t.Fatal(err)
	}
	v, err := pyjson.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	f := &hwFixture{dir: dir, artifact: filepath.Join(dir, "artifact"), system: filepath.Join(dir, "System-root"),
		data: filepath.Join(dir, "Data-root"), profile: v.(*pyjson.Object)}
	putHW(t, f.artifact, "install-map.json", raw)
	putHW(t, f.artifact, "build.json", []byte(`{"psp_custom_signature": true, "files": {}}`))
	putHW(t, f.artifact, "payload/RSRRepair", []byte("fixture RSRRepair executable"))
	for _, e := range f.profile.List("entries") {
		rel := e.(*pyjson.Object).Str("support_package_relative_path")
		src := filepath.Join(f.artifact, "payload", rel)
		switch filepath.Ext(rel) {
		case ".framework", ".bundle", ".kext":
			p := putHW(t, src, "Versions/A/payload", []byte(rel))
			sum := sha256.Sum256([]byte(e.(*pyjson.Object).Str("source_version")))
			stamp := time.Unix(1600000000+int64(binary.BigEndian.Uint32(sum[:4])>>8), 0)
			if err := os.Chtimes(p, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			if filepath.Base(rel) == "Metal.framework" {
				putHW(t, src, "Versions/A/Metal", []byte("PSP Metal shim"))
				putHW(t, src, "Versions/A/MetalOld.dylib", []byte("PSP already-renamed old Metal"))
				shared := putHW(t, src, "Versions/A/Shared", []byte("stock identical shared resource"))
				if err := os.Chtimes(shared, time.Unix(1234567891, 0), time.Unix(1234567891, 0)); err != nil {
					t.Fatal(err)
				}
				os.Symlink("A", filepath.Join(src, "Versions/Current"))
			}
		default:
			putHW(t, filepath.Dir(src), filepath.Base(src), []byte(rel))
		}
		dest := e.(*pyjson.Object).Str("destination")
		if err := os.MkdirAll(filepath.Join(f.system, filepath.Dir(dest)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	version, _ := coreplist.WritePlist(&coreplist.PlistDict{Keys: []string{"ProductVersion", "ProductBuildVersion"},
		Values: []any{"27.0", "26A428"}}, false)
	putHW(t, f.system, "System/Library/CoreServices/SystemVersion.plist", version)
	putHW(t, f.system, "System/Library/Kernels/kernel", []byte("fixture Darwin Kernel Version 27.0.0: real target identity"))
	if err := os.MkdirAll(filepath.Join(f.data, "Library/Extensions"), 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *hwFixture) apply(t *testing.T, report string) ([]byte, error) {
	t.Helper()
	art, err := os.OpenRoot(f.artifact)
	if err != nil {
		return nil, err
	}
	defer art.Close()
	sys, err := os.OpenRoot(f.system)
	if err != nil {
		return nil, err
	}
	defer sys.Close()
	data, err := os.OpenRoot(f.data)
	if err != nil {
		return nil, err
	}
	defer data.Close()
	stage := t.TempDir()
	plan, err := hardware.PlanApply(art, sys, data, stage, func() time.Time { return time.Date(2026, 12, 9, 8, 0, 0, 0, time.Local) })
	if err != nil {
		return nil, err
	}
	if err := diskimg.ApplyHardwarePlan(t.Context(), nil, art, stage, sys, data, os.Getuid(), os.Getgid(), plan); err != nil {
		return nil, err
	}
	if report != "" {
		rf, err := os.OpenFile(report, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
		if err != nil {
			return nil, err
		}
		_, werr := rf.Write(plan.Body)
		if err := errors.Join(werr, rf.Close()); err != nil {
			return nil, err
		}
	}
	return plan.Body, nil
}

func hwMode(t *testing.T, p string) fs.FileMode {
	t.Helper()
	st, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func hwPlistFile(t *testing.T, p string) *coreplist.PlistDict {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	v, _, err := coreplist.ReadPlist(raw)
	if err != nil {
		t.Fatal(err)
	}
	return v.(*coreplist.PlistDict)
}

// TestHardwareApply is test_extracted_artifact_installs_independently_and_preserves_copy_contract.
func TestHardwareApply(t *testing.T) {
	f := newHWFixture(t)
	sys := func(rel string) string { return filepath.Join(f.system, rel) }
	version, _ := os.ReadFile(sys("System/Library/CoreServices/SystemVersion.plist"))
	metal := sys("System/Library/Frameworks/Metal.framework/Versions/A")
	untouched := putHW(t, metal, "NotInPSP", []byte("unrelated GG file"))
	os.Chmod(untouched, 0o600)
	outside := putHW(t, f.dir, "shared-outside", []byte("stock identical shared resource"))
	os.Chtimes(outside, time.Unix(1234567891, 0), time.Unix(1234567891, 0))
	if err := os.Link(outside, filepath.Join(metal, "Shared")); err != nil {
		t.Fatal(err)
	}
	putHW(t, sys("System/Library/Extensions/AppleHDA.kext"), "stale-child", []byte("remove me"))
	prefs := filepath.Join(f.data, "Library/Preferences")
	global, _ := coreplist.WritePlist(&coreplist.PlistDict{Keys: []string{"Moraea_DarkMenuBar", "KeepMe"}, Values: []any{true, "stock"}}, false)
	display, _ := coreplist.WritePlist(&coreplist.PlistDict{Keys: []string{"useMetal", "useIOP"}, Values: []any{false, "unrelated"}}, true)
	putHW(t, prefs, ".GlobalPreferences.plist", global)
	putHW(t, prefs, "com.apple.CoreDisplay.plist", display)
	putHW(t, f.data, "Library/Application Support/SkyLightPlugins/old", nil)
	report := filepath.Join(f.dir, "hardware.json")
	body, err := f.apply(t, report)
	if err != nil {
		t.Fatal(err)
	}
	if written, _ := os.ReadFile(report); !bytes.Equal(written, body) {
		t.Fatal("the report file and the bytes returned differ")
	}
	var r struct {
		Installed []string
		Target    struct {
			DarwinMajor int `json:"darwin_major"`
		} `json:"actual_target"`
		Policy struct {
			DarwinMajor int `json:"darwin_major"`
		} `json:"donor_policy"`
		Cleanup struct {
			Removed     []string
			Preferences map[string][]string
		}
		Repair string `json:"rsrrepair_sha256"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		t.Fatal(err)
	}
	if len(r.Installed) != 25 || r.Target.DarwinMajor != 27 || r.Policy.DarwinMajor != 25 ||
		fmt.Sprint(r.Cleanup.Removed) != "[Library/Application Support/SkyLightPlugins]" ||
		fmt.Sprint(r.Cleanup.Preferences) != "map[.GlobalPreferences.plist:[Moraea_DarkMenuBar] com.apple.CoreDisplay.plist:[useMetal]]" ||
		r.Repair != fmt.Sprintf("%x", sha256.Sum256([]byte("fixture RSRRepair executable"))) {
		t.Fatalf("%s", body)
	}
	if now, _ := os.ReadFile(sys("System/Library/CoreServices/SystemVersion.plist")); !bytes.Equal(now, version) {
		t.Fatal("the version changed")
	}
	for rel, want := range map[string]string{"Metal": "PSP Metal shim", "MetalOld.dylib": "PSP already-renamed old Metal"} {
		if b, _ := os.ReadFile(filepath.Join(metal, rel)); string(b) != want {
			t.Fatal(rel, string(b))
		}
	}
	if l, _ := os.Readlink(filepath.Join(metal, "../Current")); l != "A" {
		t.Fatal("Versions/Current", l)
	}
	// what the merge did not bring keeps its mode; a file left as it was whose inode has other names keeps its own
	if hwMode(t, untouched) != 0o600 || hwMode(t, outside) != 0o644 || hwMode(t, filepath.Join(metal, "Shared")) != 0o644 ||
		hwMode(t, filepath.Join(metal, "Metal")) != 0o755 || hwMode(t, metal) != 0o755 {
		t.Fatal("modes after the merge")
	}
	if st, _ := os.Stat(filepath.Join(metal, "payload")); st.ModTime().Nanosecond() != 0 {
		t.Fatal("a merge keeps times to the second", st.ModTime())
	}
	kext := sys("System/Library/Extensions/AppleHDA.kext")
	if _, err := os.Lstat(filepath.Join(kext, "stale-child")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("the old kernel extension was not replaced")
	}
	if b, _ := os.ReadFile(filepath.Join(kext, "Versions/A/payload")); !strings.HasPrefix(string(b), "26.0 Beta 1/") ||
		hwMode(t, filepath.Join(kext, "Versions/A/payload")) != 0o755 || hwMode(t, kext) != 0o755 {
		t.Fatal("AppleHDA", string(b))
	}
	if b, _ := os.ReadFile(sys("System/Library/Frameworks/OpenCL.framework/Versions/A/payload")); !strings.HasPrefix(string(b), "11.6/") {
		t.Fatal("Big Sur's OpenCL goes over Monterey's", string(b))
	}
	if hwMode(t, sys("usr/libexec/wifip2pd")) != 0o755 {
		t.Fatal("a replaced file is 0755")
	}
	if _, err := os.Lstat(filepath.Join(f.data, "Library/Application Support/SkyLightPlugins")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("plug-ins left")
	}
	if d := hwPlistFile(t, filepath.Join(prefs, ".GlobalPreferences.plist")); fmt.Sprint(d.Keys, d.Values) != "[KeepMe] [stock]" {
		t.Fatal(d)
	}
	if raw, _ := os.ReadFile(filepath.Join(prefs, "com.apple.CoreDisplay.plist")); !bytes.HasPrefix(raw, []byte("bplist00")) {
		t.Fatal("a binary list stays binary")
	}
	repair := filepath.Join(f.data, "private/etc/rc.server")
	if b, _ := os.ReadFile(repair); string(b) != "fixture RSRRepair executable" || hwMode(t, repair) != 0o755 {
		t.Fatal("rc.server")
	}
	record := sys(hwRecordPath)
	d := hwPlistFile(t, record)
	if v, _ := d.Get("OS Version"); v != "27.0 (26A428)" || hwMode(t, record) != 0o644 {
		t.Fatal(v)
	}
	if v, _ := d.Get("Time Patched"); v != "2026-12-09T08:00:00" {
		t.Fatal(v)
	}
	if v, _ := d.Get("Custom Signature"); v != true {
		t.Fatal(v)
	}
	var sets []any
	for _, k := range d.Keys {
		if f.profile.Obj("patches").Has(k) {
			sets = append(sets, k)
		}
	}
	if fmt.Sprint(sets) != fmt.Sprint(f.profile.List("patchset_order")) {
		t.Fatal(sets)
	}
}

// TestHardwareCleanup is test_cleanup_uses_only_declared_target_data, with an old record in a list form too.
func TestHardwareCleanup(t *testing.T) {
	f := newHWFixture(t)
	f.profile.Set("entries", []any{})
	if err := os.WriteFile(filepath.Join(f.artifact, "install-map.json"), pyjson.Dumps(f.profile, 2, false), 0o644); err != nil {
		t.Fatal(err)
	}
	old := &coreplist.PlistDict{Keys: []string{"OpenCore Legacy Patcher", "old", "other"}, Values: []any{"v1",
		&coreplist.PlistDict{Keys: []string{"Overwrite System Volume", "Merge Data Volume"}, Values: []any{
			&coreplist.PlistDict{Keys: []string{"/System/Library/Extensions"}, Values: []any{&coreplist.PlistDict{Keys: []string{"Old.kext"}, Values: []any{"old"}}}},
			&coreplist.PlistDict{Keys: []string{"/Library/Extensions", "/Library/Frameworks"}, Values: []any{
				&coreplist.PlistArray{Items: []any{"Listed.kext", "notes.txt"}}, &coreplist.PlistArray{Items: []any{"Frame.kext"}}}}}},
		&coreplist.PlistDict{Keys: []string{"Merge System Volume"}, Values: []any{&coreplist.PlistDict{Keys: []string{"/S/Extensions"}, Values: []any{"Text.kext"}}}}}}
	raw, _ := coreplist.WritePlist(old, false)
	putHW(t, f.system, hwRecordPath, raw)
	ext := filepath.Join(f.data, "Library/Extensions")
	for _, n := range []string{"Old.kext", "Keep.kext", "Ancient.kext", "Listed.kext", "Frame.kext"} {
		if err := os.MkdirAll(filepath.Join(ext, n), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	putHW(t, ext, "Ancient2.kext", []byte("a file"))
	for _, n := range []string{"Ancient.kext", "Ancient2.kext"} {
		os.Chtimes(filepath.Join(ext, n), time.Unix(946684800, 0), time.Unix(946684800, 0))
	}
	putHW(t, f.data, "Library/Relocated Extensions/Ancient.kext/stale", nil)
	body, err := f.apply(t, "")
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Cleanup struct {
			Removed []string `json:"removed"`
		} `json:"cleanup"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	want := []string{"Library/Extensions/Old.kext", "Library/Extensions/Listed.kext"}
	if len(got.Cleanup.Removed) != 4 || fmt.Sprint(got.Cleanup.Removed[:2]) != fmt.Sprint(want) {
		t.Fatal(got.Cleanup.Removed)
	}
	for _, n := range []string{"Keep.kext", "Frame.kext"} {
		if _, err := os.Stat(filepath.Join(ext, n)); err != nil {
			t.Fatal(n, err)
		}
	}
	for _, n := range []string{"Ancient.kext", "Ancient2.kext"} {
		if _, err := os.Lstat(filepath.Join(f.data, "Library/Relocated Extensions", n)); err != nil {
			t.Fatal(n, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(f.data, "Library/Relocated Extensions/Ancient.kext/stale")); err == nil {
		t.Fatal("what was at the destination stays")
	}
}

// TestHardwareRefusals: each refusal, and what is left behind when it comes.
func TestHardwareRefusals(t *testing.T) {
	editMap := func(fn func(o *pyjson.Object)) func(t *testing.T, f *hwFixture) {
		return func(t *testing.T, f *hwFixture) {
			fn(f.profile)
			if err := os.WriteFile(filepath.Join(f.artifact, "install-map.json"), pyjson.Dumps(f.profile, 2, false), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	write := func(root func(*hwFixture) string, rel string, data []byte) func(t *testing.T, f *hwFixture) {
		return func(t *testing.T, f *hwFixture) { putHW(t, root(f), rel, data) }
	}
	sysRoot := func(f *hwFixture) string { return f.system }
	dataRoot := func(f *hwFixture) string { return f.data }
	artRoot := func(f *hwFixture) string { return f.artifact }
	record := func(v *coreplist.PlistDict) func(t *testing.T, f *hwFixture) {
		raw, _ := coreplist.WritePlist(v, false)
		return write(sysRoot, hwRecordPath, raw)
	}
	dict := func(kv ...any) *coreplist.PlistDict {
		d := &coreplist.PlistDict{}
		for i := 0; i < len(kv); i += 2 {
			d.Set(kv[i].(string), kv[i+1])
		}
		return d
	}
	installed := func(t *testing.T, f *hwFixture) bool {
		_, err := os.Stat(filepath.Join(f.system, "System/Library/Sandbox/Profiles/com.apple.mtlcompilerservice.sb"))
		return err == nil
	}
	recorded := func(t *testing.T, f *hwFixture) bool {
		_, err := os.Stat(filepath.Join(f.system, hwRecordPath))
		return err == nil
	}
	cases := []struct {
		name    string
		setup   func(t *testing.T, f *hwFixture)
		want    string
		changed bool // whether System was changed before the refusal (plan refusals leave System untouched)
	}{
		{"no map", func(t *testing.T, f *hwFixture) { os.Remove(filepath.Join(f.artifact, "install-map.json")) }, "install-map.json", false},
		{"map not JSON", write(artRoot, "install-map.json", []byte("{")), "install-map.json", false},
		{"no build record", func(t *testing.T, f *hwFixture) { os.Remove(filepath.Join(f.artifact, "build.json")) }, "build.json", false},
		{"no version", write(sysRoot, "System/Library/CoreServices/SystemVersion.plist", []byte("<plist")), "SystemVersion.plist", false},
		{"no build version", func(t *testing.T, f *hwFixture) {
			raw, _ := coreplist.WritePlist(dict("ProductVersion", "27.0"), false)
			putHW(t, f.system, "System/Library/CoreServices/SystemVersion.plist", raw)
		}, "no ProductBuildVersion", false},
		{"kernel without Darwin", write(sysRoot, "System/Library/Kernels/kernel", []byte("Darwin Kernel 27")), "target kernel has no Darwin identity", false},
		{"other Darwin", write(sysRoot, "System/Library/Kernels/kernel", []byte("Darwin Kernel Version 26.4.0")), "hardware map applies to Darwin 27", false},
		{"damaged preferences", write(dataRoot, "Library/Preferences/.GlobalPreferences.plist", []byte("bplist00 damaged")), ".GlobalPreferences.plist", false},
		{"old record not a dictionary", write(sysRoot, hwRecordPath, []byte(`<?xml version="1.0"?><plist version="1.0"><array/></plist>`)), "no dictionary", false},
		{"old record operation not a dictionary", record(dict("set", dict("Merge Data Volume", "text"))), "no dictionary", false},
		{"old record name not text", record(dict("set", dict("Merge Data Volume", dict("/Library/Extensions", &coreplist.PlistArray{Items: []any{int64(1)}})))), "no text", false},
		{"old record list in another form", record(dict("set", dict("Merge Data Volume", dict("/Library/Extensions", int64(1))))), "form OCLP does not write", false},
		{"old record names a path outside Data", record(dict("set", dict("Merge Data Volume", dict("/Library/Extensions", dict("/../../victim.kext", "1"))))), "not inside Data", false},
		{"old record names a parent", record(dict("set", dict("Merge Data Volume", dict("/Library/Extensions", dict("a/../../victim.kext", "1"))))), "not inside Data", false},
		{"dangling kext link", func(t *testing.T, f *hwFixture) {
			os.Symlink("nowhere", filepath.Join(f.data, "Library/Extensions/Gone.kext"))
		}, "Gone.kext", false},
		{"incomplete entry", editMap(func(o *pyjson.Object) {
			o.List("entries")[3].(*pyjson.Object).Del("destination")
		}), "entry 3 is incomplete", false},
		{"parent missing", func(t *testing.T, f *hwFixture) {
			os.RemoveAll(filepath.Join(f.system, "System/Library/PrivateFrameworks/VFX.framework"))
		}, "hardware destination parent missing: ", false},
		{"folder where a file goes", func(t *testing.T, f *hwFixture) {
			putHW(t, f.system, "usr/libexec/wifip2pd/inside", nil)
		}, "is a directory", true},
		{"missing source", editMap(func(o *pyjson.Object) {
			o.List("entries")[4].(*pyjson.Object).Set("support_package_relative_path", "26.0-3802/nothing/default.metallib")
		}), "Source file not found", true},
		{"missing merge source", func(t *testing.T, f *hwFixture) {
			os.RemoveAll(filepath.Join(f.artifact, "payload/13.6-25"))
		}, "rsync", true},
		{"merge puts a file where a folder is", func(t *testing.T, f *hwFixture) {
			putHW(t, f.system, "System/Library/Frameworks/Metal.framework/Versions/A/MetalOld.dylib/inside", nil)
		}, "in place of the folder", true},
		{"a pipe in the payload", func(t *testing.T, f *hwFixture) {
			syscall.Mkfifo(filepath.Join(f.artifact, "payload/11.7.10/System/Library/Extensions/AppleIntelIVBVA.bundle/pipe"), 0o644)
		}, "not a file, folder or link", true},
		{"rc.server is a folder", write(dataRoot, "private/etc/rc.server/inside", nil), "is a folder", true},
		{"no OCLP version", editMap(func(o *pyjson.Object) { o.Del("oclp_version") }), "no OCLP or PatcherSupportPkg version", false},
		{"no patch sets", editMap(func(o *pyjson.Object) { o.Del("patches") }), "no patch sets", false},
		{"a null in the record", editMap(func(o *pyjson.Object) { o.Obj("donor_policy").Set("build", nil) }), "cannot be in a property list", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newHWFixture(t)
			victim := putHW(t, f.dir, "victim.kext/keep", []byte("outside"))
			c.setup(t, f)
			_, err := f.apply(t, filepath.Join(f.dir, "hardware.json"))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
			if installed(t, f) != c.changed {
				t.Fatalf("the first entry installed: %v", !c.changed)
			}
			if _, err := os.Stat(victim); err != nil {
				t.Fatal("a file outside Data went", err)
			}
			if _, err := os.Lstat(filepath.Join(f.dir, "hardware.json")); err == nil {
				t.Fatal("a report after a refusal")
			}
		})
	}
	t.Run("missing source after the old file is gone", func(t *testing.T) {
		f := newHWFixture(t)
		putHW(t, f.system, "System/Library/PrivateFrameworks/Tungsten.framework/Versions/A/Resources/default.metallib", []byte("stock"))
		editMap(func(o *pyjson.Object) {
			o.List("entries")[4].(*pyjson.Object).Set("support_package_relative_path", "26.0-3802/nothing/default.metallib")
		})(t, f)
		if _, err := f.apply(t, ""); err == nil {
			t.Fatal("applied")
		}
		// OCLP's files.py removes the file it replaces before it looks for the new one
		if _, err := os.Lstat(filepath.Join(f.system, "System/Library/PrivateFrameworks/Tungsten.framework/Versions/A/Resources/default.metallib")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	})
	t.Run("report there", func(t *testing.T) {
		f := newHWFixture(t)
		report := putHW(t, f.dir, "hardware.json", []byte("earlier"))
		if _, err := f.apply(t, report); !errors.Is(err, fs.ErrExist) {
			t.Fatal(err)
		}
		// OCLP's tool opens its report last: everything is applied
		if !recorded(t, f) || !installed(t, f) {
			t.Fatal("not applied before the report")
		}
		if b, _ := os.ReadFile(report); string(b) != "earlier" {
			t.Fatal("the report was replaced")
		}
	})
	t.Run("the booted root", func(t *testing.T) {
		top, err := os.OpenRoot("/")
		if err != nil {
			t.Fatal(err)
		}
		defer top.Close()
		f := newHWFixture(t)
		art, _ := os.OpenRoot(f.artifact)
		defer art.Close()
		other, _ := os.OpenRoot(f.data)
		defer other.Close()
		for _, pair := range [][2]*os.Root{{top, other}, {other, top}} {
			if err := diskimg.ApplyHardwarePlan(t.Context(), nil, art, t.TempDir(), pair[0], pair[1], os.Getuid(), os.Getgid(), &producer.HardwareApplyPlan{}); err == nil || !strings.Contains(err.Error(), "refusing the booted root") {
				t.Fatal(err)
			}
		}
	})
}

// TestRealHardwareApply applies a real overlay to scratch roots via the production PlanApply + ApplyHardwarePlan path.
func TestRealHardwareApply(t *testing.T) {
	artifact := os.Getenv("HAO_HW_ARTIFACT")
	if artifact == "" {
		t.Skip("HAO_HW_ARTIFACT is not set")
	}
	art, err := os.OpenRoot(artifact)
	if err != nil {
		t.Fatal(err)
	}
	defer art.Close()
	system, err := os.OpenRoot(os.Getenv("HAO_HW_SYSTEM"))
	if err != nil {
		t.Fatal(err)
	}
	defer system.Close()
	data, err := os.OpenRoot(os.Getenv("HAO_HW_DATA"))
	if err != nil {
		t.Fatal(err)
	}
	defer data.Close()
	stage := t.TempDir()
	plan, err := hardware.PlanApply(art, system, data, stage, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := diskimg.ApplyHardwarePlan(t.Context(), nil, art, stage, system, data, os.Getuid(), os.Getgid(), plan); err != nil {
		t.Fatal(err)
	}
	if report := os.Getenv("HAO_HW_REPORT"); report != "" {
		rf, err := os.OpenFile(report, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
		if err != nil {
			t.Fatal(err)
		}
		_, werr := rf.Write(plan.Body)
		if err := errors.Join(werr, rf.Close()); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("%s", plan.Body)
}


func TestHardwareApplyRemoveSystemVolume(t *testing.T) {
	f := newHWFixture(t)
	entries := append([]any{}, f.profile.List("entries")...)
	entries = append(entries,
		pyjson.New().Set("patch", "Non-Metal Cleanup").Set("operation", "Remove System Volume").
			Set("destination", "/System/Library/Extensions/IncompatibleMetal.kext"),
		pyjson.New().Set("patch", "Non-Metal Cleanup").Set("operation", "Remove System Volume").
			Set("destination", "/System/Library/Extensions/AlreadyAbsent.kext"),
	)
	f.profile.Set("entries", entries)
	putHW(t, f.artifact, "install-map.json", append(pyjson.Dumps(f.profile, 2, false), '\n'))
	victim := filepath.Join(f.system, "System/Library/Extensions/IncompatibleMetal.kext")
	putHW(t, victim, "Contents/Info.plist", []byte("remove me"))

	body, err := f.apply(t, "")
	if err != nil {
		t.Fatalf("apply with Remove System Volume failed: %v", err)
	}
	var got struct {
		Installed []string `json:"installed"`
		Removed   []string `json:"removed"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Installed) != 25 || len(got.Removed) != 1 || got.Removed[0] != "/System/Library/Extensions/IncompatibleMetal.kext" {
		t.Fatalf("unexpected report: installed=%d removed=%v", len(got.Installed), got.Removed)
	}
	if _, err := os.Lstat(victim); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected victim kext removed, got err=%v", err)
	}
}
