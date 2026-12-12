package metal27

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/producer"
)

// Producer returns the pure stamped B2 Producer for Metal27 row completion.
func Producer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:    producer.OpDonorMetal27,
		Family:  "inputs",
		Package: "producers/inputs/metal27",
		Pure:    true,
		Reads:   []string{"repo", "rosetta"},
		Writes:  []string{"row"},
		Rows:    []string{Row},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		if req.StageDir == "" {
			return producer.Result{}, errors.New("donor.metal27: private StageDir is required")
		}
		repoView, rosettaView := req.Views["repo"], req.Views["rosetta"]
		if repoView == nil || repoView.Root() == nil || rosettaView == nil || rosettaView.Root() == nil {
			return producer.Result{}, errors.New("donor.metal27: read-only repo and rosetta views are required")
		}
		if err := StageFromRosetta(ctx, req.Report, repoView.Root().Name(), rosettaView.Root(), req.StageDir); err != nil {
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
