package image

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/lythka/hao/internal/core/artifact"
	"github.com/lythka/hao/internal/core/delta"
)

// PartForVolumePath maps a volume key + relative path onto one of the 7 independent parts
// (system, kernel, cryptex, data, preboot, recovery, efi).
func PartForVolumePath(volume, relPath string) delta.Part {
	clean := strings.TrimLeft(filepath.ToSlash(relPath), "/")
	switch volume {
	case "esp", "efi":
		return delta.PartEFI
	case "data":
		return delta.PartData
	case "preboot":
		return delta.PartPreboot
	case "recovery":
		return delta.PartRecovery
	case "system":
		switch {
		case clean == "System/Library/Kernels" || strings.HasPrefix(clean, "System/Library/Kernels/"),
			clean == "System/Library/KernelCollections" || strings.HasPrefix(clean, "System/Library/KernelCollections/"):
			return delta.PartKernel
		case clean == "System/Volumes/Preboot/Cryptexes" || strings.HasPrefix(clean, "System/Volumes/Preboot/Cryptexes/"):
			return delta.PartCryptex
		default:
			return delta.PartSystem
		}
	default:
		return delta.PartSystem
	}
}

// OpenReadOnlyView exposes a mounted volume directory through core's read-only artifact.View contract.
func OpenReadOnlyView(name, dir string) (*artifact.DirView, error) {
	return artifact.OpenDirView(name, dir)
}

// VerifyPartCheckpoint enforces the "Zero Unexplained Diffs From Stock" invariant for one part root
// against its pristine stock manifest and the accumulated ledger.
func VerifyPartCheckpoint(ctx context.Context, stock *delta.StockManifest, partRoot string, led *delta.Ledger) (*delta.CheckpointReport, error) {
	if stock == nil {
		return nil, fmt.Errorf("stock manifest is required for checkpoint verification")
	}
	if led == nil {
		return nil, fmt.Errorf("delta ledger is required for checkpoint verification")
	}
	d, err := led.Build(stock.Part)
	if err != nil {
		return nil, err
	}
	return delta.VerifyRoot(ctx, stock, partRoot, delta.DefaultIgnorePrefixes, d)
}
