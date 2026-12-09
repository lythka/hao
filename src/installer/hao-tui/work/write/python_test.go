package write

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
)

// The same inputs written by stick.py and by this package: the same files with the same bytes, modes and times, so it does
// not matter to `hao install` which of the two made a drive.
func TestTheSameDriveAsPython(t *testing.T) {
	f := newFixture(t)
	f.write("kit/with space/naïve 😀.txt", "x")
	f.write("rel/release.json", "{}")
	f.write("rel/release.json.sig", "sig")
	f.write("rel/SHA256SUMS", "sums")
	startup := tarOf(t, f.path("startup.tar"), "HaoLoading.efi", "loading-driver", "hao.icns", "hao-icon")
	f.write("ov/files/"+kextsDir+"/A.kext/Contents/Info.plist", xml(t, map[string]any{"CFBundleIdentifier": "a", "CFBundleExecutable": "A"}))
	f.write("ov/files/"+kextsDir+"/A.kext/Contents/MacOS/A", "code")
	for n, data := range files {
		f.write("py/HAO/.hao-build/"+row+"/"+n, data)
		f.write("Volumes/HAO/.hao-build/"+row+"/"+n, data)
	}
	must(t, os.MkdirAll(f.path("py/EFI"), 0o755))
	must(t, os.MkdirAll(f.path("py/HAOBOOT"), 0o755))
	stageLinks(t, f, f.path("py/HAO/.hao-build", row))
	python(t, `
import stick
from pathlib import Path
d = Path(sys.argv[1])
stick.DEDUPE_BYTES = 1024
rec = dict(created='2026-12-08T10:00:00', model='MacBookPro9,2', target='mbp92', assembly='mbp92-26B131', golden_build='26B131',
           donor_build='25G342', basesystem='BaseSystem-x86_64.dmg', hao_commit=None, unproven=['ü'], build_on_drive=False)
rec.update(stick.write_boot(d/'py/EFI', d/'py/HAOBOOT', d/'BaseSystem-x86_64.dmg', d/'esp.tar', boot_assets=d/'startup.tar',
                            kexts=(d/'ov', stick.recovery_kexts(d/'ov', ['a']))))
stick.write_kit(d/'py/HAO', d/'kit', d/'checkout', d/'rel/release.json', rec, boot_assets=d/'startup.tar',
                ssdtools={'ssdinstall': d/'esp.tar'})
`, f.dir)
	for _, p := range get[[]string](t)(filepath.Glob(f.kit + "/hooks/*/inputs/" + row)) {
		must(t, os.Remove(p))
	}
	stageLinks(t, f, filepath.Join(f.vols.Kit.Mount, ".hao-build", row))
	k := f.kitOf()
	k.Rows, k.Release, k.Startup, k.Tools = []Row{rowOf(t, f)}, f.path("rel/release.json"), startup, map[string]string{"ssdinstall": f.esp}
	k.Record = Record{Created: "2026-12-08T10:00:00", Model: "MacBookPro9,2", Target: "mbp92", Assembly: "mbp92-26B131", GoldenBuild: "26B131",
		DonorBuild: "25G342", BaseSystem: "BaseSystem-x86_64.dmg", Unproven: []string{"ü"}}
	b := f.bootOf()
	b.Startup, b.Kexts = startup, &Kexts{f.path("ov"), []string{"a"}}
	top := f.written(b, k)
	for _, name := range []string{"HAO/stick.json", "EFI/" + configPath} {
		if got, want := f.read(f.path("Volumes", name)), f.read(f.path("py", name)); got != want {
			t.Errorf("%s differs:\n%s", name, diff(t, f.path("py", name), f.path("Volumes", name)))
		}
	}
	// Go launchers invoke HAO/hao-app directly (no Python), while keeping the same HAO manifest format
	// that both Go and Python check_manifest verify cleanly.
	for _, name := range []string{"HAO/install", "HAO/report"} {
		got := f.read(f.path("Volumes", name))
		if !strings.Contains(got, `"$BIN"`) || strings.Contains(got, "python") {
			t.Errorf("%s must launch hao-app without Python:\n%s", name, got)
		}
	}
	for _, v := range []string{"EFI", "HAOBOOT"} {
		if out, err := exec.Command("diff", "-r", f.path("py", v), f.path("Volumes", v)).CombinedOutput(); err != nil {
			t.Errorf("%s differs: %s", v, out)
		}
	}
	// each reads what the other wrote
	if out := python(t, "import stick; print(stick.check_manifest(sys.argv[1]), end='')", top); out != "[]" {
		t.Errorf("stick.py finds %s", out)
	}
	f.want(f.path("py/HAO"), map[string]string{})
}

func diff(t *testing.T, a, b string) string {
	t.Helper()
	out, _ := exec.Command("diff", a, b).CombinedOutput()
	return string(out[:min(len(out), 2000)])
}

// The plist form is plistlib's for every kind of value.
func TestPlistsAreInPythonsForm(t *testing.T) {
	v := map[string]any{"s": `a "b" 'c' <d> & e`, "empty": "", "line": "a\nb\tc", "yes": true, "no": false, "n": 7, "neg": int64(-7), "big": uint64(1 << 63),
		"data": bytes.Repeat([]byte("0123456789"), 20), "none": []byte{}, "list": []any{}, "dict": map[string]any{}, "day": time.Date(2026, 12, 8, 1, 2, 3, 0, time.UTC),
		"deep": []any{map[string]any{"x": []any{bytes.Repeat([]byte{1}, 100), []any{map[string]any{"y": []any{[]any{[]any{[]any{[]any{bytes.Repeat([]byte{2}, 60)}}}}}}}}}}}
	p := filepath.Join(t.TempDir(), "x.plist")
	must(t, os.WriteFile(p, []byte(xml(t, v)), 0o644))
	out := python(t, `
import plistlib
b = open(sys.argv[1], 'rb').read()
print(plistlib.dumps(plistlib.loads(b)) == b, plistlib.loads(b)['data'] == b'0123456789' * 20)`, p)
	if strings.TrimSpace(out) != "True True" {
		t.Errorf("not plistlib's bytes: %s", out)
	}
	if _, err := patch.WritePlist("\x01", false); err == nil {
		t.Error("a control character was written")
	}
}
