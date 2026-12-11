package metallib

import (
	"context"
	"fmt"
	"os"

	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/core/worker"
	shaderrepair "github.com/lythka/hao/producers/metal/repair"
)

// Producer returns the stamped B2 Producer for Metal library repair rows.
// mountFn and runWorker are injected by wiring to avoid cross-family dispatch.
func Producer(
	mountFn func(ctx context.Context, rep *work.Report, dir, image string, fn func(*os.Root) error, options ...string) error,
	runWorker func(ctx context.Context, rep *work.Report, w worker.Worker, req any, out string) (*worker.Result, error),
) producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:    producer.OpMetalMetallib,
		Family:  "metal",
		Package: "producers/metal/metallib",
		Rows:    Rows,
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		rb, ok := req.Settings.(producer.RowBuildRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("metal.metallib: expected RowBuildRequest, got %T", req.Settings)
		}
		w := rb.Repair
		if w.Path == "" {
			var err error
			w, err = shaderrepair.New(rb.Store)
			if err != nil {
				return producer.Result{}, err
			}
		}
		return producer.Result{}, Make(ctx, req.Report, Config{
			Top:       rb.Top,
			Store:     rb.Store,
			Repair:    w,
			Rows:      rb.Rows,
			Image:     rb.ImagePath,
			Work:      rb.WorkDir,
			Commit:    rb.Commit,
			Mount:     mountFn,
			RunWorker: runWorker,
		})
	})
}
