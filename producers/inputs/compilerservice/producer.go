package compilerservice

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/producer"
)

// Producer returns the pure stamped B2 Producer for Metal compiler service completion.
func Producer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:    producer.OpDonorCompilerService,
		Family:  "inputs",
		Package: "producers/inputs/compilerservice",
		Pure:    true,
		Reads:   []string{"row", "oclp"},
		Writes:  []string{"row"},
		Rows:    []string{Row},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		if req.StageDir == "" {
			return producer.Result{}, errors.New("donor.compilerservice: private StageDir is required")
		}
		rowView, oclpView := req.Views["row"], req.Views["oclp"]
		if rowView == nil || rowView.Root() == nil || oclpView == nil || oclpView.Root() == nil {
			return producer.Result{}, errors.New("donor.compilerservice: read-only row and oclp views are required")
		}
		rel, err := Stage(ctx, req.Report, rowView.Root().Name(), oclpView.Root().Name(), req.StageDir)
		if err != nil {
			return producer.Result{}, err
		}
		raw, err := os.ReadFile(filepath.Join(req.StageDir, filepath.FromSlash(rel)))
		if err != nil {
			return producer.Result{}, err
		}
		return producer.Result{
			Artifacts: []artifact.Artifact{{
				Name: rel, Kind: artifact.ArtifactBlob, Scope: artifact.ScopeFile,
				Digest: artifact.DigestBytes(raw), Size: int64(len(raw)), Path: rel,
			}},
			Output: producer.RowStageResult{RelPath: rel},
		}, nil
	})
}
