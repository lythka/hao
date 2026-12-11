package runtime

import (
	"context"
	"fmt"

	"github.com/lythka/hao/core/producer"
)

// Producer returns the stamped B2 Producer for runtime archive assembly.
func Producer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:    producer.OpRuntimeArchive,
		Family:  "runtime",
		Package: "producers/runtime/archive",
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		rr, ok := req.Settings.(producer.RuntimeArchiveRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("runtime.archive: expected RuntimeArchiveRequest, got %T", req.Settings)
		}
		made, err := Make(ctx, req.Report, Archive{
			Top:     rr.Top,
			Root:    rr.Root,
			X86:     rr.X86,
			Cryptex: rr.Cryptex,
		})
		return producer.Result{Output: producer.RuntimeArchiveResult{Log: made.Log}}, err
	})
}
