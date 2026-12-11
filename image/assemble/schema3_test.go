package assemble

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao/patcher/delta"
	"github.com/lythka/hao/patcher/schema3"
)

func TestApplySchema3StageDirectNoOverlayAndZeroDrift(t *testing.T) {
	ctx := context.Background()
	repoRoot := filepath.Join("..", "..")

	ocBase, err := schema3.LoadFile(filepath.Join(repoRoot, "patches", "efi", "opencore-base.patch.json"))
	if err != nil {
		t.Fatalf("load opencore-base: %v", err)
	}
	haoOC, err := schema3.LoadFile(filepath.Join(repoRoot, "patches", "efi", "hao-opencore.patch.json"))
	if err != nil {
		t.Fatalf("load hao-opencore: %v", err)
	}

	env := schema3.TargetEnv{OS: "26B131", Donor: "25G342", CPU: "x86_64", GPU: "intel-ivb", Firmware: "none"}
	plan, err := schema3.Plan([]*schema3.Patch{haoOC, ocBase}, env, schema3.SelectOptions{Release: true})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}

	espRoot := t.TempDir()
	stock, err := delta.SnapshotRoot(ctx, delta.PartEFI, "26B131", espRoot, nil)
	if err != nil {
		t.Fatalf("SnapshotRoot: %v", err)
	}
	led := delta.NewLedger("26B131", "25G342", "MacBookPro9,2")

	baseConfig := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Kernel</key><dict><key>Add</key><array>
		<dict><key>BundlePath</key><string>RSRHelper.kext</string><key>Enabled</key><true/></dict>
		<dict><key>BundlePath</key><string>KDKlessWorkaround.kext</string><key>Enabled</key><true/></dict>
		<dict><key>BundlePath</key><string>CatalinaIntelI210Ethernet.kext</string><key>Enabled</key><true/></dict>
	</array><key>Patch</key><array/></dict>
	<key>Misc</key><dict><key>Debug</key><dict><key>AppleDebug</key><true/><key>Target</key><integer>3</integer></dict></dict>
	<key>NVRAM</key><dict>
		<key>Add</key><dict><key>7C436110-AB2A-4BBB-A880-FE41995C9F82</key><dict><key>boot-args</key><string></string></dict></dict>
		<key>Delete</key><dict><key>7C436110-AB2A-4BBB-A880-FE41995C9F82</key><array/></dict>
	</dict>
</dict>
</plist>
`
	src := schema3.MapSource{
		"opencore:X64/EFI/BOOT/BOOTx64.efi":                      []byte("bootx64"),
		"opencore:X64/EFI/OC/OpenCore.efi":                       []byte("opencore"),
		"opencore:X64/EFI/OC/Drivers/OpenRuntime.efi":            []byte("openruntime"),
		"opencore:X64/EFI/OC/Drivers/OpenHfsPlus.efi":            []byte("openhfsplus"),
		"opencore:base/config.plist":                             []byte(baseConfig),
		"generated:hao-opencore/EFI/OC/Kexts/IntelCommpage.kext": []byte("ic-kext"),
		"artifact:hao_runtime":                                   []byte("haoexec-kext"),
	}

	res, err := ApplySchema3Stage(ctx, plan, schema3.StageEFI, espRoot, stock, led, src)
	if err != nil {
		t.Fatalf("ApplySchema3Stage(efi): %v", err)
	}
	if len(res.Applied) != 2 {
		t.Fatalf("expected 2 applied EFI patches, got %d", len(res.Applied))
	}
	if len(res.LateOps) != 2 {
		t.Fatalf("expected 2 late ops (oc.bind-kernel-repairs + hao.stamp), got %+v", res.LateOps)
	}
	if res.Checkpoint == nil || len(res.Checkpoint.Findings) != 0 {
		t.Fatalf("expected clean checkpoint with 0 findings, got %+v", res.Checkpoint)
	}
	gotCfg, err := os.ReadFile(filepath.Join(espRoot, "EFI", "OC", "config.plist"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gotCfg), "HaoExec.kext") {
		t.Fatalf("expected HaoExec.kext in applied config.plist:\n%s", string(gotCfg))
	}
}
