package assemble

import (
	"context"
	"path/filepath"

	"github.com/lythka/hao/internal/core/delta"
	diskimg "github.com/lythka/hao/internal/disk/image"
)

// PartForVolumePath maps an assembler volume key + relative path onto one of the 7 independent parts
// (system, kernel, cryptex, data, preboot, recovery, efi).
func PartForVolumePath(volume, relPath string) delta.Part {
	return diskimg.PartForVolumePath(volume, relPath)
}

// VerifyPartCheckpoint enforces the "Zero Unexplained Diffs From Stock" invariant for one part root
// against its pristine stock manifest and the accumulated ledger.
func VerifyPartCheckpoint(ctx context.Context, stock *delta.StockManifest, partRoot string, led *delta.Ledger) (*delta.CheckpointReport, error) {
	return diskimg.VerifyPartCheckpoint(ctx, stock, partRoot, led)
}

func (a *assembler) writeDeltas() error {
	if a.deltas == nil || a.work == "" {
		return nil
	}
	if len(a.deltas.Parts()) == 0 {
		return nil
	}
	_, err := a.deltas.WriteAll(filepath.Join(a.work, "deltas"))
	return err
}
