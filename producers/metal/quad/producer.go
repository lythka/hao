package quad

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/producer"
)

// Producer returns the pure stamped B2 Producer for HD 4000 quad GPU runtime completion.
func Producer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:    producer.OpMetalQuad,
		Family:  "metal",
		Package: "producers/metal/quad",
		Pure:    true,
		Reads:   []string{"oclp", "worker"},
		Writes:  []string{"row"},
		Rows:    []string{Row},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		if req.StageDir == "" {
			return producer.Result{}, errors.New("metal.quad: private StageDir is required")
		}
		oclpView, workerView := req.Views["oclp"], req.Views["worker"]
		if oclpView == nil || oclpView.Root() == nil || workerView == nil || workerView.Root() == nil {
			return producer.Result{}, errors.New("metal.quad: read-only oclp and worker views are required")
		}
		qs, ok := req.Settings.(producer.MetalQuadSettings)
		if !ok || qs.WorkerFile == "" {
			return producer.Result{}, fmt.Errorf("metal.quad: expected MetalQuadSettings with WorkerFile, got %T", req.Settings)
		}
		workerPath := filepath.Join(workerView.Root().Name(), filepath.FromSlash(qs.WorkerFile))
		if err := Stage(ctx, req.Report, oclpView.Root().Name(), workerPath, qs.WorkerSHA256, req.StageDir); err != nil {
			return producer.Result{}, err
		}
		var arts []artifact.Artifact
		err := filepath.WalkDir(req.StageDir, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil || d.IsDir() {
				return werr
			}
			raw, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(req.StageDir, p)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			arts = append(arts, artifact.Artifact{
				Name: rel, Kind: artifact.ArtifactBlob, Scope: artifact.ScopeFile,
				Digest: artifact.DigestBytes(raw), Size: int64(len(raw)), Path: rel,
			})
			return nil
		})
		return producer.Result{Artifacts: arts}, err
	})
}
