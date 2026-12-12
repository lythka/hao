package assemble

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/lythka/hao/core/delta"
	diskimg "github.com/lythka/hao/disk/image"
	"github.com/lythka/hao/plan/schema3"
)

func TestPartForVolumePath(t *testing.T) {
	cases := []struct {
		vol, path string
		want      delta.Part
	}{
		{"system", "usr/lib/libhd4000-planes.dylib", delta.PartSystem},
		{"system", "System/Library/Kernels/kernel", delta.PartKernel},
		{"system", "System/Library/KernelCollections/BootKernelExtensions.kc", delta.PartKernel},
		{"system", "System/Volumes/Preboot/Cryptexes/OS/System/Library/dyld/dyld_shared_cache_x86_64", delta.PartCryptex},
		{"data", "private/var/db/hao/install-record.json", delta.PartData},
		{"preboot", "UUID/System/Library/CoreServices/boot.efi", delta.PartPreboot},
		{"recovery", "UUID/BaseSystem.dmg", delta.PartRecovery},
		{"esp", "EFI/OC/config.plist", delta.PartEFI},
		{"efi", "EFI/OC/config.plist", delta.PartEFI},
	}
	for _, tc := range cases {
		if got := diskimg.PartForVolumePath(tc.vol, tc.path); got != tc.want {
			t.Errorf("diskimg.PartForVolumePath(%q, %q) = %q, want %q", tc.vol, tc.path, got, tc.want)
		}
	}
}

func TestSchema3InstallDeltaCheckpoint(t *testing.T) {
	ctx := context.Background()
	target := t.TempDir()

	// 1. Seed a pristine "stock" System tree and capture its StockManifest.
	seed := func(rel, content string) string {
		full := filepath.Join(target, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(content))
		return hex.EncodeToString(sum[:])
	}
	seed("System/Library/Keep.dylib", "stock-keep")
	seed("System/Library/Driver.dylib", "stock-driver")

	stock, err := delta.SnapshotRoot(ctx, delta.PartSystem, "26B131", target, delta.DefaultIgnorePrefixes)
	if err != nil {
		t.Fatal(err)
	}

	// 2. Build a schema: 3 patch installing one new shim and replacing Driver.dylib (zero overlays).
	anyReq := schema3.Requires{
		OS:       schema3.Constraint{Any: true},
		Donor:    schema3.Constraint{Any: true},
		CPU:      schema3.Constraint{Any: true},
		GPU:      schema3.Constraint{Any: true},
		Firmware: schema3.Constraint{Any: true},
	}
	p := &schema3.Patch{
		Schema:   schema3.SchemaVersion,
		ID:       "hd4000-planes",
		Version:  1,
		Summary:  "install shim and replace driver",
		Status:   delta.StatusTested,
		Pack:     "intel-hd4000",
		Stage:    schema3.StageOCLPHook,
		Part:     delta.PartSystem,
		Requires: anyReq,
		Install: []schema3.InstallItem{
			{
				To:     "usr/lib/libhd4000-planes.dylib",
				From:   "artifact:hd4000_planes",
				Mode:   "755",
				Origin: schema3.Origin{Kind: "hao", Name: "hd4000-planes"},
				Reason: "install HD4000 planes shim",
			},
			{
				To:     "System/Library/Driver.dylib",
				From:   "artifact:driver",
				Mode:   "0755",
				Origin: schema3.Origin{Kind: "hao", Name: "driver"},
				Reason: "replace stock driver",
			},
		},
	}
	plan, err := schema3.Plan([]*schema3.Patch{p}, schema3.TargetEnv{OS: "26B131", Donor: "25G342"}, schema3.SelectOptions{})
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	src := schema3.MapSource{
		"artifact:hd4000_planes": []byte("hd4000-shim-bytes"),
		"artifact:driver":        []byte("patched-driver-bytes"),
	}

	// 3. Apply directly via ApplySchema3Stage and verify 0 unexplained diffs.
	led := delta.NewLedger("26B131", "25G342", "MacBookPro9,2")
	res, err := ApplySchema3Stage(ctx, plan, schema3.StageOCLPHook, target, stock, led, src)
	if err != nil {
		t.Fatalf("ApplySchema3Stage: %v", err)
	}
	if res.Checkpoint.Declared != (delta.Counts{Added: 1, Replaced: 1, Total: 2}) {
		t.Fatalf("unexpected delta counts: %+v", res.Checkpoint.Declared)
	}

	// 4. Write delta.json to disk and confirm round-trip read.
	outDir := filepath.Join(t.TempDir(), "deltas")
	written, err := led.WriteAll(outDir)
	if err != nil || len(written) != 1 {
		t.Fatalf("WriteAll: written=%v err=%v", written, err)
	}
	if _, err := delta.ReadFile(written[0]); err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	// Tamper with permissions without changing bytes on a new, replaced and untouched file.
	for _, rel := range []string{"usr/lib/libhd4000-planes.dylib", "System/Library/Driver.dylib", "System/Library/Keep.dylib"} {
		full := filepath.Join(target, rel)
		st, err := os.Stat(full)
		if err != nil {
			t.Fatal(err)
		}
		must(t, os.Chmod(full, 0600))
		_, err = diskimg.VerifyPartCheckpoint(ctx, stock, target, led)
		var drift *delta.DriftError
		if !errors.As(err, &drift) || len(drift.Report.Findings) != 1 || drift.Report.Findings[0].Kind != delta.FindingModeMismatch || drift.Report.Findings[0].Path != rel {
			t.Fatalf("expected mode drift at %s, got %v", rel, err)
		}
		must(t, os.Chmod(full, st.Mode().Perm()))
	}

	// 5. Drop an undeclared stray file onto target -> checkpoint MUST fail!
	seed("usr/local/unexplained.bin", "sneaky")
	_, err = diskimg.VerifyPartCheckpoint(ctx, stock, target, led)
	var drift *delta.DriftError
	if !errors.As(err, &drift) || len(drift.Report.Findings) != 1 || drift.Report.Findings[0].Kind != delta.FindingUnexplainedAdded {
		t.Fatalf("expected unexplained_added drift error, got: %v", err)
	}
}
