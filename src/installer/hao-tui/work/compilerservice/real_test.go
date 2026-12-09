package compilerservice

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

// TestTheRealRow completes the row from OCLP's real service. HAO_PARTS_TOP is a hao tree whose store holds the row as a
// release places it (without the service) and the row oclp_hardware. Then the row is what hao's row says, and a
// second run keeps it.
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
	if row.Check(context.Background(), nil) == nil {
		t.Fatalf("%s is whole already: place it again", row.Path)
	}
	dir, err := os.MkdirTemp(filepath.Join(top, "store"), "work-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	// a service that is not the one the row pins is not put in place
	record := filepath.Join(row.Path, "build.json")
	b, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, bytes.Replace(b, []byte(`"ee961255`), []byte(`"0e961255`), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = workertest.Step(context.Background(), func(ctx context.Context, rep *work.Report) error {
		return Make(ctx, rep, Config{Tree: tree, OCLP: oclp.Path, Work: dir})
	})
	if _, there := os.Stat(filepath.Join(row.Path, "replace", service)); err == nil || !strings.Contains(err.Error(), "did not come out") || there == nil {
		t.Fatalf("another service: %v", err)
	}
	if err := os.WriteFile(record, b, 0o644); err != nil {
		t.Fatal(err)
	}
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
