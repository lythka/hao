package write

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"howett.net/plist"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
)

const testStep work.StepID = "test"

// step runs FN as the one step of a job and returns its error and what the job said.
func step(t *testing.T, fn func(context.Context, *work.Report) error) (error, *work.Board) {
	t.Helper()
	return stepIn(t, context.Background(), fn)
}

func stepIn(t *testing.T, ctx context.Context, fn func(context.Context, *work.Report) error) (error, *work.Board) {
	t.Helper()
	var got error
	plan := work.Plan{Layers: []work.Layer{{ID: "l"}}, Steps: []work.Step{{ID: testStep, Layer: "l", Weight: 1}}}
	j := work.Begin(ctx, plan, func(r *work.Run) error {
		got = r.Step(testStep, fn)
		return got
	})
	b := &work.Board{}
	for events := range j.Events() {
		for _, e := range events {
			b.Apply(e)
		}
	}
	_ = j.Wait()
	return got, b
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%v (%v)", err, errors.Unwrap(err))
	}
}

func get[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T { t.Helper(); must(t, err); return v }
}

// fixture is stick tests' drive: three plain folders as its volumes, a small kit, and a checkout of hao.
type fixture struct {
	t                            *testing.T
	dir, recovery, esp, kit, hao string
	vols                         work.Volumes
	info                         map[string]map[string]string // mount → what diskutil says
	asked                        int
	engine.System                // git
}

func (f *fixture) Run(ctx context.Context, argv ...string) ([]byte, error) {
	if argv[0] != "diskutil" {
		return f.System.Run(ctx, argv...)
	}
	f.asked++
	return plist.Marshal(f.info[argv[len(argv)-1]], plist.XMLFormat)
}

func (f *fixture) path(parts ...string) string {
	return filepath.Join(append([]string{f.dir}, parts...)...)
}

func (f *fixture) write(name, data string) string {
	f.t.Helper()
	p := f.path(name)
	must(f.t, os.MkdirAll(filepath.Dir(p), 0o755))
	must(f.t, os.WriteFile(p, []byte(data), 0o644))
	return p
}

func (f *fixture) read(p string) string {
	f.t.Helper()
	return string(get[[]byte](f.t)(os.ReadFile(p)))
}

func config(generic bool) map[string]any {
	c := map[string]any{
		"Misc": map[string]any{"Security": map[string]any{"DmgLoading": "Signed", "ScanPolicy": 0x10F0103},
			"Boot":  map[string]any{"LauncherOption": "Full", "HideAuxiliary": true},
			"Tools": []any{map[string]any{"Name": "OpenShell.efi", "Enabled": true, "Auxiliary": true, "Comment": `a "quoted" <name> & 'more'`}}},
		"UEFI": map[string]any{"Quirks": map[string]any{"RequestBootVarRouting": true},
			"Drivers": []any{map[string]any{"Path": "OpenCanopy.efi", "Enabled": true}, map[string]any{"Path": "ResetNvramEntry.efi", "Enabled": true}}},
		"Kernel": map[string]any{"Add": []any{map[string]any{"BundlePath": "Lilu.kext", "Enabled": true},
			map[string]any{"BundlePath": "AutoPkgInstaller.kext", "Enabled": true}}, "Patch": []any{}},
		"NVRAM": map[string]any{"Add": map[string]any{nvBoot: map[string]any{"boot-args": "keepsyms=1 -lilubetaall"},
			nvPatch: map[string]any{"revpatch": "sbvmm,asset"},
			nvIAS:   map[string]any{"IASInstallPhaseList": []byte("x"), "DefaultBackgroundColor": make([]byte, 4)}},
			"Delete": map[string]any{nvIAS: []any{"IASInstallPhaseList", "DefaultBackgroundColor"}}},
		"DeviceProperties": map[string]any{"Add": map[string]any{}, "Long": bytes.Repeat([]byte{7}, 200), "Empty": []byte{}, "None": []any{}},
	}
	if generic {
		k := c["Kernel"].(map[string]any)
		k["Add"] = append(k["Add"].([]any), map[string]any{"BundlePath": "VirtualSMC.kext", "Enabled": true})
		c["NVRAM"].(map[string]any)["Add"].(map[string]any)[nvBoot].(map[string]any)["boot-args"] = "-v keepsyms=1 -no_compat_check debug=0x100"
		c["PlatformInfo"] = map[string]any{"Generic": map[string]any{"SystemProductName": "MacBookPro9,2", "SystemSerialNumber": "",
			"MLB": "", "SystemUUID": "", "ROM": make([]byte, 6)}}
	}
	return c
}

