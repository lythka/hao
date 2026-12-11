package compilerservice

import (
	"context"
	"fmt"

	"github.com/lythka/hao/core/producer"
)

// Producer returns the stamped B2 Producer for Metal compiler service completion.
func Producer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:    producer.OpDonorCompilerService,
		Family:  "inputs",
		Package: "producers/inputs/compilerservice",
		Rows:    []string{Row},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		rb, ok := req.Settings.(producer.RowBuildRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("donor.compilerservice: expected RowBuildRequest, got %T", req.Settings)
		}
		return producer.Result{}, Make(ctx, req.Report, Config{
			Store: rb.Store,
			OCLP:  rb.OCLPPath,
			Work:  rb.WorkDir,
		})
	})
}
