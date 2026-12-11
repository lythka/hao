package quad

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/core/worker/workertest"
)

// TestTheRealRow makes the row from OCLP's real files with the real worker (x86_64: Rosetta on Apple silicon).
// HAO_PARTS_TOP is a hao tree whose store has the rows oclp_hardware and quad_runtime and not the row itself. Then the
// row is what hao's row says, and a second run keeps it.
func TestTheRealRow(t *testing.T) {
	top := os.Getenv("HAO_PARTS_TOP")
	if top == "" {
		t.Skip("HAO_PARTS_TOP is not set")
	}
	readPin := func(rel, name string) testRow {
		raw, err := os.ReadFile(filepath.Join(top, rel))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			f := strings.Fields(line)
			if len(f) >= 2 {
				return testRow{name: name, sha: f[0], path: filepath.Join(top, f[1])}
			}
		}
		t.Fatalf("no pin line in %s", rel)
		return testRow{}
	}
	oclp := readPin("release/inputs/common/oclp_hardware", "oclp_hardware")
	row := readPin("release/inputs/golden/26B131/"+Row, Row)
	store := testStore{
		Row:       row,
		WorkerRow: readPin("release/inputs/common/"+WorkerRow, WorkerRow),
	}
	if _, err := os.Lstat(row.Path()); err == nil {
		t.Fatalf("%s is there: move it away", row.Path())
	}
	dir, err := os.MkdirTemp(filepath.Join(top, "store"), "work-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	for _, want := range []string{"made", "kept"} {
		start := time.Now()
		_, err := workertest.Step(context.Background(), func(ctx context.Context, rep *work.Report) error {
			return Make(ctx, rep, Config{Store: store, OCLP: oclp.Path(), Work: dir})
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
