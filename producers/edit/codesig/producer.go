package codesig

import (
	"context"
	"fmt"

	"github.com/lythka/hao/core/producer"
)

// Producer returns the stamped B2 Producer for Mach-O code signature slot reservation.
func Producer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:    producer.OpCodesigReserve,
		Family:  "edit",
		Package: "producers/edit/codesig",
		Reads:   []string{"macho"},
	}, func(_ context.Context, req producer.Request) (producer.Result, error) {
		rr, ok := req.Settings.(producer.CodesigReserveRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("codesig.reserve: expected CodesigReserveRequest, got %T", req.Settings)
		}
		out, err := Reserve(rr.Bytes)
		return producer.Result{Output: producer.CodesigReserveResult{Bytes: out}}, err
	})
}
