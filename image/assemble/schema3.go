package assemble

import (
	"context"
	"fmt"

	"github.com/lythka/hao/patcher/delta"
	"github.com/lythka/hao/patcher/schema3"
)

// Schema3ApplyResult summarizes direct overlay-free application of a schema: 3 plan stage
// onto a target part root, with checkpoint verification against pristine stock.
type Schema3ApplyResult struct {
	Applied    []*schema3.ApplyReport
	LateOps    []schema3.LateOp
	Checkpoint *delta.CheckpointReport
}

// ApplySchema3Stage applies every patch in plan whose Stage matches stage directly onto
// partRoot (with zero intermediate overlay staging directories), records every file change
// into led, and immediately enforces the "Zero Unexplained Diffs From Stock" checkpoint
// against stock via VerifyPartCheckpoint.
//
// Group 2 typed late ops (kc.link, hao.embed-stubs, hao.record-identities, hao.stamp,
// oc.bind-kernel-repairs, cryptex.rebuild, aot.build) are collected in execution order and
// returned for the stage's native Go handler to run.
func ApplySchema3Stage(
	ctx context.Context,
	plan *schema3.PlanResult,
	stage string,
	partRoot string,
	stock *delta.StockManifest,
	led *delta.Ledger,
	src schema3.SourceResolver,
) (*Schema3ApplyResult, error) {
	if plan == nil {
		return nil, fmt.Errorf("schema3 plan is required")
	}
	if stock == nil {
		return nil, fmt.Errorf("stock manifest is required for direct schema3 stage %q", stage)
	}
	if led == nil {
		return nil, fmt.Errorf("delta ledger is required for direct schema3 stage %q", stage)
	}
	led.AttachStock(stock)

	out := &Schema3ApplyResult{}
	for _, entry := range plan.Selected {
		if entry.Patch.Stage != stage {
			continue
		}
		rep, err := schema3.ApplyToRoot(ctx, entry.Patch, partRoot, src, led, stock)
		if err != nil {
			return nil, fmt.Errorf("apply schema3 patch %s: %w", entry.Patch.ID, err)
		}
		out.Applied = append(out.Applied, rep)
		out.LateOps = append(out.LateOps, rep.LateOps...)
	}

	cp, err := VerifyPartCheckpoint(ctx, stock, partRoot, led)
	if err != nil {
		return nil, err
	}
	out.Checkpoint = cp
	return out, nil
}
