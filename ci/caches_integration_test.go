package ci

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/plan/assemble"
	_ "github.com/lythka/hao/internal/register"
)

// TestGenerateLocalCachesIntegration exercises assemble.GenerateLocalCaches
// end-to-end against the real registered cache producers (shaders, icons, seeds).
func TestGenerateLocalCachesIntegration(t *testing.T) {
	ctx := context.Background()
	reqDir := filepath.Join("..", "release", "cache-requests")

	sysRoot := t.TempDir()
	dataRoot := t.TempDir()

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

	rep, err := assemble.GenerateLocalCaches(ctx, reqDir, sysRoot, dataRoot, dataStock, led)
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