func tarOf(t *testing.T, p string, files ...string) string {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for i := 0; i < len(files); i += 2 {
		must(t, w.WriteHeader(&tar.Header{Name: files[i], Size: int64(len(files[i+1])), Mode: 0o644, Typeflag: tar.TypeReg}))
		_, err := io.WriteString(w, files[i+1])
		must(t, err)
	}
	must(t, w.Close())
	must(t, os.WriteFile(p, b.Bytes(), 0o644))
	return p
}

func xml(t *testing.T, v any) string {
	t.Helper()
	return string(get[[]byte](t)(patch.WritePlist(v, false)))
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	old := dedupeBytes
	dedupeBytes = 1024
	t.Cleanup(func() { dedupeBytes = old })
	dir := get[string](t)(filepath.EvalSymlinks(t.TempDir()))
	f := &fixture{t: t, dir: dir, info: map[string]map[string]string{}}
	f.recovery = f.write("BaseSystem-x86_64.dmg", strings.Repeat("koly", 1000))
	f.esp = tarOf(t, f.path("esp.tar"), "EFI/OC/OpenCore.efi", "MZ opencore", "EFI/OC/.contentFlavour", "OCLP",
		"EFI/OC/Kexts/Lilu.kext/Contents/Info.plist", "<plist/>", "./EFI/OC/config.plist", xml(t, config(false)),
		"System/Library/CoreServices/boot.efi", "boot", "../outside", "x", "/absolute", "x")
	f.kit, f.hao = f.path("kit"), f.path("checkout")
	for name, data := range map[string]string{"kit.json": `{"schema": 1}`, "py-x86_64/bin/python3.12": "#!py", "patches.txt": "",
		"hooks/02-userspace/inputs/u/filesystem.dmg": strings.Repeat("U", 2048), "hooks/15-identities/inputs/u/filesystem.dmg": strings.Repeat("U", 2048),
		"hooks/15-identities/inputs/u/other.dmg": strings.Repeat("V", 2048), "cryptex-cache/key.json": "{}",
		"cryptex-cache/in/abc/os.dmg": strings.Repeat("C", 4096), ".DS_Store": "x", "._junk": "x", "a/__pycache__/x.pyc": "x"} {
		f.write("kit/"+name, data)
	}
	must(t, os.Chmod(f.path("kit/py-x86_64/bin/python3.12"), 0o775))
	must(t, os.Symlink("python3.12", f.path("kit/py-x86_64/bin/python3")))
	for _, name := range []string{"tools/hao/hao", "pipeline/lock.py", "store/inputs/huge", "tools/hao/src/__pycache__/x.pyc", "notes.md",
		"pipeline/composed/mini/targets/mini.json", "pipeline/composed/mini/note.txt", "tools/hao/data/candidate-keys.pub"} {
		f.write("checkout/"+name, name)
	}
	f.write("checkout/.gitignore", "store\nnotes.md\n__pycache__\npipeline/composed\ncandidate-keys.pub\n")
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}} {
		get[[]byte](t)(f.System.Run(t.Context(), append([]string{"git", "-C", f.hao}, args...)...))
	}
	f.vols = f.volumes("Volumes")
	return f
}

// volumes are three empty folders that answer as the mounted volumes of disk4.
func (f *fixture) volumes(top string) work.Volumes {
	at := func(name, dev string) work.Volume {
		v := work.Volume{Device: dev, Mount: f.path(top, name), UUID: "UUID-" + dev}
		must(f.t, os.MkdirAll(v.Mount, 0o755))
		f.info[v.Mount] = map[string]string{"DeviceIdentifier": dev, "ParentWholeDisk": "disk4", "VolumeUUID": v.UUID}
		return v
	}
	return work.Volumes{EFI: at("EFI", "disk4s1"), Boot: at("HAOBOOT", "disk4s2"), Kit: at("HAO", "disk4s3")}
}

func (f *fixture) open() *Drive {
	f.t.Helper()
	d := get[*Drive](f.t)(Open(f.t.Context(), f, "disk4", f.vols))
	f.t.Cleanup(func() { d.Close() })
	return d
}

