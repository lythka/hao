package shaderrepair

import (
	"context"
	"fmt"

	"github.com/lythka/hao/core/producer"
)

// Producer returns the stamped B2 Producer that resolves the shader-repair worker handle.
func Producer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:    producer.OpMetalShaderRepair,
		Family:  "metal",
		Package: "producers/metal/repair",
	}, func(_ context.Context, req producer.Request) (producer.Result, error) {
		sr, ok := req.Settings.(producer.ShaderRepairWorkerRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("metal.shader_repair: expected ShaderRepairWorkerRequest, got %T", req.Settings)
		}
		w, err := New(sr.Store)
		return producer.Result{Output: producer.ShaderRepairWorkerResult{Worker: w}}, err
	})
}
