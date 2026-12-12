package efi

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/work"
)

func viewFilePath(views map[string]artifact.View, key, rel string) (string, error) {
	v := views[key]
	if v == nil || v.Root() == nil {
		return "", fmt.Errorf("read-only view %q is required", key)
	}
	if rel == "" {
		return "", fmt.Errorf("filename for view %q is required", key)
	}
	return filepath.Join(v.Root().Name(), filepath.FromSlash(rel)), nil
}

func collectStageArtifacts(stageDir string) ([]artifact.Artifact, error) {
	var arts []artifact.Artifact
	err := filepath.WalkDir(stageDir, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil || d.IsDir() {
			return werr
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(stageDir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		arts = append(arts, artifact.Artifact{
			Name:   rel,
			Kind:   artifact.ArtifactBlob,
			Scope:  artifact.ScopeFile,
			Digest: artifact.DigestBytes(raw),
			Size:   int64(len(raw)),
			Path:   rel,
		})
		return nil
	})
	return arts, err
}

// Producers returns the pure stamped B2 Producers for EFI assembly and QEMU reference EFI.
func Producers() []producer.Producer {
	return []producer.Producer{
		producer.NewFunc(producer.Spec{
			Name:    producer.OpEFIMake,
			Family:  "efi",
			Package: "producers/efi",
			Pure:    true,
			Reads:   []string{"record"},
			Writes:  []string{"esp"},
			Rows:    []string{Row},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			if req.StageDir == "" {
				return producer.Result{}, errors.New("efi.make: private StageDir is required")
			}
			es, ok := req.Settings.(producer.EFIMakeSettings)
			if !ok {
				return producer.Result{}, fmt.Errorf("efi.make: expected EFIMakeSettings, got %T", req.Settings)
			}
			recPath, err := viewFilePath(req.Views, "record", es.RecordFile)
			if err != nil {
				return producer.Result{}, fmt.Errorf("efi.make: %w", err)
			}
			archives := make(map[string]Archive, len(es.Archives))
			for k, v := range es.Archives {
				p, perr := viewFilePath(req.Views, "archive:"+k, v.File)
				if perr != nil {
					return producer.Result{}, fmt.Errorf("efi.make: archive %s: %w", k, perr)
				}
				archives[k] = Archive{Path: p, Pin: v.Pin}
			}
			if entries, rerr := os.ReadDir(req.StageDir); rerr == nil && len(entries) == 0 {
				_ = os.Remove(req.StageDir)
			}
			cfg := Config{
				Record:    recPath,
				RecordPin: es.RecordPin,
				Base:      es.Base,
				Name:      es.Name,
				Settings:  es.Settings,
				Archives:  archives,
				Work:      filepath.Dir(req.StageDir),
				Out:       req.StageDir,
			}
			if req.Report != nil {
				err = Make(ctx, req.Report, cfg)
			} else {
				_, err = work.RunStepWith(ctx, "efi.make", nil, func(sctx context.Context, rep *work.Report) error {
					return Make(sctx, rep, cfg)
				})
			}
			if err != nil {
				return producer.Result{}, err
			}
			arts, err := collectStageArtifacts(req.StageDir)
			if err != nil {
				return producer.Result{}, err
			}
			return producer.Result{Artifacts: arts}, nil
		}),
		producer.NewFunc(producer.Spec{
			Name:    producer.OpEFIQEMUReference,
			Family:  "efi",
			Package: "producers/efi",
			Pure:    true,
			Reads:   []string{"opencore", "oclp_source", "hfsplus", "virtualsmc", "config"},
			Writes:  []string{"esp"},
			Rows:    []string{QEMURow},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			if req.StageDir == "" {
				return producer.Result{}, errors.New("efi.qemu_reference: private StageDir is required")
			}
			qs, ok := req.Settings.(producer.EFIQEMUSettings)
			if !ok {
				return producer.Result{}, fmt.Errorf("efi.qemu_reference: expected EFIQEMUSettings, got %T", req.Settings)
			}
			oc, err := viewFilePath(req.Views, "opencore", qs.OpenCoreFile)
			if err != nil {
				return producer.Result{}, fmt.Errorf("efi.qemu_reference: %w", err)
			}
			oclpSrc, err := viewFilePath(req.Views, "oclp_source", qs.OCLPSourceFile)
			if err != nil {
				return producer.Result{}, fmt.Errorf("efi.qemu_reference: %w", err)
			}
			hfs, err := viewFilePath(req.Views, "hfsplus", qs.HFSPlusFile)
			if err != nil {
				return producer.Result{}, fmt.Errorf("efi.qemu_reference: %w", err)
			}
			vsmc, err := viewFilePath(req.Views, "virtualsmc", qs.VirtualSMCFile)
			if err != nil {
				return producer.Result{}, fmt.Errorf("efi.qemu_reference: %w", err)
			}
			cfgPath, err := viewFilePath(req.Views, "config", qs.ConfigFile)
			if err != nil {
				return producer.Result{}, fmt.Errorf("efi.qemu_reference: %w", err)
			}
			if entries, rerr := os.ReadDir(req.StageDir); rerr == nil && len(entries) == 0 {
				_ = os.Remove(req.StageDir)
			}
			if err := MakeQEMUReference(ctx, req.Report, QEMUConfig{
				Out:        req.StageDir,
				OpenCore:   oc,
				OCLPSource: oclpSrc,
				HFSPlus:    hfs,
				VirtualSMC: vsmc,
				ConfigPath: cfgPath,
			}); err != nil {
				return producer.Result{}, err
			}
			arts, err := collectStageArtifacts(req.StageDir)
			if err != nil {
				return producer.Result{}, err
			}
			return producer.Result{Artifacts: arts}, nil
		}),
	}
}
