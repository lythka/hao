package recipe

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseSpecsComeFromAuthenticatedBytes(t *testing.T) {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	w := tar.NewWriter(z)
	for name, text := range map[string]string{".hao-source": `{"commit":"fixture","dirty":false}`, "patches/test/edits/spec.json": "release spec"} {
		if err := w.WriteHeader(&tar.Header{Name: name, Size: int64(len(text)), Mode: 0644}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, text); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "source")
	if err := os.WriteFile(p, b.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	size := int64(b.Len())
	sum := fmt.Sprintf("%x", sha256.Sum256(b.Bytes()))
	for _, tc := range []struct{ pin, commit string }{{strings.Repeat("a", 64), "fixture"}, {sum, "other"}} {
		if _, err := OpenSpecEdits(t.Context(), p, size, tc.pin, tc.commit); err == nil {
			t.Fatal("accepted unpinned source")
		}
	}
	e, err := OpenSpecEdits(t.Context(), p, size, sum, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("changed"), 0644); err != nil {
		t.Fatal(err)
	}
	if string(e.specs["patches/test/edits/spec.json"]) != "release spec" {
		t.Fatal("changed authenticated source")
	}
	if err := e.Apply(t.Context(), Change{Input: bytes.NewReader(nil), Specs: []EditSpec{{Recipe: "test", Spec: "not-in-release.json", File: p}}}, io.Discard); err == nil || !strings.Contains(err.Error(), "missing signed edit spec") {
		t.Fatalf("used checkout file: %v", err)
	}
}
