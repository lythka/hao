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

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
	mk "github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch/make"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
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

func TestAnnotatePackFilesMarksDirectChainsOnly(t *testing.T) {
	ctx := t.Context()
	pad := bytes.Repeat([]byte("0123456789abcdef"), 8)
	orig := append([]byte("alpha=1;beta=2;"), pad...)
	mid := append([]byte("alpha=9;beta=2;"), pad...)
	final := append([]byte("alpha=9;beta=8;"), pad...)

	b, err := mk.NewBuilder(patch.ScopeLocal)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Add(ctx, mk.Patch{
		Recipe: "r1", Path: "etc/test.plist", Kind: patch.KindBytes, Input: work.SHA256(orig),
		Sources: []mk.File{mk.Bytes(patch.InputName, orig)}, Target: mk.Bytes("out", mid),
		Pieces: []mk.Piece{
			{Source: 0, Offset: 0, Length: 6},
			{Group: 0, Source: -1, Offset: 6, Length: 1},
			{Source: 0, Offset: 7, Length: int64(len(orig) - 7)},
		},
		Reasons: []mk.Reason{{ID: "c1", Text: "set alpha"}},
		Mode:    "0644", Owner: "root:wheel", Holds: patch.Ours,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Add(ctx, mk.Patch{
		Recipe: "r2", Path: "etc/test.plist", Kind: patch.KindBytes, Input: work.SHA256(mid),
		Sources: []mk.File{mk.Bytes(patch.InputName, mid)}, Target: mk.Bytes("out", final),
		Pieces: []mk.Piece{
			{Source: 0, Offset: 0, Length: 13},
			{Group: 0, Source: -1, Offset: 13, Length: 1},
			{Source: 0, Offset: 14, Length: int64(len(mid) - 14)},
		},
		Reasons: []mk.Reason{{ID: "c2", Text: "set beta"}},
		Mode:    "0644", Owner: "root:wheel", Holds: patch.Ours,
	}); err != nil {
		t.Fatal(err)
	}
	packPath := filepath.Join(t.TempDir(), "patches.haop")
	f, err := os.Create(packPath)
	if err != nil {
		t.Fatal(err)
	}
	sha, err := b.Write(f)
	if err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	raw, err := os.ReadFile(packPath)
	if err != nil {
		t.Fatal(err)
	}
	pk, err := patch.Open(bytes.NewReader(raw), int64(len(raw)), sha)
	if err != nil {
		t.Fatal(err)
	}

	editedFile := pyjson.New().
		Set("path", "etc/test.plist").
		Set("sha256", work.SHA256(final)).
		Set("base", pyjson.New().Set("path", "etc/test.plist").Set("sha256", work.SHA256(orig)).Set("edited", true))
	wholeFile := pyjson.New().
		Set("path", "usr/lib/whole.dylib").
		Set("sha256", work.SHA256(final))
	plan := pyjson.New().Set("format", 1).Set("steps", []any{
		pyjson.New().Set("name", "r2").Set("files", []any{editedFile, wholeFile}),
	})

	marked := annotatePackFiles(plan, pk)
	if marked != 1 {
		t.Fatalf("marked = %d, want 1", marked)
	}
	got, _ := editedFile.Get("patch_recipes").([]any)
	if len(got) != 2 || got[0] != "r1" || got[1] != "r2" {
		t.Fatalf("patch_recipes = %v, want [r1 r2]", got)
	}
	if wholeFile.Has("patch_recipes") {
		t.Fatalf("whole-file overlay should not have patch_recipes")
	}
}