func (f *fixture) kitOf() Kit {
	return Kit{Staged: f.kit, Hao: f.hao, Record: Record{Created: "2026-12-08T10:00:00", Model: "MacBookPro9,2", Assembly: "mbp92-26B131"}}
}

// written makes a whole drive and returns where HAO is.
func (f *fixture) written(b Boot, k Kit) string {
	f.t.Helper()
	d := f.open()
	err, _ := step(f.t, func(ctx context.Context, rep *work.Report) error { return d.WriteBoot(ctx, rep, b) })
	must(f.t, err)
	err, _ = step(f.t, func(ctx context.Context, rep *work.Report) error { return d.WriteKit(ctx, rep, k) })
	must(f.t, err)
	err, _ = step(f.t, d.Verify)
	must(f.t, err)
	return f.vols.Kit.Mount
}

func (f *fixture) bootOf() Boot { return Boot{OpenCore: f.esp, Recovery: f.recovery} }

func (f *fixture) problems(top string) map[string]string {
	f.t.Helper()
	out := map[string]string{}
	err, _ := step(f.t, func(ctx context.Context, rep *work.Report) error {
		bad, err := CheckManifest(ctx, rep, top)
		for _, p := range bad {
			out[p.Path] = p.What
		}
		return err
	})
	must(f.t, err)
	return out
}

func (f *fixture) want(top string, want map[string]string) {
	f.t.Helper()
	if got := f.problems(top); !maps.Equal(got, want) {
		f.t.Errorf("problems %v, want %v", got, want)
	}
}

func stickJSON(f *fixture, top string) map[string]any {
	f.t.Helper()
	return readJSON(f.t, filepath.Join(top, "stick.json"))
}

func there(p string) bool { _, err := os.Lstat(p); return err == nil }

func stopOf(t *testing.T, err error) *work.Stop {
	t.Helper()
	var s *work.Stop
	if !errors.As(err, &s) {
		t.Fatalf("%v is not a *work.Stop", err)
	}
	if s.What == "" || s.Left == "" || len(s.Do) == 0 {
		t.Errorf("a stop without a part: %+v", s)
	}
	return s
}

func inode(t *testing.T, p string) uint64 {
	t.Helper()
	return node(get[fs.FileInfo](t)(os.Stat(p)))
}

