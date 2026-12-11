package kdk

import (
	"context"
	"fmt"

	"github.com/lythka/hao/core/producer"
)

// Producers returns the stamped B2 Producers for KDK expansion and verification.
func Producers() []producer.Producer {
	return []producer.Producer{
		producer.NewFunc(producer.Spec{
			Name:    producer.OpDonorKDKExpand,
			Family:  "inputs",
			Package: "producers/inputs/kdk",
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			kr, ok := req.Settings.(producer.KDKExpandRequest)
			if !ok {
				return producer.Result{}, fmt.Errorf("donor.kdk.expand: expected KDKExpandRequest, got %T", req.Settings)
			}
			return producer.Result{}, Expand(ctx, req.Report, Config{
				Image: kr.Image,
				Pin:   kr.Pin,
				Work:  kr.Work,
				Out:   kr.Out,
			})
		}),
		producer.NewFunc(producer.Spec{
			Name:    producer.OpDonorKDKCheck,
			Family:  "inputs",
			Package: "producers/inputs/kdk",
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			kr, ok := req.Settings.(producer.KDKCheckRequest)
			if !ok {
				return producer.Result{}, fmt.Errorf("donor.kdk.check: expected KDKCheckRequest, got %T", req.Settings)
			}
			return producer.Result{}, CheckExpanded(ctx, kr.KDKDir, kr.DonorPath)
		}),
	}
}
