package apply_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/disk/apply"
)

func TestApplyDeltaAndVerifyAgainstPristine(t *testing.T) {
	ctx := context.Background()
	target := t.TempDir()
	stage := t.TempDir()

	// Seed pristine stock file
	origPath := filepath.Join(target, "System/Library/CoreServices/flag.txt")
	if err := os.MkdirAll(filepath.Dir(origPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(origPath, []byte("stock\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	baseline, err := apply.CapturePristine(ctx, delta.PartSystem, "stock", target)
	if err != nil {
		t.Fatalf("CapturePristine: %v", err)
	}

	// Stage an edited file and an added file
	editBytes := []byte("patched\n")
	addBytes := []byte("kernel-blob")
	for rel, b := range map[string][]byte{
		"System/Library/CoreServices/flag.txt": editBytes,
		"System/Library/Kernels/kernel":        addBytes,
	} {
		p := filepath.Join(stage, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	d := &delta.Delta{
		Schema: 1,
		Part:   delta.PartSystem,
		Entries: []delta.Entry{
			{
				Path:        "System/Library/CoreServices/flag.txt",
				Verb:        delta.VerbModified,
				Kind:        delta.KindFile,
				Patch:       "edit-flag",
				Status:      delta.StatusTested,
				StockSHA256: string(artifact.DigestBytes([]byte("stock\n"))),
				SHA256:      string(artifact.DigestBytes(editBytes)),
				Size:        int64(len(editBytes)),
				Mode:        "0644",
				Ops:         []string{"replace:stock->patched"},
			},
			{
				Path:   "System/Library/Kernels/kernel",
				Verb:   delta.VerbAdded,
				Kind:   delta.KindFile,
				Patch:  "kernel-stage",
				Status: delta.StatusTested,
				SHA256: string(artifact.DigestBytes(addBytes)),
				Size:   int64(len(addBytes)),
				Mode:   "0644",
				Origin: &delta.Origin{Kind: "hao", Name: "kernel-stage"},
			},
		},
	}

	if err := apply.ApplyDelta(ctx, target, d, stage); err != nil {
		t.Fatalf("ApplyDelta: %v", err)
	}

	led := delta.NewLedger("stock", "", "generic")
	led.AttachStock(baseline)
	for _, e := range d.Entries {
		if err := led.RecordInstall(delta.PartSystem, e); err != nil {
			t.Fatalf("RecordInstall: %v", err)
		}
	}
	if _, err := apply.VerifyAgainstPristine(ctx, baseline, target, led); err != nil {
		t.Fatalf("VerifyAgainstPristine failed on valid apply: %v", err)
	}

	// Negative check 1: an unrecorded mode mutation on a declared file MUST be caught!
	if err := os.Chmod(filepath.Join(target, "System/Library/Kernels/kernel"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := apply.VerifyAgainstPristine(ctx, baseline, target, led); err == nil {
		t.Fatal("expected VerifyAgainstPristine to fail on unexplained mode change")
	}

	// Negative check 2: an unexplained extra file MUST be caught!
	_ = os.Chmod(filepath.Join(target, "System/Library/Kernels/kernel"), 0o644)
	if err := os.WriteFile(filepath.Join(target, "rogue.txt"), []byte("drift"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := apply.VerifyAgainstPristine(ctx, baseline, target, led); err == nil {
		t.Fatal("expected VerifyAgainstPristine to fail on unexplained extra file")
	}
}
