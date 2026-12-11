package apple27

import (
	"context"
	"fmt"

	"github.com/lythka/hao/core/producer"
)

// Producers returns the stamped B2 Producers for macOS 27 IPSW extraction and read-only mounts.
func Producers() []producer.Producer {
	return []producer.Producer{
		producer.NewFunc(producer.Spec{
			Name:    producer.OpApple27Mount,
			Family:  "inputs",
			Package: "producers/inputs/apple27",
			Reads:   []string{"image"},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			mr, ok := req.Settings.(producer.MountRequest)
			if !ok {
				return producer.Result{}, fmt.Errorf("donor.apple27.mount: expected MountRequest, got %T", req.Settings)
			}
			return producer.Result{}, Mounted(ctx, req.Report, mr.WorkDir, mr.ImagePath, mr.Use, mr.Options...)
		}),
		producer.NewFunc(producer.Spec{
			Name:    producer.OpDonorApple27,
			Family:  "inputs",
			Package: "producers/inputs/apple27",
			Rows:    []string{"golden_gate_userspace", "golden_gate_basesystem", "golden_gate_installer_art", "darwin27_kernel"},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			ar, ok := req.Settings.(producer.Apple27Request)
			if !ok {
				return producer.Result{}, fmt.Errorf("donor.apple27: expected Apple27Request, got %T", req.Settings)
			}
			m := New(Config{
				IPSW:    ar.IPSW,
				IPSWPin: ar.IPSWPin,
				Tool:    ar.Tool,
				ToolPin: ar.ToolPin,
				Work:    ar.Work,
				Commit:  ar.Commit,
			})
			defer m.Close()
			switch ar.Action {
			case "userspace":
				return producer.Result{}, m.Userspace(ctx, req.Report, ar.Out, ar.Pin)
			case "basesystem":
				return producer.Result{}, m.BaseSystem(ctx, req.Report, ar.Out, ar.Pin)
			case "installer_art":
				return producer.Result{}, m.InstallerArt(ctx, req.Report, ar.BasePath, ar.Out, ar.Pin)
			case "kernel":
				return producer.Result{}, m.Kernel(ctx, req.Report, ar.ImagePath, ar.Out, ar.Pin)
			default:
				return producer.Result{}, fmt.Errorf("donor.apple27: unknown action %q", ar.Action)
			}
		}),
	}
}
