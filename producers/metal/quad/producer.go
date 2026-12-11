package quad

import (
	"context"
	"fmt"

	"github.com/lythka/hao/core/producer"
)

// Producer returns the stamped B2 Producer for HD 4000 quad GPU runtime completion.
func Producer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:    producer.OpMetalQuad,
		Family:  "metal",
		Package: "producers/metal/quad",
		Rows:    []string{Row},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		rb, ok := req.Settings.(producer.RowBuildRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("metal.quad: expected RowBuildRequest, got %T", req.Settings)
		}
		return producer.Result{}, Make(ctx, req.Report, Config{
			Store: rb.Store,
			OCLP:  rb.OCLPPath,
			Work:  rb.WorkDir,
		})
	})
}
