package hardware

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/lythka/hao/core/producer"
)

// Producers returns the stamped B2 Producers for hardware overlay application and Intel KDK thinning.
func Producers() []producer.Producer {
	return []producer.Producer{
		producer.NewFunc(producer.Spec{
			Name:    producer.OpHardwareApply,
			Family:  "inputs",
			Package: "producers/inputs/hardware",
			Reads:   []string{"artifact", "system", "data"},
			Writes:  []string{"system", "data"},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			hr, ok := req.Settings.(producer.HardwareApplyRequest)
			if !ok {
				return producer.Result{}, fmt.Errorf("hardware.apply: expected HardwareApplyRequest, got %T", req.Settings)
			}
			body, err := Apply(ctx, req.Report, Config{
				Artifact: hr.Artifact,
				System:   hr.System,
				Data:     hr.Data,
				Report:   hr.Report,
				UID:      hr.UID,
				GID:      hr.GID,
			})
			return producer.Result{Output: producer.HardwareApplyResult{Body: body}}, err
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
