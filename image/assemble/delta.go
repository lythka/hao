package assemble

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/lythka/hao/patcher/delta"
	"github.com/lythka/hao/patcher/overlay"
)

// PartForVolumePath maps an assembler volume key + relative path onto one of the 7 independent parts
// (system, kernel, cryptex, data, preboot, recovery, efi).
func PartForVolumePath(volume, relPath string) delta.Part {
	clean := strings.TrimLeft(filepath.ToSlash(relPath), "/")
	switch volume {
	case overlay.ESP, "efi":
		return delta.PartEFI
	case overlay.Data:
		return delta.PartData
	case "preboot":
		return delta.PartPreboot
	case "recovery":
		return delta.PartRecovery
	case overlay.System:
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

// RecordOverlayDelta records every file and symlink written by an overlay/pack install step into led,
// classifying each entry against the 7 independent parts and preserving before/after SHA-256 digests
// and install metadata.
func RecordOverlayDelta(led *delta.Ledger, step *overlay.Step, rec *overlay.Record) error {
	if led == nil || rec == nil {
		return nil
	}
	fileMeta := map[string]overlay.File{}
	linkMeta := map[string]overlay.Link{}
	if step != nil {
		for _, f := range step.Files {
			fileMeta[f.Volume+":"+f.Path] = f
		}
		for _, l := range step.Links {
			linkMeta[l.Volume+":"+l.Path] = l
		}
	}
	for _, f := range rec.Files {
		part := PartForVolumePath(f.Volume, f.Path)
		e := delta.Entry{
			Path:   f.Path,
			Kind:   delta.KindFile,
			Patch:  rec.Recipe,
			SHA256: f.After,
		}
		if f.Before != nil && *f.Before != "" {
			e.StockSHA256 = *f.Before
		}
		if fm, ok := fileMeta[f.Volume+":"+f.Path]; ok {
			e.Mode = fm.Meta.Mode
			e.Owner = fm.Meta.Owner
			if fm.FromPack() {
				ops := make([]string, len(fm.PatchRecipes))
				for i, r := range fm.PatchRecipes {
					ops[i] = "pack:" + r
				}
				e.Ops = ops
			} else if fm.Base != nil && fm.Base.Edited {
				e.Ops = []string{"edit:" + rec.Recipe}
			} else {
				e.Origin = &delta.Origin{Kind: "hao", Name: rec.Recipe}
			}
		} else {
			e.Origin = &delta.Origin{Kind: "hao", Name: rec.Recipe}
		}
		if err := led.RecordInstall(part, e); err != nil {
			return fmt.Errorf("record delta %s (%s): %w", f.Path, part, err)
		}
	}
	for _, l := range rec.Links {
		part := PartForVolumePath(l.Volume, l.Path)
		e := delta.Entry{
			Path:   l.Path,
			Kind:   delta.KindSymlink,
			Patch:  rec.Recipe,
			Target: l.Target,
			Origin: &delta.Origin{Kind: "hao", Name: rec.Recipe},
		}
		if lm, ok := linkMeta[l.Volume+":"+l.Path]; ok {
			e.Owner = lm.Meta.Owner
		}
		if err := led.RecordInstall(part, e); err != nil {
			return fmt.Errorf("record symlink delta %s (%s): %w", l.Path, part, err)
		}
	}
	return nil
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
