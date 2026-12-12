package assemble

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/core/pyjson"
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/plan/jobs"
	"github.com/lythka/hao/plan/schema3"
)

func checkpointFixture(t *testing.T, volume, target string, stock *delta.StockManifest, src schema3.MapSource) *assembler {
	t.Helper()
	return &assembler{
		build: &Build{Schema3Source: src, StockManifests: map[delta.Part]*delta.StockManifest{stock.Part: stock}},
		cmd:   &commands{say: func(string) {}}, work: t.TempDir(),
		mounts: map[string]string{volume: target},
		deltas: delta.NewLedger("26B131", "25G342", "MacBookPro9,2"),
	}
}

func TestAssemblerOpenCoreCheckpoint(t *testing.T) {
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

	a := checkpointFixture(t, "esp", espRoot, stock, src)
	if len(plan.Selected) != 2 {
		t.Fatalf("expected 2 EFI patches, got %d", len(plan.Selected))
	}
	var late []string
	for _, entry := range plan.Selected {
		must(t, a.applySchema3Patch(ctx, nil, entry.Patch))
		for _, op := range entry.Patch.Late {
			late = append(late, op.Op)
		}
	}
	if strings.Join(late, ",") != "oc.bind-kernel-repairs,hao.stamp" {
		t.Fatalf("unexpected late operations: %v", late)
	}
	must(t, a.verifyStageCheckpoint(ctx, "esp", delta.PartEFI))
	gotCfg, err := os.ReadFile(filepath.Join(espRoot, "EFI", "OC", "config.plist"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gotCfg), "HaoExec.kext") {
		t.Fatalf("expected HaoExec.kext in applied config.plist:\n%s", string(gotCfg))
	}
}

func TestAssemblerSchema3DirectRecipesAndPosts(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	sysDir := filepath.Join(dir, "mnt/system")
	dataDir := filepath.Join(dir, "mnt/data")
	espDir := filepath.Join(dir, "mnt/esp")
	for _, d := range []string{sysDir, dataDir, espDir} {
		must(t, os.MkdirAll(d, 0o755))
	}
	must(t, os.MkdirAll(filepath.Join(sysDir, "System/Library"), 0o755))
	must(t, os.WriteFile(filepath.Join(sysDir, "System/Library/Keep.dylib"), []byte("stock"), 0o644))

	sysStock, err := delta.SnapshotRoot(ctx, delta.PartSystem, "26B131", sysDir, delta.DefaultIgnorePrefixes)
	must(t, err)
	espStock, err := delta.SnapshotRoot(ctx, delta.PartEFI, "26B131", espDir, delta.DefaultIgnorePrefixes)
	must(t, err)

	anyReq := schema3.Requires{
		OS:       schema3.Constraint{Any: true},
		Donor:    schema3.Constraint{Any: true},
		CPU:      schema3.Constraint{Any: true},
		GPU:      schema3.Constraint{Any: true},
		Firmware: schema3.Constraint{Any: true},
	}
	plan, err := schema3.Plan([]*schema3.Patch{
		{
			Schema: schema3.SchemaVersion, ID: "sys-shim", Version: 1, Summary: "install system shim",
			Status: delta.StatusTested, Pack: "base", Stage: schema3.StageOCLPHook, Part: delta.PartSystem, Requires: anyReq,
			Install: []schema3.InstallItem{{
				To: "usr/lib/libshim.dylib", From: "artifact:shim", Mode: "0755",
				Origin: schema3.Origin{Kind: "hao", Name: "shim"}, Reason: "test shim",
			}},
		},
		{
			Schema: schema3.SchemaVersion, ID: "efi-boot", Version: 1, Summary: "install efi file",
			Status: delta.StatusTested, Pack: "base", Stage: schema3.StageEFI, Part: delta.PartEFI, Requires: anyReq,
			Install: []schema3.InstallItem{{
				To: "EFI/BOOT/BOOTx64.efi", From: "opencore:BOOTx64.efi", Mode: "0644",
				Origin: schema3.Origin{Kind: "opencore", Name: "boot"}, Reason: "test boot",
			}},
		},
	}, schema3.TargetEnv{OS: "26B131", Donor: "25G342"}, schema3.SelectOptions{})
	must(t, err)
	planFile := filepath.Join(dir, "schema3-plan.json")
	must(t, schema3.WritePlanFile(planFile, plan))

	c := fixtureConfig(t, dir).
		with("hooks", []any{}).
		with("posts", []any{}).
		with("schema3", pyjson.New().Set("plan", planFile))

	b := &Build{
		Config:   c,
		Runner:   &imageFake{},
		CheckKit: Unchecked("schema3 test"),
		VolGroup: "/staged/volgroup",
		Schema3Source: schema3.MapSource{
			"artifact:shim":        []byte("shim-bytes"),
			"opencore:BOOTx64.efi": []byte("boot-bytes"),
		},
		StockManifests: map[delta.Part]*delta.StockManifest{
			delta.PartSystem: sysStock,
			delta.PartEFI:    espStock,
		},
	}
	a, _, err := b.prepare()
	must(t, err)
	a.mounts["system"] = sysDir
	a.mounts["data"] = dataDir
	a.mounts["esp"] = espDir
	a.mounted = []string{"system", "data", "esp"}
	must(t, os.MkdirAll(a.work, 0o755))
	a.cmd = &commands{runner: b.Runner, work: a.work, now: b.now, say: func(string) {}}

	// Execute recipes stage (direct schema3 apply + Zero Unexplained Diffs checkpoint).
	must(t, inStep(t, func(ctx context.Context, _ *work.Report) error {
		a.run = &jobs.Run{}
		if err := a.applySchema3Patch(ctx, nil, a.schema3Patch("sys-shim")); err != nil {
			return err
		}
		if err := a.verifyStageCheckpoint(ctx, "system", delta.PartSystem); err != nil {
			return err
		}
		if err := a.applySchema3Patch(ctx, nil, a.schema3Patch("efi-boot")); err != nil {
			return err
		}
		return a.verifyStageCheckpoint(ctx, "esp", delta.PartEFI)
	}))

	// Verify both delta files were written cleanly to work/deltas/.
	sysDelta, err := delta.ReadFile(filepath.Join(a.work, "deltas", "system.delta.json"))
	must(t, err)
	if len(sysDelta.Entries) != 1 || sysDelta.Entries[0].Path != "usr/lib/libshim.dylib" {
		t.Fatalf("unexpected system delta: %+v", sysDelta.Entries)
	}
	efiDelta, err := delta.ReadFile(filepath.Join(a.work, "deltas", "efi.delta.json"))
	must(t, err)
	if len(efiDelta.Entries) != 1 || efiDelta.Entries[0].Path != "EFI/BOOT/BOOTx64.efi" {
		t.Fatalf("unexpected efi delta: %+v", efiDelta.Entries)
	}
}
