package kit

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/plan/kit/files"
)

// TestInventoryMatchesSerialJSONByteForByte checks that the parallel openat
// scanner + streaming JSON writer produce byte-for-byte identical output to the
// original fs.WalkDir + json.MarshalIndent implementation, including hardlink
// group assignment order, a-b vs a/c lexicographical ordering, symlinks, and
// special JSON characters.
func TestInventoryMatchesSerialJSONByteForByte(t *testing.T) {
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(dir, "a/sub"), 0o755))
	must(os.MkdirAll(filepath.Join(dir, "b"), 0o755))
	must(os.WriteFile(filepath.Join(dir, "a-file"), []byte("hello"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "a/c.txt"), []byte("world!!"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "a/sub/special<&>\"name"), []byte("1234"), 0o644))
	must(os.Link(filepath.Join(dir, "a/c.txt"), filepath.Join(dir, "b/hardlink.txt")))
	must(os.Symlink("../a/c.txt", filepath.Join(dir, "b/symlink")))

	root, err := os.OpenRoot(dir)
	must(err)
	defer root.Close()

	sum := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	gotPath := filepath.Join(t.TempDir(), "got.json")
	must(inventory(context.Background(), root, sum, gotPath))
	got, err := os.ReadFile(gotPath)
	must(err)

	// Reference serial implementation.
	type inode struct {
		device int32
		number uint64
	}
	groups := map[inode]int{}
	entries := map[string][2]int64{}
	unread := []string{}
	var total int64
	must(fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, os.ErrPermission) {
			unread = append(unread, p)
			return nil
		}
		if err != nil || d.IsDir() {
			return err
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		stat := st.Sys().(*syscall.Stat_t)
		key := inode{stat.Dev, stat.Ino}
		size := int64(0)
		if st.Mode().IsRegular() {
			size = st.Size()
		}
		group, ok := groups[key]
		if !ok {
			group = len(groups)
			groups[key] = group
			total += size
		}
		entries[p] = [2]int64{int64(group), size}
		return nil
	}))
	slices.Sort(unread)
	wantPath := filepath.Join(t.TempDir(), "want.json")
	must(writeJSON(wantPath, map[string]any{"format": 1, "image_sha256": sum, "entries": entries, "files": len(entries), "bytes": total, "unread": unread}))
	want, err := os.ReadFile(wantPath)
	must(err)

	if !bytes.Equal(got, want) {
		t.Fatalf("inventory JSON differs:\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestCopyInventoryCacheRoundTripAndValidation(t *testing.T) {
	top := t.TempDir()
	sum := strings.Repeat("a", 64)
	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(srcDir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	m := &maker{Config: Config{Top: top}, known: map[files.InodeKey]string{}}
	out1 := filepath.Join(t.TempDir(), "inv1.json")
	if err := inventory(t.Context(), root, sum, out1); err != nil {
		t.Fatal(err)
	}
	m.saveCachedInventory(sum, out1)

	out2 := filepath.Join(t.TempDir(), "inv2.json")
	if !m.restoreCachedInventory(sum, out2) {
		t.Fatal("expected cache hit for matching image_sha256")
	}
	b1, _ := os.ReadFile(out1)
	b2, _ := os.ReadFile(out2)
	if !bytes.Equal(b1, b2) {
		t.Fatal("restored cached inventory differs from original")
	}
	// Corrupt hash in cache file must be rejected.
	cachePath := m.cachedInventoryPath(sum)
	if err := os.WriteFile(cachePath, bytes.ReplaceAll(b1, []byte(sum), []byte(strings.Repeat("b", 64))), 0o644); err != nil {
		t.Fatal(err)
	}
	if m.restoreCachedInventory(sum, filepath.Join(t.TempDir(), "inv3.json")) {
		t.Fatal("expected cache miss when cached image_sha256 mismatches")
	}
}

func TestRecordWithKnownInodeDigests(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "kit")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := []byte("verified-same-process-inode")
	p := filepath.Join(dir, "file.bin")
	if err := os.WriteFile(p, body, 0o644); err != nil {
		t.Fatal(err)
	}
	m := &maker{known: map[files.InodeKey]string{}}
	wantSHA := work.SHA256(body)
	m.recordKnown(p, map[string]string{"": wantSHA})
	if got, ok := m.knownDigest(p); !ok || got != wantSHA {
		t.Fatalf("knownDigest = (%q, %v), want (%q, true)", got, ok, wantSHA)
	}

	if err := files.RecordWithOptions(t.Context(), nil, dir, files.RecordOptions{Known: m.known}); err != nil {
		t.Fatalf("RecordWithOptions: %v", err)
	}
	// CheckKit independently re-hashes every file from disk and must match the recorded kit-files.jsonl identically.
	if err := files.CheckKit(dir, true)(t.Context(), nil); err != nil {
		t.Fatalf("CheckKit after RecordWithOptions: %v", err)
	}
}
