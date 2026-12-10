package assemble

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/vol"
)

func TestRestoreSubtreeFlagsOnLinksAndDirs(t *testing.T) {
	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	dstDir := filepath.Join(dir, "dst")
	if err := os.MkdirAll(filepath.Join(srcDir, "sub", "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dstDir, "sub", "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "sub", "inner", "file.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dstDir, "sub", "inner", "file.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("inner/file.txt", filepath.Join(srcDir, "sub", "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("inner/file.txt", filepath.Join(dstDir, "sub", "link")); err != nil {
		t.Fatal(err)
	}

	srcRoot, err := os.OpenRoot(srcDir)
	if err != nil {
		t.Fatal(err)
	}
	defer srcRoot.Close()
	dstRoot, err := os.OpenRoot(dstDir)
	if err != nil {
		t.Fatal(err)
	}
	defer dstRoot.Close()

	// Set UF_HIDDEN (0x8000, unprivileged user flag) on source dir, subdir, and symlink; leave dst flags 0.
	const ufHidden = 0x8000
	for _, rel := range []string{"sub", "sub/inner", "sub/link"} {
		n, err := vol.At(srcRoot, rel)
		if err != nil {
			t.Fatal(err)
		}
		if err := n.Chflags(ufHidden); err != nil {
			n.Close()
			t.Fatal(err)
		}
		n.Close()
	}

	if _, err := restoreSetID(context.Background(), srcRoot, dstRoot, "sub"); err != nil {
		t.Fatalf("restoreSetID: %v", err)
	}

	for _, rel := range []string{"sub", "sub/inner", "sub/link"} {
		n, err := vol.At(dstRoot, rel)
		if err != nil {
			t.Fatal(err)
		}
		st, err := n.Lstat()
		n.Close()
		if err != nil {
			t.Fatal(err)
		}
		if st.Flags&ufHidden == 0 {
			t.Errorf("%s: dst flags = 0x%x, want UF_HIDDEN (0x%x)", rel, st.Flags, ufHidden)
		}
	}
}

func TestCopyDataTemplateSymlinkPatterns(t *testing.T) {
	dir := t.TempDir()
	tmplRoot := filepath.Join(dir, "Templates")
	srcTop := filepath.Join(tmplRoot, "Data")
	dstTop := filepath.Join(dir, "Data")
	if err := os.MkdirAll(dstTop, 0o755); err != nil {
		t.Fatal(err)
	}

	patterns := "" +
		"Library/Application Support/Apple/Photos/Print Products/Catalogs/*.ppcatalog/Contents/\n" +
		"System/Library/CoreServices/CoreTypes.bundle/Contents/Library/MobileDevices*.bundle/Contents/Resources/*.icns\n" +
		"Library/User Pictures/**\n"
	if err := os.MkdirAll(tmplRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmplRoot, "Data.symlink-patterns"), []byte(patterns), 0o644); err != nil {
		t.Fatal(err)
	}

	// Populate template tree covering all 3 pattern types plus a normal file.
	write := func(rel, body string) {
		p := filepath.Join(srcTop, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("Library/Application Support/Apple/Photos/Print Products/Catalogs/BOOK.ppcatalog/Contents/Info.plist", "plist")
	write("System/Library/CoreServices/CoreTypes.bundle/Contents/Library/MobileDevices.bundle/Contents/Resources/watch.icns", "icns")
	write("System/Library/CoreServices/CoreTypes.bundle/Contents/Library/MobileDevices.bundle/Contents/Resources/other.txt", "txt")
	write("Library/User Pictures/Animals/Eagle.heic", "heic")
	write("private/tmp/keep.txt", "keep")

	// Mark private with UF_HIDDEN to verify ditto-dropped dir flags are restored too.
	srcRoot, err := os.OpenRoot(srcTop)
	if err != nil {
		t.Fatal(err)
	}
	defer srcRoot.Close()
	pn, err := vol.At(srcRoot, "private")
	if err != nil {
		t.Fatal(err)
	}
	if err := pn.Chflags(0x8000); err != nil {
		pn.Close()
		t.Fatal(err)
	}
	pn.Close()

	dstRoot, err := os.OpenRoot(dstTop)
	if err != nil {
		t.Fatal(err)
	}
	defer dstRoot.Close()

	workDir := filepath.Join(dir, "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	a := &assembler{
		work: workDir,
		cmd:  &commands{runner: System{}, work: workDir, now: time.Now, say: func(string) {}},
	}
	if err := a.copyDataTemplate(context.Background(), srcTop, dstTop, dstRoot); err != nil {
		t.Fatalf("copyDataTemplate: %v", err)
	}

	wantLinks := map[string]string{
		"Library/Application Support/Apple/Photos/Print Products/Catalogs/BOOK.ppcatalog/Contents":                   "../../../../../../../System/Library/Templates/Data/Library/Application Support/Apple/Photos/Print Products/Catalogs/BOOK.ppcatalog/Contents/",
		"System/Library/CoreServices/CoreTypes.bundle/Contents/Library/MobileDevices.bundle/Contents/Resources/watch.icns": "../../../../../../../../../System/Library/Templates/Data/System/Library/CoreServices/CoreTypes.bundle/Contents/Library/MobileDevices.bundle/Contents/Resources/watch.icns",
		"Library/User Pictures/Animals/Eagle.heic":                                                                   "../../../System/Library/Templates/Data/Library/User Pictures/Animals/Eagle.heic",
	}
	for rel, want := range wantLinks {
		got, err := dstRoot.Readlink(rel)
		if err != nil {
			t.Errorf("%s: expected symlink, got err %v", rel, err)
			continue
		}
		if got != want {
			t.Errorf("%s: symlink target = %q, want %q", rel, got, want)
		}
	}
	// Sibling non-matching file and normal file must be real regular files.
	for _, rel := range []string{
		"System/Library/CoreServices/CoreTypes.bundle/Contents/Library/MobileDevices.bundle/Contents/Resources/other.txt",
		"private/tmp/keep.txt",
	} {
		st, err := dstRoot.Lstat(rel)
		if err != nil || !st.Mode().IsRegular() {
			t.Errorf("%s: expected regular file, got err=%v mode=%v", rel, err, st)
		}
	}
	// Library/User Pictures/Animals must remain a real directory (not a symlink).
	if st, err := dstRoot.Lstat("Library/User Pictures/Animals"); err != nil || !st.IsDir() {
		t.Errorf("Library/User Pictures/Animals: expected dir, got err=%v", err)
	}
	// private must retain UF_HIDDEN even though ditto copied it.
	dpn, err := vol.At(dstRoot, "private")
	if err != nil {
		t.Fatal(err)
	}
	dstSt, err := dpn.Lstat()
	dpn.Close()
	if err != nil || dstSt.Flags&unix.UF_HIDDEN == 0 {
		t.Errorf("private: expected UF_HIDDEN restored, err=%v flags=0x%x", err, dstSt.Flags)
	}
}
