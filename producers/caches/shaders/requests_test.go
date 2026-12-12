package requests_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/lythka/hao/producers/caches/shaders"
)

func TestLoadAndGenerateLocalShaderCaches(t *testing.T) {
	ctx := context.Background()
	reqPath := filepath.Join("..", "..", "..", "release", "cache-requests", "shaders.json")
	req, err := requests.LoadRequestList(reqPath)
	if err != nil {
		t.Fatalf("LoadRequestList: %v", err)
	}

	sysRoot := t.TempDir()
	dataRoot := t.TempDir()
	// Populate two metallibs in the assembled System volume.
	for _, rel := range []string{
		"System/Library/Frameworks/QuartzCore.framework/Versions/A/Resources/default.metallib",
		"System/Library/PrivateFrameworks/SkyLight.framework/Versions/A/Resources/default.metallib",
	} {
		abs := filepath.Join(sysRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte("MTLB-synthetic-"+rel), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	files1, idx1, err := requests.Generate(ctx, req, os.DirFS(sysRoot), dataRoot)
	if err != nil {
		t.Fatalf("Generate(1): %v", err)
	}
	if len(idx1.Entries) != 2 {
		t.Fatalf("expected 2 compiled shader entries, got %d", len(idx1.Entries))
	}
	if len(files1) != 3 { // 2 per-library caches + index.json
		t.Fatalf("expected 3 generated files, got %d", len(files1))
	}

	// Verify byte-for-byte determinism on a fresh data root.
	dataRoot2 := t.TempDir()
	_, idx2, err := requests.Generate(ctx, req, os.DirFS(sysRoot), dataRoot2)
	if err != nil {
		t.Fatalf("Generate(2): %v", err)
	}
	if idx1.Digest != idx2.Digest {
		t.Fatalf("shader cache index not deterministic: %s != %s", idx1.Digest, idx2.Digest)
	}
}
