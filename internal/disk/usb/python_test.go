package write

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coreplist "github.com/lythka/hao/internal/core/plist"
)

// TestDriveLayoutAndManifest verifies the Go drive writer emits stick.json, OpenCore config,
// kexts, and Go-native launchers (no Python) that pass Go manifest verification cleanly.
func TestDriveLayoutAndManifest(t *testing.T) {
	f := newFixture(t)
	f.write("kit/with space/naïve 😀.txt", "x")
	f.write("rel/release.json", "{}")
	f.write("rel/release.json.sig", "sig")
	f.write("rel/SHA256SUMS", "sums")
	startup := tarOf(t, f.path("startup.tar"), "HaoLoading.efi", "loading-driver", "hao.icns", "hao-icon")
	f.write("ov/files/"+kextsDir+"/A.kext/Contents/Info.plist", xml(t, map[string]any{"CFBundleIdentifier": "a", "CFBundleExecutable": "A"}))
	f.write("ov/files/"+kextsDir+"/A.kext/Contents/MacOS/A", "code")
	for n, data := range files {
		f.write("Volumes/HAO/.hao-build/"+row+"/"+n, data)
	}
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
	if got := f.read(f.path("Volumes/HAO/stick.json")); !strings.Contains(got, `"MacBookPro9,2"`) || !strings.Contains(got, `"26B131"`) {
		t.Errorf("unexpected stick.json:\n%s", got)
	}
	if got := f.read(f.path("Volumes/EFI/" + configPath)); !strings.Contains(got, "A.kext") {
		t.Errorf("A.kext missing from config.plist:\n%s", got)
	}
	for _, name := range []string{"HAO/install", "HAO/report"} {
		got := f.read(f.path("Volumes", name))
		if !strings.Contains(got, `"$BIN"`) || strings.Contains(got, "python") {
			t.Errorf("%s must launch hao-app without Python:\n%s", name, got)
		}
	}
	f.want(top, map[string]string{})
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
	if _, err := coreplist.WritePlist("\x01", false); err == nil {
		t.Error("a control character was written")
	}
}
