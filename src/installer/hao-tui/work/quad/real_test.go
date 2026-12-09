package quad

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/worker/workertest"
)

// TestTheRealRow makes the row from OCLP's real files with the real worker (x86_64: Rosetta on Apple silicon).
// HAO_PARTS_TOP is a hao tree whose store has the rows oclp_hardware and quad_runtime and not the row itself. Then the
// row is what hao's row says, and a second run keeps it.
func TestTheRealRow(t *testing.T) {
	top := os.Getenv("HAO_PARTS_TOP")
	if top == "" {
		t.Skip("HAO_PARTS_TOP is not set")
	}
	tree, err := place.OpenTree(top, "mbp92-26B131")
	if err != nil {
		t.Fatal(err)
	}
	oclp, _ := tree.Find("oclp_hardware")
	row, _ := tree.Find(Row)
	if _, err := os.Lstat(row.Path); err == nil {
		t.Fatalf("%s is there: move it away", row.Path)
	}
	dir, err := os.MkdirTemp(filepath.Join(top, "store"), "work-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	for _, want := range []string{"made", "kept"} {
		start := time.Now()
		_, err := workertest.Step(context.Background(), func(ctx context.Context, rep *work.Report) error {
			return Make(ctx, rep, Config{Tree: tree, OCLP: oclp.Path, Work: dir})
		})
		t.Logf("%s in %.2f s", want, time.Since(start).Seconds())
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
