package metal27

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/worker/workertest"
)

// TestTheRealRow completes the row from macOS 27's real Rosetta image. HAO_PARTS_TOP is a hao tree whose store holds the
// row as a release places it (without Metal27 and its report); HAO_PARTS_IMAGES holds rosetta.dmg, a copy of the row
// golden_gate_userspace's own. Then the row is what hao's row says, and a second run keeps it.
func TestTheRealRow(t *testing.T) {
	top, images := os.Getenv("HAO_PARTS_TOP"), os.Getenv("HAO_PARTS_IMAGES")
	if top == "" || images == "" {
		t.Skip("HAO_PARTS_TOP or HAO_PARTS_IMAGES is not set")
	}
	tree, err := place.OpenTree(top, "mbp92-26B131")
	if err != nil {
		t.Fatal(err)
	}
	row, _ := tree.Find(Row)
	if row.Check(context.Background(), nil) == nil {
		t.Fatalf("%s is whole already: place it again", row.Path)
	}
	dir, err := os.MkdirTemp(filepath.Join(top, "store"), "work-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	// a Metal that is not the one the pins name is not put in place, and neither is its report
	other := t.TempDir()
	b, err := os.ReadFile(filepath.Join(top, pins))
	if err == nil {
		err = os.MkdirAll(filepath.Dir(filepath.Join(other, pins)), 0o755)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(other, pins), bytes.Replace(b, []byte(`"0578fc1a`), []byte(`"0078fc1a`), 1), 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"another Metal", "made", "kept"} {
		start := time.Now()
		_, err := workertest.Step(context.Background(), func(ctx context.Context, rep *work.Report) error {
			c := Config{Top: top, Tree: tree, Rosetta: filepath.Join(images, "rosetta.dmg"), Work: dir}
			if want == "another Metal" {
				c.Top = other
			}
			return Make(ctx, rep, c)
		})
		t.Logf("%s in %.2f s", want, time.Since(start).Seconds())
		if want == "another Metal" {
			if _, there := os.Stat(filepath.Join(row.Path, report)); err == nil || !strings.Contains(err.Error(), "the checksum of Metal is") || there == nil {
				t.Fatalf("another Metal: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := row.Check(context.Background(), nil); err != nil {
			t.Fatal(err)
		}
		if left, _ := os.ReadDir(dir); len(left) > 0 {
			t.Errorf("left in the work folder: %v", left)
		}
	}
}
