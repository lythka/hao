package place

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestComplete: a made file or folder takes its place in the row in place of what is there, the folders on the way are
// 0755 whatever the umask, and a path out of the row or through a file is refused.
func TestComplete(t *testing.T) {
	defer syscall.Umask(syscall.Umask(0o077))
	dir := t.TempDir()
	row := Row{Name: "r", Path: filepath.Join(dir, "row")}
	made := func(name string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if err := os.MkdirAll(filepath.Join(row.Path, "a", "b", "old", "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	for rel, from := range map[string]string{"a/c/d/new": made("new"), "a/b/old": made("old")} {
		if err := row.Complete(rel, from); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(filepath.Join(row.Path, rel)); err != nil || string(b) != filepath.Base(from) {
			t.Errorf("%s: %q %v", rel, b, err)
		}
	}
	for _, d := range []string{"a/c", "a/c/d"} {
		if st, err := os.Stat(filepath.Join(row.Path, d)); err != nil || st.Mode().Perm() != 0o755 {
			t.Errorf("%s: %v %v", d, st.Mode(), err)
		}
	}
	for _, rel := range []string{"../out", "/abs", "a/b/old/x"} {
		if err := row.Complete(rel, made("x")); err == nil {
			t.Errorf("%s was not refused", rel)
		}
	}
}
