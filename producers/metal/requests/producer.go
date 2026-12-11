package requests

import (
	"context"
	"fmt"

	"github.com/lythka/hao/core/producer"
)

// Producer returns the stamped B2 Producer for local shader request generation.
func Producer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:     producer.OpCachesShaderRequests,
		Family:   "metal",
		Package:  "producers/metal/requests",
		Reads:    []string{"system", "requests"},
		Writes:   []string{"data"},
		Provides: []string{"caches.shader_requests"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		cr, ok := req.Settings.(producer.CacheGenRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("caches.shader_requests: expected CacheGenRequest, got %T", req.Settings)
		}
		list, err := LoadRequestList(cr.ListPath)
		if err != nil {
			return producer.Result{}, err
		}
		files, _, err := Generate(ctx, list, cr.SystemRoot, cr.DataRoot)
		if err != nil {
			return producer.Result{}, err
		}
		out := make([]producer.CacheGenFile, len(files))
		for i, f := range files {
			out[i] = producer.CacheGenFile{RelPath: f.RelPath, SHA256: f.SHA256, Size: f.Size, Reason: f.Reason}
		}
		return producer.Result{Output: producer.CacheGenResult{Files: out}}, nil
	})
}
