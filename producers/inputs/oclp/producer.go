package oclp

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/producers/inputs/apple27"
)

// Producer returns the pure stamped B2 Producer for OCLP hardware row extraction.
func Producer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:    producer.OpDonorOCLP,
		Family:  "inputs",
		Package: "producers/inputs/oclp",
		Pure:    true,
		Reads:   []string{"repo", "psp", "source"},
		Writes:  []string{"row"},
		Rows:    []string{Row},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		if req.StageDir == "" {
			return producer.Result{}, errors.New("donor.oclp: private StageDir is required")
		}
		repoView, pspView, srcView := req.Views["repo"], req.Views["psp"], req.Views["source"]
		if repoView == nil || repoView.Root() == nil || pspView == nil || pspView.Root() == nil || srcView == nil || srcView.Root() == nil {
			return producer.Result{}, errors.New("donor.oclp: read-only repo, psp, and source views are required")
		}
		oset, ok := req.Settings.(producer.DonorOCLPSettings)
		if !ok || oset.SourceFile == "" {
			return producer.Result{}, fmt.Errorf("donor.oclp: expected DonorOCLPSettings with SourceFile, got %T", req.Settings)
		}
		srcPath := filepath.Join(srcView.Root().Name(), filepath.FromSlash(oset.SourceFile))
		if err := StageFromMount(
			ctx, req.Report, repoView.Root().Name(), pspView.Root(),
			srcPath, apple27.Pin(oset.SourcePin),
			oset.ImagePath, oset.ImageSHA, oset.Profile, oset.Commit, req.StageDir,
		); err != nil {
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