func TestWritesTheVolumes(t *testing.T) {
	f := newFixture(t)
	d := f.open()
	err, b := step(t, func(ctx context.Context, rep *work.Report) error { return d.WriteBoot(ctx, rep, f.bootOf()) })
	must(t, err)
	if v := b.Step(testStep); v.Done != v.Total || v.Total == 0 {
		t.Errorf("the startup files: %d of %d bytes counted", v.Done, v.Total)
	}
	err, b = step(t, func(ctx context.Context, rep *work.Report) error { return d.WriteKit(ctx, rep, f.kitOf()) })
	must(t, err)
	if v := b.Step(testStep); v.Done != v.Total || v.Total == 0 {
		t.Errorf("the kit: %d of %d bytes counted", v.Done, v.Total)
	}
	top := f.vols.Kit.Mount
	if there(filepath.Join(top, "manifest.json")) {
		t.Error("a manifest before the drive was read back")
	}
	err, b = step(t, d.Verify)
	must(t, err)
	if v := b.Step(testStep); v.Done != v.Total || v.Total == 0 {
		t.Errorf("reading back: %d of %d bytes counted", v.Done, v.Total)
	}
	efi, boot := f.vols.EFI.Mount, f.vols.Boot.Mount
	for p, want := range map[string]string{efi + "/" + bootstrapPath: "boot", efi + "/" + removablePath: "boot",
		efi + "/EFI/OC/OpenCore.efi": "MZ opencore", efi + "/EFI/OC/.contentFlavour": "OCLP", boot + "/" + recoveryDir + "/.contentDetails": "hao Installer",
		boot + "/" + recoveryDir + "/BaseSystem.dmg": f.read(f.recovery), top + "/hao/tools/hao/hao": "tools/hao/hao",
		top + "/hao/pipeline/lock.py": "pipeline/lock.py", top + "/hao/pipeline/composed/mini/targets/mini.json": "pipeline/composed/mini/targets/mini.json",
		top + "/hao/tools/hao/data/candidate-keys.pub": "tools/hao/data/candidate-keys.pub", top + "/kit/cryptex-cache/key.json": "{}"} {
		if got := f.read(p); got != want {
			t.Errorf("%s has %.40q, want %.40q", p, got, want)
		}
	}
	for _, p := range []string{boot + "/EFI", efi + "/outside", f.path("Volumes/outside"), efi + "/absolute", top + "/hao/store", top + "/hao/.git",
		top + "/hao/tools/hao/src/__pycache__", top + "/hao/notes.md", top + "/hao/pipeline/composed/mini/note.txt", top + "/kit/cryptex-cache/in",
		top + "/kit/.DS_Store", top + "/kit/._junk", top + "/kit/a/__pycache__", top + "/checkout"} {
		if there(p) {
			t.Errorf("%s is on the drive", p)
		}
	}
	first, second := top+"/kit/hooks/02-userspace/inputs/u/filesystem.dmg", top+"/kit/hooks/15-identities/inputs/u/filesystem.dmg"
	if inode(t, first) != inode(t, second) || inode(t, first) == inode(t, top+"/kit/hooks/15-identities/inputs/u/other.dmg") {
		t.Error("only equal files are one file on the drive")
	}
	if got := get[string](t)(os.Readlink(top + "/kit/py-x86_64/bin/python3")); got != "python3.12" {
		t.Errorf("the link points to %s", got)
	}
	rec := stickJSON(f, top)
	if got := fmt.Sprint(rec["hard_links"]); got != "[[kit/hooks/15-identities/inputs/u/filesystem.dmg kit/hooks/02-userspace/inputs/u/filesystem.dmg]]" {
		t.Errorf("hard_links %s", got)
	}
	if rec["kit_bytes"] != float64(2048*2+len(`{"schema": 1}`)+len("#!py")+len("{}")) || rec["kit_files_verified"] != 7.0 {
		t.Errorf("kit_bytes %v, files %v", rec["kit_bytes"], rec["kit_files_verified"])
	}
	if rec["boot_args"] != "keepsyms=1 -lilubetaall amfi=0x80" || rec["model"] != "MacBookPro9,2" || rec["automatic_startup"] != false {
		t.Errorf("stick.json: %v", rec)
	}
	for _, name := range []string{"install", "report"} {
		if i := get[fs.FileInfo](t)(os.Stat(filepath.Join(top, name))); i.Mode().Perm() != 0o755 {
			t.Errorf("%s has mode %v", name, i.Mode())
		}
	}
	if i := get[fs.FileInfo](t)(os.Stat(top + "/kit/py-x86_64/bin/python3.12")); i.Mode().Perm() != 0o755 {
		t.Errorf("a file others can change: %v", i.Mode()) // 0775 on this Mac
	}
	src, dst := get[fs.FileInfo](t)(os.Stat(f.kit+"/kit.json")), get[fs.FileInfo](t)(os.Stat(top+"/kit/kit.json"))
	if !src.ModTime().Equal(dst.ModTime()) {
		t.Error("a file's time was not kept")
	}
	if !there(top + "/reports") {
		t.Error("no folder for reports")
	}
	f.want(top, map[string]string{})
}

