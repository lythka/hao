package kit

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/kit/files"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/recipe"
)

// Compare each former host-Python make step's complete output against its
// repository reference. The new stage runs with all PATH interpreters refused.
func TestRecipeHelperStagingMatchesReference(t *testing.T) {
	top, err := filepath.Abs("../../../../..")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := recipe.Open(top)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"golden-gate-userspace", "golden-gate-shared-cache-install", "hao-opencore"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			reference, out := filepath.Join(dir, "reference"), filepath.Join(dir, "go")
			script := filepath.Join(top, "patches", name, "make.sh")
			cmd := exec.CommandContext(t.Context(), "/bin/sh", script, reference)
			cmd.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1")
			if msg, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, msg)
			}
			if err := files.Record(t.Context(), nil, reference); err != nil {
				t.Fatal(err)
			}
			bin := t.TempDir()
			for _, n := range []string{"python", "python3", "python3.12", "python3.14"} {
				if err := os.WriteFile(filepath.Join(bin, n), []byte("#!/bin/sh\nexit 81\n"), 0755); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PYTHON", filepath.Join(bin, "python"))
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			m := maker{Config: Config{Top: top}, ctx: t.Context(), tree: tree, a: assembly{Golden: "26B131"}}
			if err := m.buildInputs(name, script, out); err != nil {
				t.Fatal(err)
			}
			if err := files.Record(t.Context(), nil, out); err != nil {
				t.Fatal(err)
			}
			a, err := os.ReadFile(filepath.Join(reference, files.ListName))
			if err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(filepath.Join(out, files.ListName))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(a, b) {
				t.Fatal("staged helper file inventories differ")
			}
		})
	}
}
