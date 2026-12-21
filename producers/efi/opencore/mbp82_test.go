package opencore

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"howett.net/plist"
)

func TestApplyMBP82GPUModeIGPUAndDGPURoundTrip(t *testing.T) {
	base := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Kernel</key>
	<dict>
		<key>Add</key>
		<array/>
		<key>Block</key>
		<array/>
	</dict>
	<key>Misc</key>
	<dict>
		<key>Security</key>
		<dict/>
	</dict>
	<key>NVRAM</key>
	<dict>
		<key>Add</key>
		<dict>
			<key>7C436110-AB2A-4BBB-A880-FE41995C9F82</key>
			<dict>
				<key>boot-args</key>
				<string>keepsyms=1 -lilubetaall dart=0</string>
			</dict>
		</dict>
		<key>Delete</key>
		<dict>
			<key>7C436110-AB2A-4BBB-A880-FE41995C9F82</key>
			<array>
				<string>boot-args</string>
			</array>
		</dict>
		<key>WriteFlash</key>
		<true/>
	</dict>
</dict>
</plist>`

	igpuRaw, err := applyMBP82GPUMode([]byte(base), "igpu")
	if err != nil {
		t.Fatalf("applyMBP82GPUMode(igpu): %v", err)
	}
	var igpuCfg map[string]any
	if _, err := plist.Unmarshal(igpuRaw, &igpuCfg); err != nil {
		t.Fatalf("unmarshal igpu config: %v", err)
	}
	ba, _ := section(igpuCfg, "NVRAM", "Add", nvAppleGUID)["boot-args"].(string)
	if !strings.Contains(ba, "-igpudemux") {
		t.Fatalf("expected -igpudemux in boot-args, got %q", ba)
	}
	igpuProps := section(igpuCfg, "DeviceProperties", "Add", igpuPCIPath)
	dl, _ := igpuProps["AAPL00,DualLink"].([]byte)
	if !bytes.Equal(dl, []byte{1, 0, 0, 0}) {
		t.Fatalf("expected AAPL00,DualLink=01000000, got %x", dl)
	}
	if section(igpuCfg, "DeviceProperties", "Add", dgpuPCIPath)["IOName"] != "Dortania Disabled Card" {
		t.Fatalf("expected GFX0 disabled in igpu mode")
	}
	if section(igpuCfg, "DeviceProperties", "Add", dgpuHDAPCIPath)["IOName"] != "Dortania Disabled Card" {
		t.Fatalf("expected HDAU disabled in igpu mode")
	}

	var blockerDoc map[string]any
	if _, err := plist.Unmarshal([]byte(igpuDemuxBlockerPlistXML), &blockerDoc); err != nil {
		t.Fatalf("invalid igpuDemuxBlockerPlistXML: %v", err)
	}

	espDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(espDir, "EFI/OC/Kexts/IGPUDemuxBlocker.kext/Contents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(espDir, Config), igpuRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(espDir, "EFI/OC/Kexts/IGPUDemuxBlocker.kext/Contents/Info.plist"), []byte(igpuDemuxBlockerPlistXML), 0o644); err != nil {
		t.Fatal(err)
	}
	targetRaw, err := os.ReadFile(filepath.Join("..", "..", "..", "release", "targets", "mbp82.json"))
	if err != nil {
		t.Fatal(err)
	}
	var targetDoc struct {
		PlatformData json.RawMessage `json:"platform_data"`
	}
	if err := json.Unmarshal(targetRaw, &targetDoc); err != nil {
		t.Fatal(err)
	}
	espRoot, err := os.OpenRoot(espDir)
	if err != nil {
		t.Fatal(err)
	}
	defer espRoot.Close()
	dataBase := filepath.Join("..", "..", "..", "internal", "install", "efi", "opencore", "data")
	reasonsRoot, err := os.OpenRoot(dataBase)
	if err != nil {
		t.Fatal(err)
	}
	defer reasonsRoot.Close()
	if err := Audit(context.Background(), espRoot, reasonsRoot, targetDoc.PlatformData); err != nil {
		t.Fatalf("Audit failed on mbp82 igpu config: %v", err)
	}

	dgpuRaw, err := applyMBP82GPUMode(igpuRaw, "dgpu")
	if err != nil {
		t.Fatalf("applyMBP82GPUMode(dgpu): %v", err)
	}
	var dgpuCfg map[string]any
	if _, err := plist.Unmarshal(dgpuRaw, &dgpuCfg); err != nil {
		t.Fatal(err)
	}
	dgpuArgs, _ := section(dgpuCfg, "NVRAM", "Add", nvAppleGUID)["boot-args"].(string)
	if strings.Contains(dgpuArgs, "-igpudemux") {
		t.Fatalf("expected -igpudemux stripped in dgpu mode, got %q", dgpuArgs)
	}
	if len(section(dgpuCfg, "DeviceProperties", "Add")) != 0 {
		t.Fatalf("expected GPU DeviceProperties cleared in dgpu mode, got %v", section(dgpuCfg, "DeviceProperties", "Add"))
	}
}
