package seeds_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao/producers/caches/seeds"
)

func TestLoadAndGenerateFontRegistryAndContainerStubs(t *testing.T) {
	ctx := context.Background()
	reqPath := filepath.Join("..", "..", "..", "release", "cache-requests", "seeds.json")
	req, err := seeds.LoadRequestList(reqPath)
	if err != nil {
		t.Fatalf("LoadRequestList: %v", err)
	}

	sysRoot := t.TempDir()
	dataRoot := t.TempDir()

	// Seed two synthetic system fonts.
	for _, rel := range []string{
		"System/Library/Fonts/SFNS.ttf",
		"System/Library/Fonts/Supplemental/Arial.ttf",
	} {
		abs := filepath.Join(sysRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte("font-bytes-"+rel), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	files, fontSeed, err := seeds.Generate(ctx, req, os.DirFS(sysRoot), dataRoot)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if len(fontSeed.Fonts) != 2 {
		t.Fatalf("expected 2 fonts indexed, got %d", len(fontSeed.Fonts))
	}
	// 1 fontregistry.seed.json + 5 declarative User Template container metadata plists = 6 files.
	if len(files) != 6 {
		t.Fatalf("expected 6 generated files, got %d", len(files))
	}

	// Verify LSDataContainerPersonalityInfo is present in generated container metadata plist.
	metaPath := filepath.Join(dataRoot, "Library", "User Template", "Non_localized", "Library", "Containers", "com.apple.chronod", ".com.apple.containermanagerd.metadata.plist")
	metaRaw, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("read generated container metadata: %v", err)
	}
	if !strings.Contains(string(metaRaw), "LSDataContainerPersonalityInfo") {
		t.Fatalf("missing LSDataContainerPersonalityInfo in:\n%s", string(metaRaw))
	}

	// Verify excluded Mail container is refused if added to Containers.
	badReq := *req
	badReq.Containers = append(append([]seeds.ContainerSpec(nil), req.Containers...), seeds.ContainerSpec{
		Identifier:  "com.apple.mail",
		Personality: "default",
		Reason:      "should be refused",
	})
	if err := badReq.Validate(); err == nil {
		t.Fatalf("expected validation error for excluded com.apple.mail container")
	}
}
