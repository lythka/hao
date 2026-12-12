package kernel

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/work"
)

// Producer returns the pure stamped B2 Producer for darwin27-kernel linking.
func Producer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:         producer.OpKernelLink,
		Family:       "kernel",
		Package:      "producers/kernel",
		Pure:         true,
		Reads:        []string{"system", "recipe"},
		Writes:       []string{"system", "preboot"},
		HookRecipes:  []string{"darwin27-kernel"},
		StageRecipes: []string{"darwin27-kernel"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		if req.StageDir == "" {
			return producer.Result{}, errors.New("kernel.link: private StageDir is required")
		}
		sysView, recView := req.Views["system"], req.Views["recipe"]
		if sysView == nil || sysView.Root() == nil || recView == nil || recView.Root() == nil {
			return producer.Result{}, errors.New("kernel.link: read-only system and recipe views are required")
		}
		ks, ok := req.Settings.(producer.KernelLinkSettings)
		if !ok || ks.Group == "" {
			return producer.Result{}, fmt.Errorf("kernel.link: expected KernelLinkSettings with Group, got %T", req.Settings)
		}
		plan, err := StageLink(ctx, sysView.Root(), recView.Root(), ks.Group, req.StageDir)
		if err != nil {
			return producer.Result{}, err
		}
		res := producer.Result{Output: plan}
		if plan.Prelinked {
			entries := make([]delta.Entry, 0, len(plan.Names))
			for _, n := range plan.Names {
				rel := path.Join(collections, n)
				full := filepath.Join(req.StageDir, filepath.FromSlash(rel))
				sum, err := work.HashFile(ctx, nil, full, nil)
				if err != nil {
					return producer.Result{}, err
				}
				st, err := os.Stat(full)
				if err != nil {
					return producer.Result{}, err
				}
				entries = append(entries, delta.Entry{
					Path:   rel,
					Kind:   delta.KindFile,
					SHA256: sum,
					Size:   st.Size(),
					Mode:   "0644",
					Reason: "linked Intel Darwin 27 kernel collection",
				})
				res.Artifacts = append(res.Artifacts, artifact.Artifact{
					Name:   rel,
					Kind:   artifact.ArtifactBlob,
					Scope:  artifact.ScopeFile,
					Digest: artifact.Digest(sum),
					Size:   st.Size(),
					Path:   rel,
				})
			}
			res.Delta = &delta.Delta{Part: delta.PartSystem, Entries: entries}
		}
		return res, nil
	})
}
