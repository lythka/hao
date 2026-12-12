package kdk

import (
	"context"
	"errors"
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
			Pure:    true,
			Reads:   []string{"kdk"},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			kdkView := req.Views["kdk"]
			if kdkView == nil || kdkView.Root() == nil {
				return producer.Result{}, errors.New("donor.kdk.check: read-only kdk view is required")
			}
			ks, ok := req.Settings.(producer.KDKCheckSettings)
			if !ok || ks.DonorName == "" {
				return producer.Result{}, fmt.Errorf("donor.kdk.check: expected KDKCheckSettings with DonorName, got %T", req.Settings)
			}
			return producer.Result{}, CheckExpanded(ctx, kdkView.Root().Name(), ks.DonorName)
		}),
	}
}
