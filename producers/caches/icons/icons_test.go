package icons_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lythka/hao/producers/caches/icons"
)

func TestLoadAndGenerate172ByteIconStore(t *testing.T) {
	ctx := context.Background()
	reqPath := filepath.Join("..", "..", "..", "release", "cache-requests", "icons.json")
	req, err := icons.LoadRequestList(reqPath)
	if err != nil {
		t.Fatalf("LoadRequestList: %v", err)
	}

	sysRoot := t.TempDir()
	dataRoot := t.TempDir()
	fixedTime := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)

	for _, rel := range []string{
		"System/Library/CoreServices/Finder.app/Contents/Resources/Finder.icns",
		"System/Library/CoreServices/Dock.app/Contents/Resources/Dock.icns",
	} {
		abs := filepath.Join(sysRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte("icns-payload-"+rel), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(abs, fixedTime, fixedTime)
	}

	files, man, err := icons.Generate(ctx, req, os.DirFS(sysRoot), dataRoot)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if len(files) != 3 {
		t.Fatalf("expected 3 generated files (manifest.json, store.index, store.isdata), got %d", len(files))
	}
	if len(man.Records) != 2 {
		t.Fatalf("expected 2 icon records, got %d", len(man.Records))
	}

	// Verify exact macOS 27 store.index size = 32-byte header + N * 172-byte records.
	indexBytes, err := os.ReadFile(filepath.Join(dataRoot, "private", "var", "db", "hao", "caches", "icons", "store.index"))
	if err != nil {
		t.Fatal(err)
	}
	wantLen := icons.StoreHeaderBytes + 2*icons.StoreRecordBytes
	if len(indexBytes) != wantLen {
		t.Fatalf("store.index size = %d, want %d (header %d + 2*%d)", len(indexBytes), wantLen, icons.StoreHeaderBytes, icons.StoreRecordBytes)
	}

	// Verify determinism across runs.
	dataRoot2 := t.TempDir()
	_, man2, err := icons.Generate(ctx, req, os.DirFS(sysRoot), dataRoot2)
	if err != nil {
		t.Fatalf("Generate(2): %v", err)
	}
	if man.IndexSHA256 != man2.IndexSHA256 || man.DataSHA256 != man2.DataSHA256 {
		t.Fatalf("icon store not deterministic")
	}
}