func TestTheManifestCatchesAnyChange(t *testing.T) {
	f := newFixture(t)
	top := f.written(f.bootOf(), f.kitOf())
	p := func(name string) string { return filepath.Join(top, name) }
	// outside the check: reports, logs, install's work, the Finder's own file
	f.write("Volumes/HAO/reports/hao-report.txt", "x")
	f.write("Volumes/HAO/logs/install.log", "x")
	f.write("Volumes/HAO/hao-install-20261117-090000/run.sh", "x")
	f.write("Volumes/HAO/kit/.DS_Store", "\x00\x00\x00\x01Bud1"+strings.Repeat("\x00", 64))
	f.want(top, map[string]string{})
	f.write("Volumes/HAO/hao/.DS_Store", "import os") // not the Finder's
	f.write("Volumes/HAO/kit/._extra.pth", "import os")
	f.write("Volumes/HAO/install", strings.Replace(f.read(p("install")), "install", "instakk", 1))
	must(t, os.Remove(p("kit/py-x86_64/bin/python3")))
	must(t, os.Symlink("/bin/sh", p("kit/py-x86_64/bin/python3")))
	must(t, os.Symlink("/bin/sh", p("kit/new")))
	must(t, os.Chmod(p("report"), 0o777))
	must(t, os.Remove(p("kit/kit.json")))
	f.write("Volumes/HAO/kit/cryptex-cache/key.json", "{} ")
	f.want(top, map[string]string{"hao/.DS_Store": "a file that is not in the manifest", "kit/._extra.pth": "a file that is not in the manifest",
		"install": "different content (sha256)", "kit/py-x86_64/bin/python3": "the link points elsewhere", "kit/new": "a link that is not in the manifest",
		"report": "a different mode", "kit/kit.json": "missing", "kit/cryptex-cache/key.json": "a different size"})
	for _, bad := range []string{"[]", "null", "{", `{"format": 1, "files": {"x": {}}, "links": {}}`, `{"format": 2, "files": {}, "links": {}}`,
		`{"format": 1, "files": {}}`} {
		f.write("Volumes/HAO/manifest.json", bad)
		if got := f.problems(top); len(got) != 1 || got["manifest.json"] == "" {
			t.Errorf("%s: %v", bad, got)
		}
	}
	must(t, os.Remove(p("manifest.json")))
	must(t, os.Symlink(f.recovery, p("manifest.json")))
	if got := f.problems(top); got["manifest.json"] == "" {
		t.Errorf("a manifest that is a link: %v", got)
	}
}

// A drive that returns other bytes than it was given, or that something else wrote to, gets no manifest.
func TestReadingBackFindsWhatChanged(t *testing.T) {
	for what, change := range map[string]func(f *fixture, top string){
		"kit/kit.json: different content": func(f *fixture, top string) {
			p := top + "/kit/kit.json"
			must(f.t, os.WriteFile(p, []byte(strings.Replace(f.read(p), "1", "2", 1)), 0o644))
		},
		"kit/kit.json: missing":                  func(f *fixture, top string) { must(f.t, os.Remove(top+"/kit/kit.json")) },
		"kit/extra.sh: a file hao did not write": func(f *fixture, _ string) { f.write("Volumes/HAO/kit/extra.sh", "x") },
		"links into reports":                     func(f *fixture, top string) { must(f.t, os.Symlink("../reports/x", top+"/kit/into")) },
		"HAOBOOT/com.apple.recovery.boot/BaseSystem.dmg: different": func(f *fixture, _ string) {
			must(f.t, os.WriteFile(f.vols.Boot.Mount+"/"+recoveryDir+"/BaseSystem.dmg", bytes.Repeat([]byte("kolx"), 1000), 0o644))
		},
		"EFI/EFI/OC/OpenCore.efi: missing": func(f *fixture, _ string) { must(f.t, os.Remove(f.vols.EFI.Mount+"/EFI/OC/OpenCore.efi")) },
	} {
		t.Run(what, func(t *testing.T) {
			f := newFixture(t)
			d := f.open()
			err, _ := step(t, func(ctx context.Context, rep *work.Report) error {
				return errors.Join(d.WriteBoot(ctx, rep, f.bootOf()), d.WriteKit(ctx, rep, f.kitOf()))
			})
			must(t, err)
			change(f, f.vols.Kit.Mount)
			err, _ = step(t, d.Verify)
			if s := stopOf(t, err); !strings.Contains(s.Why, what) || s.Left != left {
				t.Errorf("stopped with %+v", s)
			}
			if there(f.vols.Kit.Mount + "/manifest.json") {
				t.Error("the drive has a manifest")
			}
		})
	}
}

