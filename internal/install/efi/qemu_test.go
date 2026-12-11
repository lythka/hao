package efi

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makeTestZip(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTestTar(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, content := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestMakeQEMUReference(t *testing.T) {
	dir := t.TempDir()
	ocPath := filepath.Join(dir, "OpenCore.zip")
	if err := os.WriteFile(ocPath, makeTestZip(t, map[string]string{
		"X64/EFI/BOOT/BOOTx64.efi":        "bootx64",
		"X64/EFI/BOOT/.contentVisibility": "Auxiliary",
		"X64/EFI/OC/OpenCore.efi":         "opencore",
		"X64/EFI/OC/Drivers/OpenRuntime.efi": "openruntime",
	}), 0o644); err != nil {
		t.Fatal(err)
	}

	oclpPath := filepath.Join(dir, "oclp-source.tar")
	if err := os.WriteFile(oclpPath, makeTestTar(t, map[string][]byte{
		"payloads/Drivers/apfs_aligned.efi":                                      []byte("apfs"),
		"payloads/Kexts/Misc/AppleIntelCPUPowerManagement-v1.0.0.zip":            makeTestZip(t, map[string]string{"AppleIntelCPUPowerManagement.kext/Contents/Info.plist": "aicpm"}),
		"payloads/Kexts/Misc/AppleIntelCPUPowerManagementClient-v1.0.0.zip":      makeTestZip(t, map[string]string{"AppleIntelCPUPowerManagementClient.kext/Contents/Info.plist": "aicpmc"}),
		"payloads/Kexts/Acidanthera/Lilu-v1.7.2-RELEASE.zip":                     makeTestZip(t, map[string]string{"Lilu.kext/Contents/Info.plist": "lilu", "Lilu.kext.dSYM/Contents/Info.plist": "skip"}),
	}), 0o644); err != nil {
		t.Fatal(err)
	}

	vsmcPath := filepath.Join(dir, "VirtualSMC.zip")
	if err := os.WriteFile(vsmcPath, makeTestZip(t, map[string]string{
		"Kexts/VirtualSMC.kext/Contents/Info.plist": "vsmc",
		"__MACOSX/Kexts/VirtualSMC.kext/._Info.plist": "skip",
	}), 0o644); err != nil {
		t.Fatal(err)
	}

	hfsPath := filepath.Join(dir, "HfsPlus.efi")
	if err := os.WriteFile(hfsPath, []byte("hfsplus"), 0o644); err != nil {
		t.Fatal(err)
	}

	blankPlist := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict><key>PlatformInfo</key><dict><key>Generic</key><dict>
<key>SystemSerialNumber</key><string></string>
<key>MLB</key><string></string>
<key>SystemUUID</key><string></string>
<key>ROM</key><data>AAAAAAAA</data>
</dict></dict></dict></plist>`
	cfgPath := filepath.Join(dir, "qemu-reference.plist")
	if err := os.WriteFile(cfgPath, []byte(blankPlist), 0o644); err != nil {
		t.Fatal(err)
	}

	outDir := filepath.Join(dir, "qemu-ref")
	if err := MakeQEMUReference(context.Background(), nil, QEMUConfig{
		Out:        outDir,
		OpenCore:   ocPath,
		OCLPSource: oclpPath,
		HFSPlus:    hfsPath,
		VirtualSMC: vsmcPath,
		ConfigPath: cfgPath,
	}); err != nil {
		t.Fatalf("MakeQEMUReference: %v", err)
	}

	for rel, want := range map[string]string{
		"EFI/BOOT/BOOTx64.efi":                                                 "bootx64",
		"EFI/OC/OpenCore.efi":                                                  "opencore",
		"EFI/OC/Drivers/apfs_aligned.efi":                                      "apfs",
		"EFI/OC/Drivers/HfsPlus.efi":                                           "hfsplus",
		"EFI/OC/Kexts/Lilu.kext/Contents/Info.plist":                           "lilu",
		"EFI/OC/Kexts/VirtualSMC.kext/Contents/Info.plist":                     "vsmc",
		"EFI/OC/Kexts/AppleIntelCPUPowerManagement.kext/Contents/Info.plist":   "aicpm",
		"EFI/OC/Kexts/AppleIntelCPUPowerManagementClient.kext/Contents/Info.plist": "aicpmc",
	} {
		got, err := os.ReadFile(filepath.Join(outDir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("missing %s: %v", rel, err)
		}
		if string(got) != want {
			t.Errorf("%s = %q, want %q", rel, got, want)
		}
	}

	// Non-blank machine identity must be refused.
	badPlist := strings.ReplaceAll(blankPlist, "<string></string>", "<string>C02FAKE12345</string>")
	badCfg := filepath.Join(dir, "bad.plist")
	if err := os.WriteFile(badCfg, []byte(badPlist), 0o644); err != nil {
		t.Fatal(err)
	}
	err := MakeQEMUReference(context.Background(), nil, QEMUConfig{
		Out:        filepath.Join(dir, "qemu-bad"),
		OpenCore:   ocPath,
		OCLPSource: oclpPath,
		HFSPlus:    hfsPath,
		VirtualSMC: vsmcPath,
		ConfigPath: badCfg,
	})
	if err == nil || !strings.Contains(err.Error(), "machine identity") {
		t.Fatalf("expected machine identity refusal, got %v", err)
	}
}
