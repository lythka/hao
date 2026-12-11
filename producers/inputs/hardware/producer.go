package hardware

import (
	"context"
	"fmt"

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
			Reads:   []string{"kdk"},
			Writes:  []string{"system"},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			kr, ok := req.Settings.(producer.HardwareIntelKDKRequest)
			if !ok {
				return producer.Result{}, fmt.Errorf("hardware.intel_kdk: expected HardwareIntelKDKRequest, got %T", req.Settings)
			}
			k, err := IntelKDK(ctx, req.Report, kr.ExtensionsDir, kr.OutDir)
			return producer.Result{Output: producer.HardwareIntelKDKResult{Excluded: k.Excluded, Thinned: k.Thinned}}, err
		}),
	}
}
