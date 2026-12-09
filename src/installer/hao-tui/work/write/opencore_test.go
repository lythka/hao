package write

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"howett.net/plist"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

func readJSON(t *testing.T, p string) map[string]any {
	t.Helper()
	var m map[string]any
	must(t, json.Unmarshal(get[[]byte](t)(os.ReadFile(p)), &m))
	return m
}

func at(t *testing.T, c map[string]any, path ...string) any {
	t.Helper()
	d := get[map[string]any](t)(dict(c, path[:len(path)-1]...))
	return d[path[len(path)-1]]
}

func configOf(t *testing.T, efi string) map[string]any {
	t.Helper()
	var c map[string]any
	_, err := plist.Unmarshal(get[[]byte](t)(os.ReadFile(filepath.Join(efi, configPath))), &c)
	must(t, err)
	return c
}

func TestTheConfigStartsTheRecovery(t *testing.T) {
	f := newFixture(t)
	f.written(f.bootOf(), f.kitOf())
	c := configOf(t, f.vols.EFI.Mount)
	for path, want := range map[string]any{"Misc/Boot/ShowPicker": true, "Misc/Boot/Timeout": uint64(pickerTimeout), "Misc/Debug/Target": uint64(0),
		"Misc/Boot/LauncherOption": "Disabled", "Misc/Boot/HideAuxiliary": false, "Misc/Security/DmgLoading": "Any",
		"Misc/Security/ScanPolicy": uint64(scanPolicy), "UEFI/Quirks/RequestBootVarRouting": false,
		"NVRAM/Add/" + nvBoot + "/boot-args": "keepsyms=1 -lilubetaall amfi=0x80", "NVRAM/Add/" + nvPatch + "/revpatch": "asset"} {
		if got := at(t, c, strings.Split(path, "/")...); got != want {
			t.Errorf("%s is %v, want %v", path, got, want)
		}
	}
	if ias := at(t, c, "NVRAM", "Add", nvIAS).(map[string]any); len(ias) != 0 {
		t.Errorf("install variables left: %v", ias)
	}
	if _, ok := c["PlatformInfo"]; ok {
		t.Error("a Mac's config got an identity")
	}
	enabled := func(list any, i int) any { return list.([]any)[i].(map[string]any)["Enabled"] }
	if enabled(at(t, c, "Misc", "Tools"), 0) != false || enabled(at(t, c, "UEFI", "Drivers"), 0) != true ||
		enabled(at(t, c, "UEFI", "Drivers"), 1) != false || enabled(at(t, c, "Kernel", "Add"), 1) != false {
		t.Error("the picker shows more than the Recovery, or AutoPkgInstaller is on")
	}
}

func TestAutomaticStartup(t *testing.T) {
	f := newFixture(t)
	b := f.bootOf()
	b.Startup = tarOf(t, f.path("startup.tar"), "HaoLoading.efi", "loading-driver", "hao.icns", "hao-icon")
	b.Log = true
	top := f.written(b, f.kitOf())
	c := configOf(t, f.vols.EFI.Mount)
	if at(t, c, "Misc", "Boot", "ShowPicker") != false || at(t, c, "Misc", "Boot", "Timeout") != uint64(0) ||
		at(t, c, "UEFI", "Output", "InitialMode") != "Text" || at(t, c, "Misc", "Debug", "Target") != uint64(logTarget) {
		t.Error("the Recovery does not start by itself")
	}
	if d := at(t, c, "UEFI", "Drivers").([]any); len(d) != 3 || d[0].(map[string]any)["Path"] != "HaoLoading.efi" {
		t.Errorf("drivers %v", d)
	}
	for _, p := range []string{f.vols.EFI.Mount, f.vols.Boot.Mount, f.vols.Boot.Mount + "/" + recoveryDir} {
		if f.read(p+"/"+volumeIcon) != "hao-icon" {
			t.Errorf("%s has another icon", p)
		}
	}
	if f.read(f.vols.EFI.Mount+"/EFI/OC/Drivers/HaoLoading.efi") != "loading-driver" || stickJSON(f, top)["automatic_startup"] != true {
		t.Error("the driver is not there, or not recorded")
	}
	for _, bad := range [][]string{{"hao.icns", "x"}, {"hao.icns", "x", "HaoLoading.efi", strings.Repeat("x", 1<<20+1)}} {
		if _, _, err := startupFiles(tarOf(t, f.path("bad.tar"), bad...)); err == nil {
			t.Error("damaged startup files were taken")
		}
	}
}

