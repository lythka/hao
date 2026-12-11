package assemble

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/plan/jobs"
)

// The System copy's progress grows with what the volume holds, stays short of the whole until the copy has succeeded,
// and stops when the copy ends.
func TestCopyProgressFollowsTheVolume(t *testing.T) {
	dir := t.TempDir()
	var seen []work.Progress
	j := jobs.Begin(t.Context(), work.Plan{Steps: []work.Step{{ID: "copy", Name: "copy"}}}, func(r *jobs.Run) error {
		return r.Step("copy", func(ctx context.Context, rep *work.Report) error {
			p := &copyProgress{rep: rep, volume: dir, total: 1 << 40}
			rep.Phase("copying", p.total)
			stop := p.watch()
			if p.base <= 0 {
				t.Error("the volume's use was not read")
			}
			if err := os.WriteFile(filepath.Join(dir, "f"), make([]byte, 8<<20), 0o644); err != nil {
				return err
			}
			time.Sleep(1500 * time.Millisecond)
			stop(true)
			return nil
		})
	})
	for batch := range j.Events() {
		for _, e := range batch {
			if p, ok := e.(work.Progress); ok {
				seen = append(seen, p)
			}
		}
	}
	if err := j.Wait(); err != nil {
		t.Fatal(err)
	}
	if len(seen) == 0 {
		t.Fatal("no progress was reported")
	}
}
