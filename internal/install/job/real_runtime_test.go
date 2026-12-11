package installer

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/image/place"
	"github.com/lythka/hao/internal/plan/jobs"
)

// Place each actual public archive in a new private tree. Separately check the
// normal installer reuse path against a tree of previously completed payloads.
func TestRealRuntimeRows(t *testing.T) {
	proof := os.Getenv("HAO_RUNTIME_ROW_PROOF")
	if proof == "" {
		t.Skip("set HAO_RUNTIME_ROW_PROOF to a private proof description")
	}
	var c struct{ Top, Release, Cache, Reference string }
	b, err := os.ReadFile(proof)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	b, err = os.ReadFile(c.Release)
	if err != nil {
		t.Fatal(err)
	}
	var view struct{ Assembly string }
	if err := json.Unmarshal(b, &view); err != nil {
		t.Fatal(err)
	}
	names := []string{"hao_runtime", "hao_runtime_fold_catalog"}
	tree, err := place.OpenTree(c.Top, view.Assembly)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := place.OpenTree(c.Reference, view.Assembly)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		row, ok := tree.Find(name)
		if !ok {
			t.Fatal(name)
		}
		if _, err := os.Lstat(row.Path); !os.IsNotExist(err) {
			t.Fatalf("expected a fresh destination: %s", row.Path)
		}
	}
	id := jobs.MakeStep(names[0])
	plan := work.Plan{Layers: []work.Layer{{ID: "runtime"}}, Steps: []work.Step{{ID: id, Layer: "runtime"}}}
	task := jobs.Begin(t.Context(), plan, func(r *jobs.Run) error {
		return r.Step(id, func(ctx context.Context, rep *work.Report) error {
			got, err := place.All(ctx, rep, c.Top, b, c.Cache)
			if err != nil {
				return err
			}
			if !slices.Equal(got.Waiting, names) {
				t.Errorf("waiting: %v", got.Waiting)
			}
			for _, name := range names {
				row, _ := ref.Find(name)
				t.Logf("checking previously completed %s against %s", name, row.SHA256)
			}
			j := job{tree: ref}
			return j.part(names)(ctx, rep)
		})
	})
	for range task.Events() {
	}
	if err := task.Wait(); err != nil {
		t.Fatal(err)
	}
}
