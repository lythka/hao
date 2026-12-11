package runtime

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestRealArchive makes a real runtime payload from Apple's files, when the environment names them:
// HAO_RUNTIME_TOP (a fresh unpacked public archive; its payload is completed in place), HAO_RUNTIME_ROOT,
// HAO_RUNTIME_X86, and HAO_RUNTIME_OS and HAO_RUNTIME_APP for cryptexes mounted on their own. Make itself checks every
// file against the payload's manifest. With HAO_RUNTIME_WHOLE=1 the root is the whole system, and the record of the
// stubs must then be payload/embed/manifest.json byte for byte.
func TestRealArchive(t *testing.T) {
	top := os.Getenv("HAO_RUNTIME_TOP")
	if top == "" {
		t.Skip("HAO_RUNTIME_TOP is not set")
	}
	a := Archive{Top: top, Root: os.Getenv("HAO_RUNTIME_ROOT"), X86: os.Getenv("HAO_RUNTIME_X86")}
	if os.Getenv("HAO_RUNTIME_OS") != "" {
		a.Cryptex = map[string]string{"OS": os.Getenv("HAO_RUNTIME_OS"), "App": os.Getenv("HAO_RUNTIME_APP")}
	}
	start := time.Now()
	made, err := Make(context.Background(), nil, a)
	t.Logf("%d stubs, dyld %v, %d trimmed, %d files match, %d AOT caches later, %s", made.Stubs, made.Dyld, made.Pinned,
		made.Matching, made.Later, time.Since(start).Round(time.Millisecond))
	if out := os.Getenv("HAO_RUNTIME_OUT"); out != "" {
		os.WriteFile(filepath.Join(out, "manifest.json"), made.Manifest, 0o644)
		os.WriteFile(filepath.Join(out, "embed.log"), []byte(joinLines(made.Log)), 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("HAO_RUNTIME_WHOLE") != "" {
		want, err := os.ReadFile(filepath.Join(top, "payload/embed/manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(made.Manifest, want) {
			t.Error("the record of the stubs is not the payload's embed/manifest.json")
		}
	}
}

func joinLines(lines []string) string {
	var b bytes.Buffer
	for _, l := range lines {
		b.WriteString(l + "\n")
	}
	return b.String()
}
