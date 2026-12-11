package kernel

import (
	"context"
	"fmt"
	"os"

	"github.com/lythka/hao/core/producer"
)

// Producer returns the stamped B2 Producer for darwin27-kernel linking.
func Producer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:         producer.OpKernelLink,
		Family:       "kernel",
		Package:      "producers/kernel",
		Reads:        []string{"system", "hook"},
		Writes:       []string{"preboot"},
		HookRecipes:  []string{"darwin27-kernel"},
		StageRecipes: []string{"darwin27-kernel"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		hc, ok := req.Settings.(producer.HookContext)
		if !ok {
			return producer.Result{}, fmt.Errorf("kernel.link: expected HookContext, got %T", req.Settings)
		}
		h, err := os.OpenRoot(hc.Folder)
		if err != nil {
			return producer.Result{}, err
		}
		defer h.Close()
		err = Link(ctx, hc.SystemRoot, hc.PrebootRoot, h, hc.Group, hc.RunTool)
		return producer.Result{}, err
	})
}
