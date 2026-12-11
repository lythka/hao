package livetext

import (
	"context"
	"fmt"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/core/worker"
)

// Producer returns the stamped B2 Producer for Live Text runtime row completion.
// newRepair and runWorker are injected by wiring to avoid cross-family dispatch.
func Producer(
	newRepair func(artifact.RowStore) (worker.Worker, error),
	runWorker func(ctx context.Context, rep *work.Report, w worker.Worker, req any, out string) (*worker.Result, error),
) producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:    producer.OpDonorLiveText,
		Family:  "inputs",
		Package: "producers/inputs/livetext",
		Rows:    []string{Row},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		rb, ok := req.Settings.(producer.RowBuildRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("donor.livetext: expected RowBuildRequest, got %T", req.Settings)
		}
		w := rb.Repair
		if w.Path == "" && rb.Store != nil && newRepair != nil {
			var err error
			w, err = newRepair(rb.Store)
			if err != nil {
				return producer.Result{}, err
			}
		}
		return producer.Result{}, Make(ctx, req.Report, Config{
			Store:     rb.Store,
			System:    rb.ImagePath,
			Repair:    w,
			Work:      rb.WorkDir,
			RunWorker: runWorker,
		})
	})
}
