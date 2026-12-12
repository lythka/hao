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
			Pure:    true,
			Reads:   []string{"dmg"},
			Writes:  []string{"kdk"},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			if req.StageDir == "" {
				return producer.Result{}, errors.New("donor.kdk.expand: private StageDir is required")
			}
			dmgView := req.Views["dmg"]
			if dmgView == nil || dmgView.Root() == nil {
				return producer.Result{}, errors.New("donor.kdk.expand: read-only dmg view is required")
			}
			return producer.Result{}, StageFromMount(ctx, req.Report, dmgView.Root(), req.StageDir)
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
