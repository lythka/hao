package folders

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestFolderControlAndInheritedACL(t *testing.T) {
	dir := t.TempDir()
	for _, name := range required {
		if err := os.MkdirAll(filepath.Join(dir, name), 0755); err != nil {
			t.Fatal(err)
		}
	}
	staged := filepath.Join(dir, "usr/local/lib/hao/command")
	if err := os.WriteFile(staged, []byte("hao"), 0755); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	control := exec.Command("/bin/sh", "../../../../../../patches/hao-command/apply.sh")
	control.Env = append(os.Environ(), "DATA="+dir)
	if b, err := control.CombinedOutput(); err != nil {
		t.Fatal(err, string(b))
	}
	if err := Secure(t.Context(), nil, root); err != nil {
		t.Fatal(err)
	}
	if b, err := exec.Command("/bin/chmod", "+a", "everyone allow write", staged).CombinedOutput(); err != nil {
		t.Fatal(err, string(b))
	}
	if err := os.Chmod(filepath.Join(dir, "usr/local/bin"), 0775); err != nil {
		t.Fatal(err)
	}
	if err := secure(t.Context(), nil, root, true, uint32(os.Geteuid())); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(dir, "usr/local/bin")); err != nil || info.Mode().Perm() != 0755 {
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
	if err := Secure(t.Context(), nil, root); err == nil {
		t.Fatal("accepted link")
	}
	ref := exec.Command("/bin/sh", "../../../../../../patches/hao-command/apply.sh")
	ref.Env = append(os.Environ(), "DATA="+dir)
	if err := ref.Run(); err == nil {
		t.Fatal("control accepted link")
	}
}