func TestTheLayoutForVirtualMachines(t *testing.T) {
	f := newFixture(t)
	b := f.bootOf()
	b.OpenCore = tarOf(t, f.path("generic.tar"), "EFI/OC/OpenCore.efi", "MZ", configPath, xml(t, config(true)), "EFI/BOOT/BOOTx64.efi", "generic")
	top := f.written(b, f.kitOf())
	if there(f.vols.EFI.Mount+"/System") || stickJSON(f, top)["bootstrap_sha256"] != work.SHA256([]byte("generic")) {
		t.Error("not the generic layout")
	}
	c := configOf(t, f.vols.EFI.Mount)
	if got := at(t, c, "NVRAM", "Add", nvBoot, "boot-args"); got != "-v keepsyms=1 -no_compat_check debug=0x100 amfi=0x80 -lilubetaall" {
		t.Errorf("boot-args %v", got)
	}
	b.OpenCore = tarOf(t, f.path("none.tar"), "EFI/OC/OpenCore.efi", "MZ", configPath, xml(t, config(false)))
	if _, _, _, err := openCoreFiles(t.Context(), b); err == nil || !strings.Contains(err.Error(), "no Bootstrap") {
		t.Errorf("without a Bootstrap: %v", err)
	}
	b.OpenCore = tarOf(t, f.path("empty.tar"), "EFI/OC/OpenCore.efi", "MZ")
	if _, _, _, err := openCoreFiles(t.Context(), b); err == nil || !strings.Contains(err.Error(), "has no "+configPath) {
		t.Errorf("without a config: %v", err)
	}
}

// A Mac's Bootstrap takes the place of a removable-media file that differs only in case, as it does on FAT.
func TestNamesOnFATHaveNoCase(t *testing.T) {
	f := newFixture(t)
	b := f.bootOf()
	b.OpenCore = tarOf(t, f.path("both.tar"), "EFI/OC/OpenCore.efi", "MZ", configPath, xml(t, config(false)), "EFI/BOOT/BOOTx64.efi", "old", bootstrapPath, "new")
	e, _, _, err := openCoreFiles(t.Context(), b)
	must(t, err)
	if x := e.get(removablePath); string(x.data) != "new" || x.name != "EFI/BOOT/BOOTx64.efi" {
		t.Errorf("%s has %s", x.name, x.data)
	}
}

func TestTheKitsOwnESPFolder(t *testing.T) {
	f := newFixture(t)
	f.write("esp/EFI/OC/OpenCore.efi", "MZ opencore")
	f.write("esp/EFI/OC/config.plist", xml(t, config(false)))
	f.write("esp/System/Library/CoreServices/boot.efi", "boot")
	must(t, os.MkdirAll(f.path("esp/EFI/OC/Tools"), 0o755))
	b := f.bootOf()
	b.OpenCore = f.path("esp")
	top := f.written(b, f.kitOf())
	if f.read(f.vols.EFI.Mount+"/"+removablePath) != "boot" || !there(f.vols.EFI.Mount+"/EFI/OC/Tools") {
		t.Error("not the folder's files")
	}
	if s, _ := stickJSON(f, top)["opencore_sha256"].(string); len(s) != 64 {
		t.Errorf("opencore_sha256 %q", s)
	}
}

func TestTheGenericIdentity(t *testing.T) {
	seen := map[string]bool{}
	for range 200 {
		c := config(true)
		must(t, openCoreConfig(c))
		g := at(t, c, "PlatformInfo", "Generic").(map[string]any)
		s, mlb, rom, uuid := g["SystemSerialNumber"].(string), g["MLB"].(string), g["ROM"].([]byte), g["SystemUUID"].(string)
		if len(s) != 12 || !strings.Contains(serialYears, s[3:4]) || !strings.Contains(serialWeeks, s[4:5]) || len(mlb) != 17 || len(rom) != 6 ||
			len(uuid) != 36 || uuid[14] != '4' || uuid != strings.ToUpper(uuid) {
			t.Fatalf("identity %s %s %x %s", s, mlb, rom, uuid)
		}
		seen[s+uuid] = true
	}
	if len(seen) != 200 {
		t.Error("an identity came twice")
	}
	c := config(true)
	g := at(t, c, "PlatformInfo", "Generic").(map[string]any)
	g["SystemSerialNumber"], g["SystemUUID"] = "C0000000000X", "U"
	must(t, openCoreConfig(c))
	if g["SystemSerialNumber"] != "C0000000000X" || g["MLB"] != "" {
		t.Error("an identity that was set was changed")
	}
}

