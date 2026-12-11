package installer

import (
	"context"
	"os"
	"testing"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/plan/jobs"
)

// TestRealRuntime makes a runtime payload as the installer does, when the environment names the parts:
// HAO_RUNTIME_IMAGES (the folder of macOS 27's filesystem.dmg, os.dmg, app.dmg and rosetta.dmg), HAO_RUNTIME_PAYLOAD
// (the payload folder of a fresh unpacked public archive, completed in place) and HAO_RUNTIME_WORK (where the images
// are attached).
func TestRealRuntime(t *testing.T) {
	images, payload, dir := os.Getenv("HAO_RUNTIME_IMAGES"), os.Getenv("HAO_RUNTIME_PAYLOAD"), os.Getenv("HAO_RUNTIME_WORK")
	if images == "" || payload == "" || dir == "" {
		t.Skip("HAO_RUNTIME_IMAGES, HAO_RUNTIME_PAYLOAD and HAO_RUNTIME_WORK are not set")
	}
	j := jobs.Begin(t.Context(), work.Plan{Steps: []work.Step{{ID: "runtime", Name: "runtime"}}}, func(r *jobs.Run) error {
		return r.Step("runtime", func(ctx context.Context, rep *work.Report) error { return makeRuntime(ctx, rep, dir, images, payload) })
	})
	for batch := range j.Events() {
		for _, e := range batch {
			if l, ok := e.(work.Line); ok {
				t.Log(l.Text)
			}
		}
	}
	if err := j.Wait(); err != nil {
		t.Fatal(err)
	}
}
