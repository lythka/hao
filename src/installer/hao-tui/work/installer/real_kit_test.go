package installer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/fetch"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/write"
)

// Exercise the normal installer kit stage on explicitly prepared private rows.
// This proof uses no drive. Supply a selected release view including the new
// EFI assets and the original authenticated bootstrap kit in the named cache.
func TestRealInstallerKitStage(t *testing.T) {
	proof := os.Getenv("HAO_KIT_JOB_PROOF")
	if proof == "" {
		t.Skip("set HAO_KIT_JOB_PROOF to a prepared private job description")
	}
	var c struct{ Top, Assembly, Release, Cache, InPlace, Out string }
	b, err := os.ReadFile(proof)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	rows, err := place.OpenTree(c.Top, c.Assembly)
	if err != nil {
		t.Fatal(err)
	}
	view, err := os.ReadFile(c.Release)
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		HaoCommit string `json:"hao_patcher"`
	}
	if err := json.Unmarshal(view, &meta); err != nil {
		t.Fatal(err)
	}
	set, err := fetch.Read(view, "")
	if err != nil {
		t.Fatal(err)
	}
	release, err := engine.LoadRelease(c.Release)
	if err != nil {
		t.Fatal(err)
	}
	if set.SourceKit == nil || c.InPlace == "" {
		t.Fatal("missing native release inputs")
	}
	if err := os.Mkdir(c.Out, 0700); err != nil {
		t.Fatal(err)
	}
	j := job{Order: &Order{Hao: Hao{Top: c.Top, Fetch: fetch.Options{Cache: c.Cache}}, Release: release, set: set,
		assembly: filepath.Join(c.Top, "pipeline", "assemblies", c.Assembly+".json"), record: write.Record{Assembly: c.Assembly, HaoCommit: meta.HaoCommit}}, tree: rows, dir: c.Out, images: &write.Images{Dir: c.InPlace}}
	step := work.Plan{Layers: []work.Layer{{ID: "kit"}}, Steps: []work.Step{{ID: work.StepKit, Layer: "kit"}}}
	task := work.Begin(t.Context(), step, func(r *work.Run) error { return r.Step(work.StepKit, j.kit) })
	for range task.Events() {
	}
	if err := task.Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(j.share(), "kit-files.jsonl")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(j.kdk); err != nil {
		t.Fatal(err)
	}
}