func TestAVolumeThatChangedIsNotWritten(t *testing.T) {
	for what, change := range map[string]func(f *fixture){
		"another partition": func(f *fixture) { f.info[f.vols.Kit.Mount]["DeviceIdentifier"] = "disk9s2" },
		"another disk":      func(f *fixture) { f.info[f.vols.Boot.Mount]["ParentWholeDisk"] = "disk9" },
		"another volume":    func(f *fixture) { f.info[f.vols.Kit.Mount]["VolumeUUID"] = "OTHER" },
		"not mounted":       func(f *fixture) { delete(f.info, f.vols.EFI.Mount) },
		"another folder in its place": func(f *fixture) {
			must(f.t, os.Rename(f.vols.Kit.Mount, f.path("gone")))
			must(f.t, os.Mkdir(f.vols.Kit.Mount, 0o755))
		},
	} {
		t.Run(what, func(t *testing.T) {
			f := newFixture(t)
			d := f.open()
			change(f)
			for name, fn := range map[string]func(context.Context, *work.Report) error{
				"boot":   func(ctx context.Context, rep *work.Report) error { return d.WriteBoot(ctx, rep, f.bootOf()) },
				"kit":    func(ctx context.Context, rep *work.Report) error { return d.WriteKit(ctx, rep, f.kitOf()) },
				"verify": d.Verify,
				"images": func(ctx context.Context, _ *work.Report) error {
					_, err := d.Images(ctx, []byte("oclp-hook a r"), "r")
					return err
				},
			} {
				err, _ := step(t, fn)
				if s := stopOf(t, err); s.What != "the USB drive changed while hao was working" {
					t.Errorf("%s: %+v", name, s)
				}
			}
			for _, v := range []work.Volume{f.vols.EFI, f.vols.Boot, f.vols.Kit} {
				if names := get[[]os.DirEntry](t)(os.ReadDir(v.Mount)); len(names) > 0 {
					t.Errorf("%s was written: %v", v.Mount, names)
				}
			}
		})
	}
	f := newFixture(t)
	f.vols.Kit.UUID = ""
	_, err := Open(t.Context(), f, "disk4", f.vols)
	if s := stopOf(t, err); s.What != "the USB drive changed while hao was working" {
		t.Errorf("a volume without a UUID: %+v", s)
	}
}

// A volume that takes the mount point after the check is not written either: the folders were opened before.
func TestWritingGoesToTheOpenedVolume(t *testing.T) {
	f := newFixture(t)
	d := f.open()
	must(t, os.Rename(f.vols.Kit.Mount, f.path("gone")))
	must(t, os.Mkdir(f.vols.Kit.Mount, 0o755))
	err, _ := step(t, func(ctx context.Context, rep *work.Report) error {
		_, err := d.kit().put(ctx, rep, "a/b", strings.NewReader("x"), meta{mode: 0o644})
		return err
	})
	must(t, err)
	if !there(f.path("gone/a/b")) || there(filepath.Join(f.vols.Kit.Mount, "a")) {
		t.Error("the file went to what took the volume's place")
	}
}

func TestNothingIsWrittenThroughALink(t *testing.T) {
	f := newFixture(t)
	outside := f.path("outside")
	must(t, os.Mkdir(outside, 0o755))
	must(t, os.Symlink(outside, filepath.Join(f.vols.Kit.Mount, "kit")))
	d := f.open()
	err, _ := step(t, func(ctx context.Context, rep *work.Report) error { return d.WriteKit(ctx, rep, f.kitOf()) })
	stopOf(t, err)
	if names := get[[]os.DirEntry](t)(os.ReadDir(outside)); len(names) > 0 {
		t.Errorf("written outside the volume: %v", names)
	}
	victim := f.write("victim", "keep")
	must(t, os.Symlink(victim, filepath.Join(f.vols.Kit.Mount, "manifest.json")))
	must(t, d.kit().writeNew(t.Context(), "manifest.json", []byte("new")))
	if f.read(victim) != "keep" || f.read(filepath.Join(f.vols.Kit.Mount, "manifest.json")) != "new" {
		t.Error("writeNew followed the link")
	}
}

// slow is a source that never ends, one block at a time, and stops the job after a few.
type slow struct {
	blocks int
	stop   func()
}

func (s *slow) Read(b []byte) (int, error) {
	if s.blocks--; s.blocks == 0 {
		s.stop()
	}
	return len(b), nil
}

