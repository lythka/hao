package hardware

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/producer"
)

// Producers returns the pure stamped B2 Producers for hardware overlay planning and Intel KDK thinning.
func Producers() []producer.Producer {
	return []producer.Producer{
		producer.NewFunc(producer.Spec{
			Name:    producer.OpHardwareApply,
			Family:  "inputs",
			Package: "producers/inputs/hardware",
			Pure:    true,
			Reads:   []string{"artifact", "system", "data"},
			Writes:  []string{"system", "data"},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			if req.StageDir == "" {
				return producer.Result{}, errors.New("hardware.apply: private StageDir is required")
			}
			artView, sysView, dataView := req.Views["artifact"], req.Views["system"], req.Views["data"]
			if artView == nil || artView.Root() == nil || sysView == nil || sysView.Root() == nil || dataView == nil || dataView.Root() == nil {
				return producer.Result{}, errors.New("hardware.apply: read-only artifact, system, and data views are required")
			}
			var nowFn func() time.Time
			if req.Settings != nil {
				hs, ok := req.Settings.(producer.HardwareApplySettings)
				if !ok {
					return producer.Result{}, fmt.Errorf("hardware.apply: expected HardwareApplySettings, got %T", req.Settings)
				}
				if !hs.Now.IsZero() {
					t := hs.Now
					nowFn = func() time.Time { return t }
				}
			}
			plan, err := PlanApply(artView.Root(), sysView.Root(), dataView.Root(), req.StageDir, nowFn)
			if err != nil {
				return producer.Result{}, err
			}
			raw, err := os.ReadFile(filepath.Join(req.StageDir, filepath.FromSlash(plan.RecordStageRel)))
			if err != nil {
				return producer.Result{}, err
			}
			return producer.Result{
				Output: plan,
				Artifacts: []artifact.Artifact{{
					Name:   plan.RecordDstRel,
					Kind:   artifact.ArtifactBlob,
					Scope:  artifact.ScopeFile,
					Digest: artifact.DigestBytes(raw),
					Size:   int64(len(raw)),
					Path:   plan.RecordStageRel,
				}},
			}, nil
		}),
		producer.NewFunc(producer.Spec{
			Name:    producer.OpHardwareIntelKDK,
			Family:  "inputs",
			Package: "producers/inputs/hardware",
			Pure:    true,
			Reads:   []string{"kdk"},
			Writes:  []string{"system"},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			if req.StageDir == "" {
				return producer.Result{}, errors.New("hardware.intel_kdk: private StageDir is required")
			}
			kdkView := req.Views["kdk"]
			if kdkView == nil || kdkView.Root() == nil {
				return producer.Result{}, errors.New("hardware.intel_kdk: read-only kdk view is required")
			}
			if entries, err := os.ReadDir(req.StageDir); err == nil && len(entries) == 0 {
				_ = os.Remove(req.StageDir)
			}
			k, err := IntelKDK(ctx, req.Report, kdkView.Root().Name(), req.StageDir)
			return producer.Result{Output: producer.HardwareIntelKDKResult{Excluded: k.Excluded, Thinned: k.Thinned}}, err
		}),
	}
}
