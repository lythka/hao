package aot

import (
	"context"
	"fmt"

	"github.com/lythka/hao/core/producer"
)

// Producers returns the stamped B2 Producers for AOT cache inspection and installation.
func Producers() []producer.Producer {
	return []producer.Producer{
		producer.NewFunc(producer.Spec{
			Name:    producer.OpAOTLook,
			Family:  "runtime",
			Package: "producers/runtime/aot",
			Reads:   []string{"system"},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			lr, ok := req.Settings.(producer.AOTLookRequest)
			if !ok {
				return producer.Result{}, fmt.Errorf("aot.look: expected AOTLookRequest, got %T", req.Settings)
			}
			s, err := Look(ctx, req.Report, lr.SystemRoot)
			if err != nil {
				return producer.Result{}, err
			}
			conv := func(in []Program) []producer.AOTProgram {
				out := make([]producer.AOTProgram, len(in))
				for i, p := range in {
					out[i] = producer.AOTProgram{Path: p.Path, UUID: p.UUID, Why: p.Why, Raw: p}
				}
				return out
			}
			return producer.Result{
				Output: producer.AOTLookResult{
					Line:    s.Line(),
					Stale:   conv(s.Stale),
					Missing: conv(s.Missing),
				},
			}, nil
		}),
		producer.NewFunc(producer.Spec{
			Name:    producer.OpAOTInstall,
			Family:  "runtime",
			Package: "producers/runtime/aot",
			Reads:   []string{"scratch"},
			Writes:  []string{"system"},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			ir, ok := req.Settings.(producer.AOTInstallRequest)
			if !ok {
				return producer.Result{}, fmt.Errorf("aot.install: expected AOTInstallRequest, got %T", req.Settings)
			}
			progs := make([]Program, 0, len(ir.Programs))
			for _, p := range ir.Programs {
				if raw, ok := p.Raw.(Program); ok {
					progs = append(progs, raw)
				} else {
					progs = append(progs, Program{Path: p.Path, Why: p.Why})
				}
			}
			return producer.Result{}, Install(ir.SystemRoot, ir.ScratchDir, progs)
		}),
	}
}