func TestAStoppedWriteEndsAndSaysWhatIsLeft(t *testing.T) {
	f := newFixture(t)
	d := f.open()
	ctx, cancel := context.WithCancelCause(t.Context())
	err, _ := stepIn(t, ctx, func(ctx context.Context, rep *work.Report) error {
		im, err := d.Images(ctx, []byte("oclp-hook userspace u"), "u")
		must(t, err)
		return im.Write(ctx, rep, "filesystem.dmg", &slow{3, func() { cancel(work.ErrStopped) }}, 1<<40, strings.Repeat("0", 64))
	})
	if s := stopOf(t, err); !errors.Is(err, work.ErrStopped) || s.Left != left {
		t.Errorf("%+v", s)
	}
	var found []string
	must(t, filepath.WalkDir(f.vols.Kit.Mount, func(p string, e fs.DirEntry, err error) error {
		if !e.IsDir() {
			found = append(found, p)
		}
		return err
	}))
	if len(found) > 0 {
		t.Errorf("left behind: %v", found)
	}
	for name, fn := range map[string]func(context.Context, *work.Report) error{
		"boot":   func(ctx context.Context, rep *work.Report) error { return d.writeBoot(ctx, rep, f.bootOf()) },
		"kit":    func(ctx context.Context, rep *work.Report) error { return d.writeKit(ctx, rep, f.kitOf()) },
		"verify": d.verify,
	} {
		err, _ := step(t, func(_ context.Context, rep *work.Report) error { return d.stop(ctx, name, fn(ctx, rep)) })
		if s := stopOf(t, err); s.What != "writing the installer was stopped" || s.Left != left {
			t.Errorf("%s: %+v", name, s)
		}
	}
}

func TestAFolderThatIsNoKitIsRefused(t *testing.T) {
	f := newFixture(t)
	must(t, os.Remove(f.kit+"/kit.json"))
	d := f.open()
	err, _ := step(t, func(ctx context.Context, rep *work.Report) error { return d.WriteKit(ctx, rep, f.kitOf()) })
	if s := stopOf(t, err); !strings.Contains(s.Why, "holds no installation files") {
		t.Errorf("%+v", s)
	}
	if there(f.vols.Kit.Mount + "/hao") {
		t.Error("something was written")
	}
}

func TestAReleaseFolderWithoutGit(t *testing.T) {
	f := newFixture(t)
	must(t, os.RemoveAll(f.hao+"/.git"))
	f.write("checkout/tools/._x", "x")
	top := f.written(f.bootOf(), f.kitOf())
	for name, want := range map[string]bool{"tools/hao/hao": true, "notes.md": true, "store": false, "tools/hao/src/__pycache__": false, "tools/._x": false} {
		if there(top+"/hao/"+name) != want {
			t.Errorf("hao/%s on the drive: %v", name, !want)
		}
	}
}

func TestTheReleaseGoesOnWithItsSignatureAndSums(t *testing.T) {
	f := newFixture(t)
	k := f.kitOf()
	k.Release = f.write("rel/release.json", "{}")
	f.write("rel/release.json.sig", "sig")
	f.write("rel/SHA256SUMS", "sums")
	k.Startup = f.write("installer-boot.tar", "tar")
	k.App = f.write("bin/hao-app", "macho-universal")
	k.Tools = map[string]string{"ssdinstall": f.write("tools/ssdinstall", "elf")}
	top := f.written(f.bootOf(), k)
	for name, want := range map[string]string{"release.json": "{}", "release.json.sig": "sig", "SHA256SUMS": "sums", "installer-boot.tar": "tar", "hao-app": "macho-universal", "ssdtools/ssdinstall": "elf"} {
		if got := f.read(filepath.Join(top, name)); got != want {
			t.Errorf("%s has %q", name, got)
		}
	}
	m := readJSON(t, top+"/manifest.json")
	if m["release_sha256"] != work.SHA256([]byte("{}")) || stickJSON(f, top)["release_sha256"] != work.SHA256([]byte("{}")) {
		t.Error("the release's sha256 is not recorded")
	}
	for _, exe := range []string{"/hao-app", "/ssdtools/ssdinstall"} {
		if i := get[fs.FileInfo](t)(os.Stat(top + exe)); i.Mode().Perm() != 0o755 {
			t.Errorf("%s has mode %v", exe, i.Mode())
		}
	}
}

func TestLaunchers(t *testing.T) {
	l := launchers(Record{Assembly: "mbp92-26B131"})
	for name, want := range map[string]string{"install": `install --kit "$D/kit" --assembly mbp92-26B131 "$@"`,
		"report": `--output "$D/reports/hao-report-$(date +%Y%m%d-%H%M%S).txt" "$@"`} {
		if !strings.Contains(l[name], want) || !strings.Contains(l[name], "export HAO_STICK=$D\n") {
			t.Errorf("%s:\n%s", name, l[name])
		}
		if strings.Index(l[name], "BIN=$M/hao-app") < 0 || strings.Index(l[name], "BIN=$M/hao-app") > strings.LastIndex(l[name], `"$BIN" `) {
			t.Errorf("%s does not run hao-app from memory", name)
		}
		if strings.Contains(l[name], "python") {
			t.Errorf("%s must not invoke python:\n%s", name, l[name])
		}
	}
	all := launchers(Record{Assembly: "it's a", Unproven: []string{"x"}, BuildOnDrive: true})["install"]
	if !strings.Contains(all, `--assembly 'it'"'"'s a' --unproven --build-on-drive "$@"`) {
		t.Error(all)
	}
}

