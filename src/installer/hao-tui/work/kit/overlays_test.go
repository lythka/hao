package kit

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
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
