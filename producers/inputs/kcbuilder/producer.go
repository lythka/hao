package kcbuilder

import (
	"context"
	"fmt"

	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/producers/inputs/apple27"
)

// Producer returns the stamped B2 Producer for Tahoe kernel collection builder extraction.
func Producer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:    producer.OpDonorKCBuilder,
		Family:  "inputs",
		Package: "producers/inputs/kcbuilder",
		Rows:    []string{Row},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		rb, ok := req.Settings.(producer.RowBuildRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("donor.kcbuilder: expected RowBuildRequest, got %T", req.Settings)
		}
		c := Config{Top: rb.Top, Store: rb.Store, Work: rb.WorkDir, Commit: rb.Commit}
		if rb.Extra != nil {
			c.Cache, _ = rb.Extra["cache"].(string)
			c.CachePin, _ = rb.Extra["cache_pin"].(apple27.Pin)
		}
		return producer.Result{}, Make(ctx, req.Report, c)
	})
}
