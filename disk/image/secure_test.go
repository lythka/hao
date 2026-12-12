package image

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecureDataFoldersAndInheritedACL(t *testing.T) {
	dir := t.TempDir()
	for _, name := range append(append([]string(nil), secureRequired...), secureLegacyRequired...) {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	staged := filepath.Join(dir, "usr/local/lib/hao/command")
	if err := os.WriteFile(staged, []byte("hao"), 0o755); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := SecureDataFolders(t.Context(), nil, root); err != nil {
		t.Fatal(err)
	}
	if b, err := exec.Command("/bin/chmod", "+a", "everyone allow write", staged).CombinedOutput(); err != nil {
		t.Fatal(err, string(b))
	}
	if err := os.Chmod(filepath.Join(dir, "usr/local/bin"), 0o775); err != nil {
		t.Fatal(err)
	}
	if err := secureDataFolders(t.Context(), nil, root, true, uint32(os.Geteuid())); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(dir, "usr/local/bin")); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatal(info, err)
	}
	if b, err := exec.Command("/bin/ls", "-le", staged).CombinedOutput(); err != nil || strings.Contains(string(b), "allow write") {
		t.Fatal(err, string(b))
	}
	if err := os.Remove(filepath.Join(dir, "usr/local/bin")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("lib", filepath.Join(dir, "usr/local/bin")); err != nil {
		t.Fatal(err)
	}
	if err := SecureDataFolders(t.Context(), nil, root); err == nil {
		t.Fatal("accepted link")
	}
}
