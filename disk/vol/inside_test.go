package vol

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestInsideFollowsNoLink(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	for _, p := range []string{"a/b", "a/file"} {
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(p)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "a/b"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{filepath.Join(dir, "a/file"): "in", filepath.Join(dir, "a/b/deep"): "deep", filepath.Join(outside, "secret"): "out"} {
		if err := os.WriteFile(name, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{"a/in": "b", "a/out": outside, "a/up": "..", "a/tofile": "file", "a/b/leaf": "deep"} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	top, err := Top(root)
	if err != nil {
		t.Fatal(err)
	}
	defer top.Close()
	for rel, want := range map[string]error{"a/b/deep": nil, "a/b/new": nil, "top": nil, "a/in/deep": ErrLink, "a/out/secret": ErrLink, "a/up/a/file": ErrLink,
		"a/file/x": ErrNotFolder, "a/tofile/x": ErrLink, "a/none/x": fs.ErrNotExist} {
		n, err := Inside(top, rel)
		if err == nil {
			n.Close()
		}
		if !errors.Is(err, want) || (want == nil && err != nil) {
			t.Errorf("%s: %v, not %v", rel, err, want)
		}
		var pe *fs.PathError
		if part := map[string]string{"a/in/deep": "a/in", "a/out/secret": "a/out", "a/up/a/file": "a/up", "a/file/x": "a/file", "a/tofile/x": "a/tofile",
			"a/none/x": "a/none"}[rel]; want != nil && (!errors.As(err, &pe) || pe.Path != part) {
			t.Errorf("%s: the error does not name the part that is in the way: %v", rel, err)
		}
	}
	// the node itself: a file is opened, a link to one is not, and each is what it is
	for rel, kind := range map[string]uint32{"a/file": unix.S_IFREG, "a/b": unix.S_IFDIR, "a/b/leaf": unix.S_IFLNK, "a/b/none": 0} {
		n, err := Inside(top, rel)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := n.Kind(); err != nil || got != kind {
			t.Errorf("%s is %o (%v), not %o", rel, got, err, kind)
		}
		f, err := n.OpenFile()
		if (err == nil) != (kind == unix.S_IFREG) {
			t.Errorf("%s opened as a file: %v", rel, err)
		}
		if err == nil {
			f.Close()
		} else if kind == unix.S_IFLNK && !errors.Is(err, ErrLink) {
			t.Errorf("%s: %v", rel, err)
		}
		n.Close()
	}
	if dir, err := Enter(top, ""); err != nil {
		t.Error(err)
	} else {
		dir.Close()
	}
}
