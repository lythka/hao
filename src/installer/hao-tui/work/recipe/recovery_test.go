package recipe

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestTheRecoverysEFIFilesGetAnOverlayOfTheirOwn(t *testing.T) {
	f := newFixture(t)
	f.pack("recovery", map[string]any{"detect": map[string]any{"any_intel": true}, "opt_in": true})
	f.folderRow("kexts", map[string]string{"Net.kext/Contents/Info.plist": "info", "Net.kext/Contents/MacOS/Net": "\xcf\xfa\xed\xfe net"}, "")
	f.row("tool", "tool", "")
	f.files("rec-net", []any{map[string]any{"path": "EFI/OC/Kexts/Net.kext", "origin": rowOrigin("kexts"), "tree": true, "source": "Net.kext"},
		map[string]any{"path": "usr/local/bin/tool", "origin": rowOrigin("tool")}}, nil, map[string]any{"stage": "recovery", "pack": "recovery"})
	f.write("patches/rec-net/kexts.txt", "# what OpenCore adds, in order\ncom.example.Net\n\n  com.example.Second  \n")
	f.files("rec-other", []any{map[string]any{"path": "usr/local/bin/other", "origin": rowOrigin("tool")}}, nil, map[string]any{"stage": "recovery", "pack": "recovery"})
	f.write("pipeline/sets/recovery.txt", "rec-other\nrec-net\n")
	m := f.make(Config{Packs: []string{"recovery"}}, "rec-other", "rec-net")
	split, err := f.tree.SplitEFI(m.out)
	if err != nil {
		t.Fatal(err)
	}
	want := &Split{Overlays: []string{filepath.Join(m.out, "recovery")}, ESP: filepath.Join(m.out, "recovery-esp"), Kexts: []string{"com.example.Net", "com.example.Second"}}
	if !reflect.DeepEqual(split, want) {
		t.Errorf("%+v", split)
	}
	if files := m.manifest("recovery")["files"].(map[string]any); len(files) != 2 || files["usr/local/bin/tool"] == nil {
		t.Errorf("the BaseSystem's overlay: %v", files)
	}
	esp := m.manifest("recovery-esp")
	files := esp["files"].(map[string]any)
	if esp["pack"] != "recovery-esp" || esp["phase"] != "installer" || len(files) != 2 || files["EFI/OC/Kexts/Net.kext/Contents/MacOS/Net"].(map[string]any)["mode"] != "0755" {
		t.Errorf("the EFI overlay: %v", esp)
	}
	if b, err := os.ReadFile(filepath.Join(m.out, "recovery-esp/files/EFI/OC/Kexts/Net.kext/Contents/Info.plist")); err != nil || string(b) != "info" {
		t.Errorf("%q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(m.out, "recovery/files/EFI/OC/Kexts/Net.kext/Contents/Info.plist")); err == nil {
		t.Error("an EFI file stayed in the BaseSystem's overlay")
	}
}
