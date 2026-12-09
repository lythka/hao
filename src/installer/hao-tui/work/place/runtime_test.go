package place

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSparseRuntimeChecksPublishedFiles(t *testing.T) {
	dir := t.TempDir()
	body := []byte("published")
	digest := fmt.Sprintf("%x", sha256.Sum256(body))
	m := []byte(fmt.Sprintf(`{"version":"1","commit":"c","clean":true,"os_build":"B","cache_uuid":"u","units_version":1,"units_sha256":"s","layout_version":1,"files":{"one":"%s","embed/stubs/local":"%s"}}`, digest, digest))
	if err := os.WriteFile(filepath.Join(dir, "payload-manifest.json"), m, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "one"), body, 0600); err != nil {
		t.Fatal(err)
	}
	r := Row{Path: dir, checks: []check{{kind: "payload", values: map[string]string{"layout_version": "1", "os_build": "B", "manifest_sha256": fmt.Sprintf("%x", sha256.Sum256(m))}}}}
	made := []madeFile{{Path: "payload/embed/stubs"}}
	if err := r.runtimeArchive(t.Context(), made, func(int64) {}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "one"), []byte("damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := r.runtimeArchive(t.Context(), made, func(int64) {}); err == nil || !strings.Contains(err.Error(), "one does not match") {
		t.Fatalf("damaged published input: %v", err)
	}
}
