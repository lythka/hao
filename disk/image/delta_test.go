package image

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/core/work"
)

func TestApplyDeltaAndVerifyCheckpoint(t *testing.T) {
	ctx := context.Background()
	mount := t.TempDir()
	stage := t.TempDir()

	// Seed pristine stock tree.
	cfgPath := filepath.Join(mount, "EFI/OC/config.plist")
	stalePath := filepath.Join(mount, "EFI/OC/old.txt")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte("stock-cfg"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stalePath, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}

	stock, err := delta.SnapshotRoot(ctx, delta.PartEFI, "26B131", mount, delta.DefaultIgnorePrefixes)
	if err != nil {
		t.Fatal(err)
	}
	led := delta.NewLedger("26B131", "25G342", "mbp92")
	led.AttachStock(stock)

	// Stage modified config + added kext.
	newCfg := []byte("patched-cfg")
	kext := []byte("kext-bytes")
	for rel, body := range map[string][]byte{
		"EFI/OC/config.plist":                         newCfg,
		"EFI/OC/Kexts/Test.kext/Contents/Info.plist": kext,
	} {
		p := filepath.Join(stage, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	d := &delta.Delta{
		Part: delta.PartEFI,
		Entries: []delta.Entry{
			{Path: "EFI/OC/config.plist", Verb: delta.VerbModified, SHA256: work.SHA256(newCfg), Mode: "0644", Ops: []string{"plist.edit"}, Reason: "update config"},
			{Path: "EFI/OC/Kexts/Test.kext/Contents/Info.plist", Verb: delta.VerbAdded, SHA256: work.SHA256(kext), Mode: "0644", Reason: "add kext"},
			{Path: "EFI/OC/old.txt", Verb: delta.VerbRemoved, Reason: "remove stale"},
		},
	}
	if err := ApplyDelta(ctx, stage, mount, d, led, "test-opencore"); err != nil {
		t.Fatalf("ApplyDelta: %v", err)
	}
	if _, err := VerifyPartCheckpoint(ctx, stock, mount, led); err != nil {
		t.Fatalf("VerifyPartCheckpoint: %v", err)
	}

	// Tampered staged SHA must be rejected.
	bad := &delta.Delta{
		Part: delta.PartEFI,
		Entries: []delta.Entry{
			{Path: "EFI/OC/config.plist", Verb: delta.VerbModified, SHA256: work.SHA256([]byte("wrong")), Mode: "0644"},
		},
	}
	if err := ApplyDelta(ctx, stage, mount, bad, led, "bad"); err == nil {
		t.Fatal("expected sha256 mismatch error")
	}

	// Path traversal must be rejected.
	trav := &delta.Delta{
		Part:    delta.PartEFI,
		Entries: []delta.Entry{{Path: "../escape", Verb: delta.VerbAdded}},
	}
	if err := ApplyDelta(ctx, stage, mount, trav, led, "bad"); err == nil {
		t.Fatal("expected traversal rejection")
	}
}
