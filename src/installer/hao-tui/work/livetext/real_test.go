package livetext

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/worker"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/worker/shaderrepair"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/worker/workertest"
)

// TestTheRealRow completes the row from macOS 27's real System image. HAO_PARTS_TOP is a hao tree whose store holds the
// row as a release places it (without the two parts); HAO_PARTS_IMAGES holds filesystem.dmg, a copy of the row
// golden_gate_userspace's own; HAO_SHADER_REPAIR is the shader-repair worker (src/workers/shader-repair). Then the
// row is what hao's row says, and a second run keeps it.
func TestTheRealRow(t *testing.T) {
	top, images, repair := os.Getenv("HAO_PARTS_TOP"), os.Getenv("HAO_PARTS_IMAGES"), os.Getenv("HAO_SHADER_REPAIR")
	if top == "" || images == "" || repair == "" {
		t.Skip("HAO_PARTS_TOP, HAO_PARTS_IMAGES or HAO_SHADER_REPAIR is not set")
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
	w := worker.Worker{Path: repair, SHA256: workertest.SHA256(repair), Phases: shaderrepair.Phases, Stops: shaderrepair.Stops}
	for _, want := range []string{"made", "kept"} {
		start := time.Now()
		ran, err := workertest.Step(context.Background(), func(ctx context.Context, rep *work.Report) error {
			return Make(ctx, rep, Config{Tree: tree, System: filepath.Join(images, "filesystem.dmg"), Repair: w, Work: dir})
		})
		t.Logf("%s in %.2f s", want, time.Since(start).Seconds())
		if err != nil {
			t.Fatal(err, ran.Log)
		}
		if err := row.Check(context.Background(), nil); err != nil {
			t.Fatal(err)
		}
		if left, _ := os.ReadDir(dir); len(left) > 0 {
			t.Errorf("left in the work folder: %v", left)
		}
	}
}
