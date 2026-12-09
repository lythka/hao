package cryptex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

func makePreflightCacheDir(t *testing.T, inputPath, inputSHA string) string {
	t.Helper()
	dir := t.TempDir()
	cfgDir := filepath.Join(dir, "build/cache")
	foldDir := filepath.Join(dir, "build/fold")
	inDir := filepath.Join(dir, "inputs")
	for _, d := range []string{cfgDir, foldDir, inDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	rows := map[string]string{
		"catalog":                  "swift_metadata_catalog",
		"worker":                   "cache_rebuild_worker",
		"generator":                "shared_cache_generator",
		"objc_writer":              "shared_cache_objc_writer",
		"swift_table_writer":       "shared_cache_swift_table_writer",
		"swift_conformance_writer": "shared_cache_swift_conformance_writer",
		"relocate":                 "shared_cache_relocate",
		"runtime_object":           "shared_cache_runtime_object",
		"witness_template":         "shared_cache_witness_template",
		"llvm_disasm":              "llvm_disasm",
	}
	for _, row := range rows {
		data := []byte("asset-" + row)
		if err := os.WriteFile(filepath.Join(inDir, row), data, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cfgDir, row+".pin"), []byte(work.SHA256(data)+"  "+row+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := `{
		"format": 1,
		"build": "26B131",
		"source_cache_uuid": "262fa161-f25b-34f2-b18b-c7ed4369d620",
		"cache_uuid": "e3e1e2c9-baab-33fc-b38e-df50d11a34a2",
		"features": "fold-in-26B131",
		"space_bytes": 55000000000,
		"rows": {
			"catalog": "swift_metadata_catalog",
			"worker": "cache_rebuild_worker",
			"generator": "shared_cache_generator",
			"objc_writer": "shared_cache_objc_writer",
			"swift_table_writer": "shared_cache_swift_table_writer",
			"swift_conformance_writer": "shared_cache_swift_conformance_writer",
			"relocate": "shared_cache_relocate",
			"runtime_object": "shared_cache_runtime_object",
			"witness_template": "shared_cache_witness_template",
			"llvm_disasm": "llvm_disasm"
		},
		"files": {"dyld_shared_cache_x86_64": "` + strings.Repeat("a", 64) + `"}
	}`
	inv := `{"format": 1, "build": "26B131", "install_space_bytes": 40000000000, "files": [
		{"view": "system", "path": "` + inputPath + `", "sha256": "` + inputSHA + `", "size": 5}
	]}`
	for name, body := range map[string]string{
		filepath.Join(cfgDir, "config.json"):     cfg,
		filepath.Join(cfgDir, "inputs.json"):     inv,
		filepath.Join(cfgDir, "selection.json"):  "{}",
		filepath.Join(foldDir, "providers.txt"):  "# reviewed\n",
	} {
		if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestPreflightKitCatchesMismatchedOverlayBeforeCopy(t *testing.T) {
	goodSHA := work.SHA256([]byte("hello"))
	badSHA := work.SHA256([]byte("wrong"))
	cacheDir := makePreflightCacheDir(t, "/usr/lib/dyld", goodSHA)

	// Matching last writer passes (even when an earlier writer had another hash)
	err := PreflightKit(context.Background(), cacheDir, "", []PlannedFile{
		{Recipe: "hao-runtime-fold-catalog", Path: "usr/lib/dyld", SHA256: badSHA},
		{Recipe: "golden-gate-dyld-internal", Path: "usr/lib/dyld", SHA256: goodSHA},
	})
	if err != nil {
		t.Fatalf("matching overlay failed preflight: %v", err)
	}

	// Mismatched final overlay stops immediately with owning recipe name
	err = PreflightKit(context.Background(), cacheDir, "", []PlannedFile{
		{Recipe: "golden-gate-dyld-internal", Path: "usr/lib/dyld", SHA256: badSHA},
	})
	var stop *work.Stop
	if !errors.As(err, &stop) || !strings.Contains(stop.Why, "/usr/lib/dyld") || !strings.Contains(stop.Why, "golden-gate-dyld-internal") {
		t.Fatalf("expected Stop naming file and recipe, got %v", err)
	}

	// Tampered asset fails preflight too
	if err := os.WriteFile(filepath.Join(cacheDir, "inputs/cache_rebuild_worker"), []byte("corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = PreflightKit(context.Background(), cacheDir, "", nil)
	if !errors.As(err, &stop) || !strings.Contains(stop.Why, "worker") {
		t.Fatalf("expected asset pin Stop, got %v", err)
	}
}

func TestPreflightKitValidatesSelectionAgainstProviders(t *testing.T) {
	goodSHA := work.SHA256([]byte("hello"))
	cacheDir := makePreflightCacheDir(t, "/usr/lib/dyld", goodSHA)
	selPath := filepath.Join(cacheDir, "build/cache/selection.json")
	provPath := filepath.Join(cacheDir, "build/fold/providers.txt")

	if err := os.WriteFile(provPath, []byte("R usr/lib/libfoo.dylib\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(selPath, []byte(`{"providers": {"libfoo": "/usr/lib/libfoo.dylib"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := PreflightKit(context.Background(), cacheDir, "", nil); err != nil {
		t.Fatalf("matching selection failed preflight: %v", err)
	}

	// Missing required provider stops before layout.
	if err := os.WriteFile(selPath, []byte(`{"providers": {}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	err := PreflightKit(context.Background(), cacheDir, "", nil)
	var stop *work.Stop
	if !errors.As(err, &stop) || !strings.Contains(stop.Why, "required but not folded in") {
		t.Fatalf("expected provider mismatch Stop, got %v", err)
	}

	// Corrupt JSON stops before layout.
	if err := os.WriteFile(selPath, []byte(`{bad`), 0o644); err != nil {
		t.Fatal(err)
	}
	err = PreflightKit(context.Background(), cacheDir, "", nil)
	if !errors.As(err, &stop) || !strings.Contains(stop.What, "provider selection") {
		t.Fatalf("expected corrupt selection Stop, got %v", err)
	}
}
