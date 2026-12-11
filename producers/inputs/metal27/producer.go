package metal27

import (
	"context"
	"fmt"

	"github.com/lythka/hao/core/producer"
)

// Producer returns the stamped B2 Producer for Metal27 row completion.
func Producer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:    producer.OpDonorMetal27,
		Family:  "inputs",
		Package: "producers/inputs/metal27",
		Rows:    []string{Row},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		rb, ok := req.Settings.(producer.RowBuildRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("donor.metal27: expected RowBuildRequest, got %T", req.Settings)
		}
		return producer.Result{}, Make(ctx, req.Report, Config{
			Top:     rb.Top,
			Store:   rb.Store,
			Rosetta: rb.ImagePath,
			Work:    rb.WorkDir,
		})
	})
}
