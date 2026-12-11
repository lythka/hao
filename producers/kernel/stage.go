package kernel

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/core/producer"
)

const (
	macho64Magic  = 0xfeedfacf
	machoCPUX8664 = 0x01000007
)

// StageProducer returns a pure stamped B2 Producer (OpPureKernelStage) that
// validates an x86_64 Mach-O kernel from a read-only View, stages it into
// private StageDir, and returns an Artifact and core/delta.Delta without
// mutating any target root.
func StageProducer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:     producer.OpPureKernelStage,
		Family:   "kernel",
		Package:  "producers/kernel",
		Pure:     true,
		Provides: []string{"kernel.x86_64"},
		States:   []string{"system-edit"},
		Reads:    []string{"kernel", "system"},
		Writes:   []string{"System/Library/Kernels/kernel"},
		Effects:  []string{"delta:system"},
	}, runStage)
}

func runStage(_ context.Context, req producer.Request) (producer.Result, error) {
	cfg, ok := req.Settings.(producer.PureKernelStageSettings)
	if !ok {
		return producer.Result{}, fmt.Errorf("kernel.stage: expected PureKernelStageSettings, got %T", req.Settings)
	}
	if req.StageDir == "" {
		return producer.Result{}, errors.New("kernel.stage: private StageDir is required")
	}
	srcView := req.Views["kernel"]
	if srcView == nil {
		return producer.Result{}, errors.New("kernel.stage: read-only kernel view is required")
	}
	srcPath := cfg.SourcePath
	if srcPath == "" {
		srcPath = "kernel"
	}
	destPath := cfg.DestPath
	if destPath == "" {
		destPath = "System/Library/Kernels/kernel"
	}
	if !delta.PlainPath(destPath) {
		return producer.Result{}, fmt.Errorf("kernel.stage: unsafe dest path %q", destPath)
	}
	patch := cfg.Patch
	if patch == "" {
		patch = "x86-kernel"
	}
	mode := cfg.Mode
	if mode == "" {
		mode = "0644"
	}

	raw, err := srcView.ReadFile(srcPath)
	if err != nil {
		return producer.Result{}, fmt.Errorf("kernel.stage: read %s: %w", srcPath, err)
	}
	if len(raw) < 16 {
		return producer.Result{}, fmt.Errorf("kernel.stage: %s too short (%d bytes) to be a Mach-O 64-bit kernel", srcPath, len(raw))
	}
	magic := binary.LittleEndian.Uint32(raw[0:4])
	cpu := binary.LittleEndian.Uint32(raw[4:8])
	if magic != macho64Magic || cpu != machoCPUX8664 {
		return producer.Result{}, fmt.Errorf("kernel.stage: %s is not an x86_64 Mach-O64 binary (magic=0x%x cpu=0x%x)", srcPath, magic, cpu)
	}

	staged := filepath.Join(req.StageDir, filepath.FromSlash(destPath))
	if err := os.MkdirAll(filepath.Dir(staged), 0o755); err != nil {
		return producer.Result{}, err
	}
	if err := os.WriteFile(staged, raw, 0o644); err != nil {
		return producer.Result{}, err
	}

	verb := delta.VerbAdded
	var stockSHA string
	if sysView := req.Views["system"]; sysView != nil {
		if existing, err := sysView.ReadFile(destPath); err == nil {
			verb = delta.VerbReplaced
			stockSHA = string(artifact.DigestBytes(existing))
		} else if !errors.Is(err, fs.ErrNotExist) {
			return producer.Result{}, fmt.Errorf("kernel.stage: inspect stock %s: %w", destPath, err)
		}
	}

	dig := artifact.DigestBytes(raw)
	d := &delta.Delta{
		Schema: delta.SchemaVersion,
		Part:   delta.PartSystem,
		Entries: []delta.Entry{{
			Path:        destPath,
			Verb:        verb,
			Kind:        delta.KindFile,
			Patch:       patch,
			Status:      delta.StatusTested,
			Reason:      "stage x86_64 kernel",
			StockSHA256: stockSHA,
			SHA256:      string(dig),
			Size:        int64(len(raw)),
			Mode:        mode,
			Origin:      &delta.Origin{Kind: "apple", Name: patch},
		}},
	}
	if err := d.Validate(); err != nil {
		return producer.Result{}, err
	}
	return producer.Result{
		Artifacts: []artifact.Artifact{{
			Name:   destPath,
			Kind:   artifact.ArtifactBlob,
			Scope:  artifact.ScopeFile,
			Digest: dig,
			Size:   int64(len(raw)),
			Path:   destPath,
		}},
		Delta: d,
	}, nil
}
