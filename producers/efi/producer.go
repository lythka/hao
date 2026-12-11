package efi

import (
	"context"
	"fmt"

	"github.com/lythka/hao/core/producer"
)

// Producers returns the stamped B2 Producers for EFI assembly and QEMU reference EFI.
func Producers() []producer.Producer {
	return []producer.Producer{
		producer.NewFunc(producer.Spec{
			Name:    producer.OpEFIMake,
			Family:  "efi",
			Package: "producers/efi",
			Rows:    []string{Row},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			er, ok := req.Settings.(producer.EFIMakeRequest)
			if !ok {
				return producer.Result{}, fmt.Errorf("efi.make: expected EFIMakeRequest, got %T", req.Settings)
			}
			archives := make(map[string]Archive, len(er.Archives))
			for k, v := range er.Archives {
				archives[k] = Archive{Path: v.Path, Pin: v.Pin}
			}
			return producer.Result{}, Make(ctx, req.Report, Config{
				Record:    er.Record,
				RecordPin: er.RecordPin,
				Base:      er.Base,
				Name:      er.Name,
				Settings:  er.Settings,
				Archives:  archives,
				Work:      er.Work,
				Out:       er.Out,
			})
		}),
		producer.NewFunc(producer.Spec{
			Name:    producer.OpEFIQEMUReference,
			Family:  "efi",
			Package: "producers/efi",
			Rows:    []string{QEMURow},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			qr, ok := req.Settings.(producer.EFIQEMURequest)
			if !ok {
				return producer.Result{}, fmt.Errorf("efi.qemu_reference: expected EFIQEMURequest, got %T", req.Settings)
			}
			return producer.Result{}, MakeQEMUReference(ctx, req.Report, QEMUConfig{
				Out:        qr.Out,
				OpenCore:   qr.OpenCore,
				OCLPSource: qr.OCLPSource,
				HFSPlus:    qr.HFSPlus,
				VirtualSMC: qr.VirtualSMC,
				ConfigPath: qr.ConfigPath,
			})
		}),
	}
}