func TestAComposedTargetIsCarriedAndNamedRelatively(t *testing.T) {
	f := newFixture(t)
	k := f.kitOf()
	k.Record.Assembly = f.write("elsewhere/imac/assemblies/imac.json", "{}")
	f.write("elsewhere/imac/targets/imac.json", "{1}")
	f.write("elsewhere/imac/notes.txt", "x")
	top := f.written(f.bootOf(), k)
	if stickJSON(f, top)["assembly"] != "pipeline/composed/imac/assemblies/imac.json" || !strings.Contains(f.read(top+"/install"), "--assembly pipeline/composed/imac/assemblies/imac.json ") {
		t.Errorf("assembly %v", stickJSON(f, top)["assembly"])
	}
	if f.read(top+"/hao/pipeline/composed/imac/targets/imac.json") != "{1}" || there(top+"/hao/pipeline/composed/imac/notes.txt") {
		t.Error("not exactly the target's files were carried")
	}
	bad := newFixture(t)
	k = bad.kitOf()
	k.Record.Assembly = bad.write("x/imac.json", "{}")
	d := bad.open()
	err, _ := step(t, func(ctx context.Context, rep *work.Report) error { return d.WriteKit(ctx, rep, k) })
	if s := stopOf(t, err); !strings.Contains(s.Why, "composed target") {
		t.Errorf("%+v", s)
	}
}

func TestPrelinkedCollectionsAreRecorded(t *testing.T) {
	f := newFixture(t)
	f.write("kit/hooks/01-darwin27-kernel/prelinked/prelinked.json", `{"key": "abc"}`)
	if got := fmt.Sprint(stickJSON(f, f.written(f.bootOf(), f.kitOf()))["kernel_collections"]); got != "map[key:abc source:prelinked]" {
		t.Error(got)
	}
}

func TestABundleGoesOnTheDrive(t *testing.T) {
	f := newFixture(t)
	image := f.path("images/macOS-27")
	f.write("images/macOS-27/IMAGE", "format=ssdstream1\nname=macOS-27\nsha256.FINISH.json=ab\n")
	f.write("images/macOS-27/stream.000", strings.Repeat("s", 5000))
	checked := 0
	b := Bundle{Folder: image, Hao: f.hao, Record: f.kitOf().Record, Check: func(context.Context, string) error { checked++; return nil }}
	d := f.open()
	err, _ := step(t, func(ctx context.Context, rep *work.Report) error { return d.WriteBundle(ctx, rep, b) })
	must(t, err)
	err, _ = step(t, d.Verify)
	must(t, err)
	top := f.vols.Kit.Mount
	rec := stickJSON(f, top)
	if checked != 1 || rec["bundle"] != "macOS-27" || rec["finish"] != true || there(top+"/kit") || there(top+"/install") {
		t.Errorf("checked %d times, %v", checked, rec)
	}
	f.want(top, map[string]string{})

	for what, bad := range map[string]func(*Bundle){
		"does not check": func(b *Bundle) { b.Check = func(context.Context, string) error { return errors.New("frame 3") } },
		"changed while": func(b *Bundle) {
			real := b.Folder + "/stream.000"
			b.Check = func(context.Context, string) error { return os.WriteFile(real, []byte("damaged"), 0o644) }
		},
		"cannot be named": func(b *Bundle) { b.Folder = filepath.Dir(f.write("images/logs/IMAGE", "format=ssdstream1\n")) },
		"not an image":    func(b *Bundle) { b.Folder = filepath.Dir(f.write("images/other/IMAGE", "format=x\n")) },
	} {
		f.vols = f.volumes("again-" + what)
		d, b := f.open(), b
		bad(&b)
		err, _ := step(t, func(ctx context.Context, rep *work.Report) error { return d.WriteBundle(ctx, rep, b) })
		if s := stopOf(t, err); !strings.Contains(s.Why, what) {
			t.Errorf("%s: %+v", what, s)
		}
	}
}
