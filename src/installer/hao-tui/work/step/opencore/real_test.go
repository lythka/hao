package opencore

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestRealStep runs the whole step on a tree made from a finished build, with the kit's own Python for the three
// scripts. HAO_OPENCORE_TREE has sys, esp, out and tmp; HAO_OPENCORE_RECIPE is the staged recipe; HAO_OPENCORE_PYTHON
// the kit's Python. What it writes is compared, outside this test, with what the recipe's apply.sh wrote on the same
// files.
func TestRealStep(t *testing.T) {
	tree, recipe, python := os.Getenv("HAO_OPENCORE_TREE"), os.Getenv("HAO_OPENCORE_RECIPE"), os.Getenv("HAO_OPENCORE_PYTHON")
	if tree == "" || recipe == "" || python == "" {
		t.Skip("set HAO_OPENCORE_TREE, HAO_OPENCORE_RECIPE and HAO_OPENCORE_PYTHON")
	}
	open := func(p string) *os.Root {
		r, err := os.OpenRoot(p)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.Close() })
		return r
	}
	var target []byte
	if p := os.Getenv("HAO_TARGET_DATA"); p != "" {
		var err error
		if target, err = os.ReadFile(p); err != nil {
			t.Fatal(err)
		}
	}
	run := func(ctx context.Context, stdin []byte, argv ...string) error {
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		if argv[0] == "plutil" {
			cmd = exec.CommandContext(ctx, "/usr/bin/plutil", argv[1:]...)
		}
		cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "PYTHONDONTWRITEBYTECODE=1"}
		cmd.Stdin = bytes.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		t.Logf("%v\n%s", argv, out)
		return err
	}
	s := Step{System: open(filepath.Join(tree, "sys")), ESP: open(filepath.Join(tree, "esp")),
		SystemPath: filepath.Join(tree, "sys"), ESPPath: filepath.Join(tree, "esp"), RecipePath: recipe,
		Output: filepath.Join(tree, "out"), Scratch: filepath.Join(tree, "tmp"), Target: target,
		Kit: Kit{Python: python, Run: run}, Say: func(s string) { t.Log(s) },
		Now: func() time.Time { return time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC) }}
	if err := s.Apply(context.Background()); err != nil {
		t.Fatal(err)
	}
	fmt.Println("step done")
}
