package controlcenter

import (
	"context"
	"fmt"
	"os"

	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/core/producer"
)

// Producer returns the stamped B2 Producer for Control Center guards.
func Producer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:        producer.OpControlCenterGuards,
		Family:      "runtime",
		Package:     "producers/runtime/controlcenter",
		Reads:       []string{"system", "pristine"},
		Writes:      []string{"system"},
		HookRecipes: []string{"golden-gate-control-center-guards"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		hc, ok := req.Settings.(producer.HookContext)
		if !ok {
			return producer.Result{}, fmt.Errorf("controlcenter.guards: expected HookContext, got %T", req.Settings)
		}
		var lines []string
		err := hc.WithPristine(ctx, func(pristine *os.Root) error {
			done, err := Install(ctx, req.Report, hc.SystemRoot, pristine, "")
			if done != nil {
				lines = append(lines, done.Lines...)
			}
			return err
		})
		if err != nil {
			return producer.Result{Lines: lines}, err
		}
		return producer.Result{
			Lines: lines,
			Delta: &delta.Delta{
				Part: delta.PartSystem,
				Entries: []delta.Entry{
					{Path: Path, Reason: "Control Center x86_64/arm64e guard stub"},
					{Path: Record, Reason: "Control Center guards installation record"},
				},
			},
		}, nil
	})
}
