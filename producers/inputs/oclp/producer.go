package oclp

import (
	"context"
	"fmt"

	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/producers/inputs/apple27"
)

// Producer returns the stamped B2 Producer for OCLP hardware row extraction.
func Producer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:    producer.OpDonorOCLP,
		Family:  "inputs",
		Package: "producers/inputs/oclp",
		Rows:    []string{Row},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		rb, ok := req.Settings.(producer.RowBuildRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("donor.oclp: expected RowBuildRequest, got %T", req.Settings)
		}
		c := Config{Top: rb.Top, Store: rb.Store, Work: rb.WorkDir, Commit: rb.Commit}
		if rb.Extra != nil {
			c.Image, _ = rb.Extra["image"].(string)
			c.ImagePin, _ = rb.Extra["image_pin"].(apple27.Pin)
			c.Source, _ = rb.Extra["source"].(string)
			c.SourcePin, _ = rb.Extra["source_pin"].(apple27.Pin)
			c.Profile, _ = rb.Extra["profile"].(string)
		}
		return producer.Result{}, Make(ctx, req.Report, c)
	})
}
