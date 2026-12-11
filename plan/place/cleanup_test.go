package place

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestUndetachedMountSurvivesPrivateCleanup(t *testing.T) {
	stage := filepath.Join(t.TempDir(), ".stage-kit-stopped")
	mount := filepath.Join(stage, "work", "mnt-reader")
	keep := filepath.Join(mount, "system")
	for _, name := range []string{keep, filepath.Join(stage, "share", "kit.json"), filepath.Join(stage, "work", "other")} {
		if err := os.MkdirAll(filepath.Dir(name), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte("original"), 0444); err != nil {
			t.Fatal(err)
		}
	}
	if err := removeExcept(stage, []string{mount}); err == nil {
		t.Fatal("reported cleanup success while mounted")
	}
	if data, err := os.ReadFile(keep); err != nil || string(data) != "original" {
		t.Fatalf("mounted file changed: %q %v", data, err)
	}
	if info, err := os.Stat(keep); err != nil || info.Mode().Perm() != 0444 {
		t.Fatal("mounted file mode changed", err)
	}
	for _, gone := range []string{filepath.Join(stage, "share"), filepath.Join(stage, "work", "other")} {
		if _, err := os.Stat(gone); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("left disposable material at %s: %v", gone, err)
		}
	}
	if err := RemovePrivate(stage); err != nil {
		t.Fatal(err)
	}
}
