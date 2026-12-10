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

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/kit/files"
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
