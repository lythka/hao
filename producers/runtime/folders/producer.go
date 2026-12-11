package folders

import (
	"context"
	"fmt"

	"github.com/lythka/hao/core/producer"
)

// Producer returns the stamped B2 Producer for Data folder security.
func Producer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:        producer.OpFoldersSecure,
		Family:      "runtime",
		Package:     "producers/runtime/folders",
		Reads:       []string{"data"},
		Writes:      []string{"data"},
		PostRecipes: []string{"hao-command"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		hc, ok := req.Settings.(producer.HookContext)
		if !ok {
			return producer.Result{}, fmt.Errorf("folders.secure: expected HookContext, got %T", req.Settings)
		}
		return producer.Result{}, Secure(ctx, req.Report, hc.DataRoot)
	})
}
