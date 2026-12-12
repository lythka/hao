package identity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"

	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/core/producer"
)

// PlanCarrierForProducer adapts Carrier into core/producer.IdentityCarrierResult.
func PlanCarrierForProducer(cache, row *os.Root) (*producer.IdentityCarrierResult, error) {
	planned, err := Carrier(cache, row)
	if err != nil {
		return nil, err
	}
	files := make([]producer.CarrierFile, len(planned.Files))
	for i, f := range planned.Files {
		edits := make([]producer.CarrierEdit, len(f.Edits))
		for j, e := range f.Edits {
			edits[j] = producer.CarrierEdit{Offset: e.Offset, Before: e.Before, After: e.After, Reason: e.Reason}
		}
		files[i] = producer.CarrierFile{Name: f.Name, Edits: edits}
	}
	return &producer.IdentityCarrierResult{
		Files: files,
		Text:  planned.Text,
		Data:  planned.Data,
		Stubs: planned.Stubs,
		Hooks: planned.Hooks,
	}, nil
}

// Producers returns the stamped B2 Producers for native identities and codeid carrier planning.
func Producers() []producer.Producer {
	return []producer.Producer{
		producer.NewFunc(producer.Spec{
			Name:        producer.OpNativeIdentities,
			Family:      "runtime",
			Package:     "producers/runtime/identity",
			Reads:       []string{"system", "pristine", "native_donor"},
			Writes:      []string{"system"},
			HookRecipes: []string{"golden-gate-native-identities"},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			hc, ok := req.Settings.(producer.HookContext)
			if !ok {
				return producer.Result{}, fmt.Errorf("identity.native: expected HookContext, got %T", req.Settings)
			}
			if hc.NativeDonorDir == "" {
				return producer.Result{}, errors.New("native-identities: the kit names no Tahoe native donors")
			}
			native, err := os.OpenRoot(filepath.Join(hc.NativeDonorDir, "payload/system"))
			if err != nil {
				return producer.Result{}, fmt.Errorf("native-identities: %w", err)
			}
			defer native.Close()
			var lines []string
			var entries []delta.Entry
			err = hc.WithPristine(ctx, func(pristine *os.Root) error {
				done, err := Install(ctx, req.Report, hc.SystemRoot, "", pristine, native)
				if done != nil {
					lines = append(lines, done.Lines...)
					if done.Found != nil {
						for _, r := range done.Found.Rows {
							entries = append(entries, delta.Entry{
								Path:   path.Join(Originals, r.Path),
								Reason: "Apple-signed original for ad-hoc re-signed native identity",
							})
						}
					}
				}
				return err
			})
			if err != nil {
				return producer.Result{Lines: lines}, err
			}
			entries = append(entries,
				delta.Entry{Path: List, Reason: "native identities list"},
				delta.Entry{Path: Record, Reason: "native identities record"},
			)
			return producer.Result{
				Lines: lines,
				Delta: &delta.Delta{Part: delta.PartSystem, Entries: entries},
			}, nil
		}),
		producer.NewFunc(producer.Spec{
			Name:    producer.OpIdentityCarrier,
			Family:  "runtime",
			Package: "producers/runtime/identity",
			Reads:   []string{"cache", "carrier_row"},
		}, func(_ context.Context, req producer.Request) (producer.Result, error) {
			cr, ok := req.Settings.(producer.IdentityCarrierRequest)
			if !ok {
				return producer.Result{}, fmt.Errorf("identity.carrier: expected IdentityCarrierRequest, got %T", req.Settings)
			}
			out, err := PlanCarrierForProducer(cr.Cache, cr.Row)
			return producer.Result{Output: out}, err
		}),
	}
}
