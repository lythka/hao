package opencore

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/plist"
	"github.com/lythka/hao/core/producer"
)

func makeZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeOCLPTar(t *testing.T, path string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tw := tar.NewWriter(f)
	for zpath, files := range map[string]map[string]string{
		liluZip:      {"Lilu.kext/Contents/Info.plist": "lilu-plist", "Lilu.kext/Contents/MacOS/Lilu": "lilu-bin"},
		cryptexFixup: {"CryptexFixup.kext/Contents/Info.plist": "cf-plist", "CryptexFixup.kext/Contents/MacOS/CryptexFixup": "cf-bin"},
	} {
		data := makeZip(t, files)
		if err := tw.WriteHeader(&tar.Header{Name: zpath, Mode: 0o644, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestGeneric(t *testing.T) {
	dir := t.TempDir()
	espDir := filepath.Join(dir, "esp")
	refDir := filepath.Join(dir, "ref")
	mustMk := func(p string) {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mustMk(filepath.Join(espDir, "EFI/OC/Kexts/Lilu.kext/Contents"))
	mustMk(filepath.Join(refDir, "EFI/OC/Kexts/VirtualSMC.kext/Contents/MacOS"))
	if err := os.WriteFile(filepath.Join(refDir, "EFI/OC/Kexts/VirtualSMC.kext/Contents/MacOS/VirtualSMC"), []byte("smc-bin"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := map[string]any{
		"Booter": map[string]any{"Quirks": map[string]any{"AvoidRuntimeDefrag": false, "OnlyHere": false}},
		"Kernel": map[string]any{
			"Quirks": map[string]any{"ProvideCurrentCpuInfo": false},
			"Add":    []any{map[string]any{"BundlePath": "Lilu.kext", "Enabled": true}},
		},
		"UEFI":         map[string]any{"Quirks": map[string]any{"ReleaseUsbOwnership": false}},
		"PlatformInfo": map[string]any{"Generic": map[string]any{}},
		"NVRAM":        map[string]any{"Add": map[string]any{apple: map[string]any{"boot-args": "-v"}}},
	}
	ref := map[string]any{
		"Booter": map[string]any{"Quirks": map[string]any{"AvoidRuntimeDefrag": true, "UnknownQuirk": true}},
		"Kernel": map[string]any{
			"Quirks": map[string]any{"ProvideCurrentCpuInfo": true},
			"Add":    []any{map[string]any{"BundlePath": smcKext, "Enabled": false, "ExecutablePath": "Contents/MacOS/VirtualSMC"}},
		},
		"UEFI": map[string]any{"Quirks": map[string]any{"ReleaseUsbOwnership": true}},
	}
	for dst, val := range map[string]any{
		filepath.Join(espDir, Config): cfg,
		filepath.Join(refDir, Config): ref,
	} {
		b, err := plist.WritePlist(val, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tarPath := filepath.Join(dir, "oclp.tar")
	makeOCLPTar(t, tarPath)

	esp, err := os.OpenRoot(espDir)
	if err != nil {
		t.Fatal(err)
	}
	defer esp.Close()
	refRoot, err := os.OpenRoot(refDir)
	if err != nil {
		t.Fatal(err)
	}
	defer refRoot.Close()

	line, err := genericTo(esp, esp, refRoot, tarPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(line, "SMBIOS iMac20,1 (new identity)") || !strings.Contains(line, forceAVXArg) {
		t.Fatalf("unexpected summary: %s", line)
	}
	for _, p := range []string{
		"EFI/OC/Kexts/VirtualSMC.kext/Contents/MacOS/VirtualSMC",
		"EFI/OC/Kexts/Lilu.kext/Contents/MacOS/Lilu",
		"EFI/OC/Kexts/CryptexFixup.kext/Contents/MacOS/CryptexFixup",
	} {
		if _, err := esp.Stat(p); err != nil {
			t.Errorf("missing %s: %v", p, err)
		}
	}
	raw, err := esp.ReadFile(Config)
	if err != nil {
		t.Fatal(err)
	}
	v, _, err := plist.ReadPlist(raw)
	if err != nil {
		t.Fatal(err)
	}
	got := v.(*plist.PlistDict)
	if gotArgs, _ := getDotted(got, "NVRAM.Add."+apple+".boot-args").(string); gotArgs != "-v -crypt_force_avx" {
		t.Errorf("boot-args = %q", gotArgs)
	}
	if gotProd, _ := getDotted(got, "PlatformInfo.Generic.SystemProductName").(string); gotProd != genericProduct {
		t.Errorf("product = %q", gotProd)
	}
	// Second run keeps identity
	line2, err := genericTo(esp, esp, refRoot, tarPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(line2, "identity kept") {
		t.Errorf("second run did not keep identity: %s", line2)
	}
}

func TestMergeBack(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "EFI/OC"), 0o755); err != nil {
		t.Fatal(err)
	}
	yours := map[string]any{
		"ACPI":             map[string]any{"Add": []any{"SSDT-EC.aml"}},
		"Booter":           map[string]any{"Quirks": map[string]any{"RebuildAppleMemoryMap": true}},
		"DeviceProperties": map[string]any{},
		"PlatformInfo":     map[string]any{"Generic": map[string]any{"SystemProductName": "MacBookPro14,1"}},
		"UEFI":             map[string]any{"Drivers": []any{"OpenRuntime.efi"}},
		"Kernel":           map[string]any{"Block": []any{}, "Emulate": map[string]any{}, "Force": []any{}},
		"NVRAM": map[string]any{
			"Add":    map[string]any{apple: map[string]any{"boot-args": "keepsyms=1 debug=0x144"}},
			"Delete": map[string]any{apple: []any{"csr-active-config", "boot-args"}},
		},
	}
	cfg := map[string]any{
		"ACPI":             map[string]any{"Add": []any{"SSDT-EC.aml"}},
		"Booter":           map[string]any{"Quirks": map[string]any{"RebuildAppleMemoryMap": true}},
		"DeviceProperties": map[string]any{},
		"PlatformInfo":     map[string]any{"Generic": map[string]any{"SystemProductName": "MacBookPro14,1"}},
		"UEFI":             map[string]any{"Drivers": []any{"OpenRuntime.efi"}},
		"Kernel":           map[string]any{"Block": []any{}, "Emulate": map[string]any{}, "Force": []any{}},
		"NVRAM": map[string]any{
			"Add":    map[string]any{apple: map[string]any{"boot-args": "debug=0x100 amfi=0x80"}},
			"Delete": map[string]any{apple: []any{"boot-args", "prev-lang:kbd"}},
		},
	}
	write := func(name string, v any) {
		b, err := plist.WritePlist(v, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(YoursConfig, yours)
	write(Config, cfg)

	esp, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer esp.Close()

	var mergeProd producer.Producer
	for _, p := range Producers(nil) {
		if p.Spec().Name == producer.OpOpenCoreMergeBack {
			mergeProd = p
		}
	}
	res, err := mergeProd.Run(t.Context(), producer.Request{
		Views:    map[string]artifact.View{"esp": artifact.WrapRoot("esp", esp)},
		StageDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Join(res.Lines, "\n")
	wantArgs := "keepsyms=1 debug=0x144 amfi=0x80 -crypt_force_avx"
	if !strings.Contains(line, wantArgs) {
		t.Errorf("got %s, want %q", line, wantArgs)
	}
	// Protected section tamper is refused
	cfg["ACPI"] = map[string]any{"Add": []any{"TAMPERED.aml"}}
	write(Config, cfg)
	if _, err := mergeProd.Run(t.Context(), producer.Request{
		Views:    map[string]artifact.View{"esp": artifact.WrapRoot("esp", esp)},
		StageDir: t.TempDir(),
	}); err == nil || !strings.Contains(err.Error(), "ACPI changed: refused") {
		t.Fatalf("expected refusal, got %v", err)
	}
}