func TestRecoveryKexts(t *testing.T) {
	f := newFixture(t)
	add := func(rel, id, exe string) {
		info := map[string]any{"CFBundleIdentifier": id}
		if exe != "" {
			info["CFBundleExecutable"] = exe
			f.write("ov/files/"+kextsDir+"/"+rel+"/Contents/MacOS/"+exe, "\xcf\xfa\xed\xfe")
		}
		f.write("ov/files/"+kextsDir+"/"+rel+"/Contents/Info.plist", xml(t, info))
	}
	add("AppleHDA.kext", "com.apple.driver.AppleHDA", "AppleHDA")
	add("AppleHDA.kext/Contents/PlugIns/IOHDAFamily.kext", "com.apple.iokit.IOHDAFamily", "IOHDAFamily")
	add("IOHIDEventDriver.kext", "com.apple.iokit.IOHIDEventDriver", "") // no code
	order := []string{"com.apple.iokit.IOHDAFamily", "com.apple.driver.AppleHDA", "com.apple.iokit.IOHIDEventDriver"}
	b := f.bootOf()
	b.Kexts = &Kexts{f.path("ov"), order}
	f.written(b, f.kitOf())
	added := at(t, configOf(t, f.vols.EFI.Mount), "Kernel", "Add").([]any)[2:]
	for i, want := range [][2]string{{"AppleHDA.kext/Contents/PlugIns/IOHDAFamily.kext", "Contents/MacOS/IOHDAFamily"},
		{"AppleHDA.kext", "Contents/MacOS/AppleHDA"}, {"IOHIDEventDriver.kext", ""}} {
		k := added[i].(map[string]any)
		if k["BundlePath"] != want[0] || k["ExecutablePath"] != want[1] || k["Enabled"] != true || k["Arch"] != "x86_64" ||
			k["PlistPath"] != "Contents/Info.plist" || k["Comment"] != "hao Recovery: "+order[i] {
			t.Errorf("entry %d is %v", i, k)
		}
	}
	if !there(f.vols.EFI.Mount + "/" + kextsDir + "/AppleHDA.kext/Contents/PlugIns/IOHDAFamily.kext/Contents/Info.plist") {
		t.Error("a kext is not on the drive")
	}
	for _, bad := range []*Kexts{{f.path("ov"), append(order, "com.apple.missing")}, {f.path("none"), order}} {
		b.Kexts = bad
		if _, _, _, err := openCoreFiles(t.Context(), b); err == nil || !strings.Contains(err.Error(), "are not in") {
			t.Errorf("kexts that are missing: %v", err)
		}
	}
	c := config(false)
	e := &esp{files: map[string]*espFile{}}
	must(t, addKexts(t.Context(), c, e, Kexts{f.path("ov"), order[:1]}))
	if err := addKexts(t.Context(), c, e, Kexts{f.path("ov"), order[:1]}); err == nil {
		t.Error("a kext was added twice")
	}
}

func TestADamagedConfigIsRefusedBeforeAnythingIsWritten(t *testing.T) {
	f := newFixture(t)
	c := config(false)
	delete(c, "NVRAM")
	b := f.bootOf()
	b.OpenCore = tarOf(t, f.path("bad.tar"), "EFI/OC/OpenCore.efi", "MZ", configPath, xml(t, c), bootstrapPath, "x")
	d := f.open()
	err, _ := step(t, func(ctx context.Context, rep *work.Report) error { return d.WriteBoot(ctx, rep, b) })
	if s := stopOf(t, err); !strings.Contains(s.Why, "has no NVRAM") {
		t.Errorf("%+v", s)
	}
	if names := get[[]os.DirEntry](t)(os.ReadDir(f.vols.EFI.Mount)); len(names) > 0 {
		t.Errorf("written: %v", names)
	}
}
