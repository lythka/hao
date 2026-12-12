package kcbuilder

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/producers/inputs/apple27"
)

// Producer returns the pure stamped B2 Producer for Tahoe kernel collection builder extraction.
func Producer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:    producer.OpDonorKCBuilder,
		Family:  "inputs",
		Package: "producers/inputs/kcbuilder",
		Pure:    true,
		Reads:   []string{"repo", "cache"},
		Writes:  []string{"row"},
		Rows:    []string{Row},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		if req.StageDir == "" {
			return producer.Result{}, errors.New("donor.kcbuilder: private StageDir is required")
		}
		repoView, cacheView := req.Views["repo"], req.Views["cache"]
		if repoView == nil || repoView.Root() == nil || cacheView == nil || cacheView.Root() == nil {
			return producer.Result{}, errors.New("donor.kcbuilder: read-only repo and cache views are required")
		}
		ks, ok := req.Settings.(producer.KCBuilderSettings)
		if !ok || ks.CacheFile == "" {
			return producer.Result{}, fmt.Errorf("donor.kcbuilder: expected KCBuilderSettings with CacheFile, got %T", req.Settings)
		}
		c := Config{
			Top:      repoView.Root().Name(),
			Cache:    filepath.Join(cacheView.Root().Name(), filepath.FromSlash(ks.CacheFile)),
			CachePin: apple27.Pin(ks.CachePin),
			Commit:   ks.Commit,
		}
		if err := Stage(ctx, req.Report, c, nil, req.StageDir); err != nil {
			return producer.Result{}, err
		}
		file := filepath.Join(req.StageDir, filepath.Base(library))
		if len(ks.RowSHA256) == 64 {
			got, herr := work.HashFile(ctx, nil, file, nil)
			if herr != nil {
				return producer.Result{}, herr
			}
			if got != ks.RowSHA256 {
				return producer.Result{}, &work.Stop{
					What: what + " did not come out as this release expects", Why: "a checksum is different",
					Left: "it was removed", Do: []string{"Start again. If it happens again, send a report: it is a fault in hao."},
					Err: fmt.Errorf("sha256 %s, want %s", got, ks.RowSHA256),
				}
			}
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
