package producer

import (
	"context"
	"testing"

	"github.com/lythka/hao/internal/core/artifact"
)

func TestRegistryRegisterLookupAndStamps(t *testing.T) {
	reg := NewRegistry()
	called := false
	p := NewFunc(Spec{
		Name:         OpKernelLink,
		Family:       "kernel",
		Package:      "internal/image/step/kernel",
		Reads:        []string{"system", "hook"},
		Writes:       []string{"preboot"},
		HookRecipes:  []string{"darwin27-kernel"},
		StageRecipes: []string{"darwin27-kernel"},
	}, func(ctx context.Context, req Request) (Result, error) {
		called = true
		return Result{Lines: []string{"linked"}}, nil
	})
	reg.MustRegister(p)

	if !reg.HasHook("darwin27-kernel") || !reg.NeedsStage("darwin27-kernel") {
		t.Fatal("hook/stage metadata not indexed")
	}
	res, err := reg.RunHook(context.Background(), "darwin27-kernel", Request{})
	if err != nil || !called || len(res.Lines) != 1 || res.Lines[0] != "linked" {
		t.Fatalf("RunHook: %+v %v", res, err)
	}

	stamp := string(artifact.DigestBytes([]byte("kernel-pkg-v1")))
	reg.SetStamps(map[string]string{"internal/image/step/kernel": stamp})
	got, ok := reg.Identity(OpKernelLink)
	if !ok || string(got) != stamp {
		t.Fatalf("Identity = %q %v, want %q", got, ok, stamp)
	}
}
