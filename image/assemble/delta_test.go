package assemble

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/lythka/hao/patcher/delta"
	"github.com/lythka/hao/patcher/overlay"
)

func TestPartForVolumePath(t *testing.T) {
	cases := []struct {
		vol, path string
		want      delta.Part
	}{
		{overlay.System, "usr/lib/libhd4000-planes.dylib", delta.PartSystem},
		{overlay.System, "System/Library/Kernels/kernel", delta.PartKernel},
		{overlay.System, "System/Library/KernelCollections/BootKernelExtensions.kc", delta.PartKernel},
		{overlay.System, "System/Volumes/Preboot/Cryptexes/OS/System/Library/dyld/dyld_shared_cache_x86_64", delta.PartCryptex},
		{overlay.Data, "private/var/db/hao/install-record.json", delta.PartData},
		{"preboot", "UUID/System/Library/CoreServices/boot.efi", delta.PartPreboot},
		{"recovery", "UUID/BaseSystem.dmg", delta.PartRecovery},
		{overlay.ESP, "EFI/OC/config.plist", delta.PartEFI},
	}
	for _, tc := range cases {
		if got := PartForVolumePath(tc.vol, tc.path); got != tc.want {
			t.Errorf("PartForVolumePath(%q, %q) = %q, want %q", tc.vol, tc.path, got, tc.want)
		}
	}
}

func TestOverlayInstallDeltaCheckpoint(t *testing.T) {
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

	// 2. Build a synthetic overlay folder installing one new shim and replacing Driver.dylib.
	ovDir := t.TempDir()
	filesDir := filepath.Join(ovDir, "files")
	writeOv := func(rel, content string) string {
		full := filepath.Join(filesDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(content))
		return hex.EncodeToString(sum[:])
	}
	shimSHA := writeOv("usr/lib/libhd4000-planes.dylib", "hd4000-shim-bytes")
	drvSHA := writeOv("System/Library/Driver.dylib", "patched-driver-bytes")

	manifest := map[string]any{
		"format": 1,
		"pack":   "hd4000-planes",
		"phase":  "installer",
		"files": map[string]any{
			"usr/lib/libhd4000-planes.dylib": map[string]any{"sha256": shimSHA, "mode": "0755"},
			"System/Library/Driver.dylib":    map[string]any{"sha256": drvSHA, "mode": "0755"},
		},
	}
	rawMan, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(ovDir, "manifest.json"), rawMan, 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. Apply overlay onto target and record into delta.Ledger.
	rec, err := overlay.ApplyOverlays(ctx, []string{ovDir}, target, nil)
	if err != nil {
		t.Fatalf("ApplyOverlays: %v", err)
	}
	led := delta.NewLedger("26B131", "25G342", "MacBookPro9,2")
	led.AttachStock(stock)
	if err := RecordOverlayDelta(led, nil, rec); err != nil {
		t.Fatalf("RecordOverlayDelta: %v", err)
	}

	// 4. Hard Invariant checkpoint MUST pass with 0 unexplained diffs!
	rep, err := VerifyPartCheckpoint(ctx, stock, target, led)
	if err != nil {
		t.Fatalf("expected clean checkpoint, got: %v", err)
	}
	if rep.Declared != (delta.Counts{Added: 1, Replaced: 1, Total: 2}) {
		t.Fatalf("unexpected delta counts: %+v", rep.Declared)
	}

	// 5. Write delta.json to disk and confirm round-trip read.
	outDir := filepath.Join(t.TempDir(), "deltas")
	written, err := led.WriteAll(outDir)
	if err != nil || len(written) != 1 {
		t.Fatalf("WriteAll: written=%v err=%v", written, err)
	}
	if _, err := delta.ReadFile(written[0]); err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	// 6. Drop an undeclared stray file onto target -> checkpoint MUST fail!
	seed("usr/local/unexplained.bin", "sneaky")
	_, err = VerifyPartCheckpoint(ctx, stock, target, led)
	var drift *delta.DriftError
	if !errors.As(err, &drift) || len(drift.Report.Findings) != 1 || drift.Report.Findings[0].Kind != delta.FindingUnexplainedAdded {
		t.Fatalf("expected unexplained_added drift error, got: %v", err)
	}
}
