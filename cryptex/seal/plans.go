package cryptex

import (
	"context"
	"fmt"
	"os"

	"github.com/lythka/hao/cryptex/seal/cachefix"
	"github.com/lythka/hao/internal/core/producer"
	"github.com/lythka/hao/internal/core/pyjson"
)

// carrierPlan is the code identity carrier's edits for the x86_64 family in DYLD and its record, from the row
// codeid_carrier in CARRIER (codeid_carrier.py plan_cache_family, in Go).
func carrierPlan(dyld, carrier string) (*cachefix.Plan, *pyjson.Object, error) {
	cache, err := os.OpenRoot(dyld)
	if err != nil {
		return nil, nil, err
	}
	defer cache.Close()
	row, err := os.OpenRoot(carrier)
	if err != nil {
		return nil, nil, err
	}
	defer row.Close()
	res, err := producer.Default().Run(context.Background(), producer.OpIdentityCarrier, producer.Request{
		Settings: producer.IdentityCarrierRequest{Cache: cache, Row: row},
	})
	if err != nil {
		return nil, nil, err
	}
	planned, ok := res.Output.(*producer.IdentityCarrierResult)
	if !ok || planned == nil {
		return nil, nil, fmt.Errorf("identity carrier producer returned unexpected output %T", res.Output)
	}
	plan := &cachefix.Plan{}
	for _, f := range planned.Files {
		plan.Add(f.Name)
		for _, e := range f.Edits {
			plan.Add(f.Name, cachefix.Edit{Offset: int64(e.Offset), Before: e.Before, After: e.After, Reason: e.Reason})
		}
	}
	hooks := pyjson.New()
	for _, h := range planned.Hooks {
		hooks.Set(h[0], h[1])
	}
	return plan, pyjson.New().Set("text", planned.Text).Set("data", planned.Data).Set("hooks", hooks).Set("stubs", planned.Stubs), nil
}

// reasons is a plan as the record keeps it: {file: [reason]}.
func reasons(p *cachefix.Plan) *pyjson.Object {
	o := pyjson.New()
	for _, name := range p.Names() {
		list := []any{}
		for _, e := range p.Edits(name) {
			list = append(list, e.Reason)
		}
		o.Set(name, list)
	}
	return o
}
