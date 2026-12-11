package assemble

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/lythka/hao/internal/engine/delta"
)

func TestGenerateLocalCachesAgainstAssembledSystemZeroDrift(t *testing.T) {
	ctx := context.Background()
	reqDir := filepath.Join("..", "..", "..", "release", "cache-requests")

	sysRoot := t.TempDir()
	dataRoot := t.TempDir()

	// Seed minimal System assets (metallib, icon, font) as Stage 1 System leaves them.
	for _, rel := range []string{
		"System/Library/Frameworks/QuartzCore.framework/Versions/A/Resources/default.metallib",
		"System/Library/CoreServices/Finder.app/Contents/Resources/Finder.icns",
		"System/Library/Fonts/SFNS.ttf",
	} {
		abs := filepath.Join(sysRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte("system-asset-"+rel), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	dataStock, err := delta.SnapshotRoot(ctx, delta.PartData, "26B131", dataRoot, nil)
	if err != nil {
		t.Fatalf("SnapshotRoot(data): %v", err)
	}
	led := delta.NewLedger("26B131", "25G342", "MacBookPro9,2")

	rep, err := GenerateLocalCaches(ctx, reqDir, sysRoot, dataRoot, dataStock, led)
	if err != nil {
		t.Fatalf("GenerateLocalCaches: %v", err)
	}
	if rep.ShaderFiles != 2 || rep.IconFiles != 3 || rep.SeedFiles != 6 {
		t.Fatalf("unexpected generated file counts: shaders=%d icons=%d seeds=%d", rep.ShaderFiles, rep.IconFiles, rep.SeedFiles)
	}
	if rep.Checkpoint == nil || len(rep.Checkpoint.Findings) != 0 {
		t.Fatalf("expected 0 checkpoint findings, got %+v", rep.Checkpoint)
	}
}
