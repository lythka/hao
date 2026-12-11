package assemble

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/lythka/hao/internal/image/icons"
	"github.com/lythka/hao/internal/image/seeds"
	shaderreq "github.com/lythka/hao/metal/shaders/requests"
	"github.com/lythka/hao/internal/engine/delta"
)

// LocalCacheReport summarizes the offline local cache generation step (Stage 5 Data)
// executed against the assembled System volume, with zero harvested laptop blobs.
type LocalCacheReport struct {
	ShaderFiles int
	IconFiles   int
	SeedFiles   int
	Checkpoint  *delta.CheckpointReport
}

// GenerateLocalCaches executes the 3 declarative local cache generators (metal/shaders/requests,
// gen/icons, gen/seeds) against systemRoot, writes outputs into dataRoot, records every
// generated file in led under delta.PartData (Origin.Kind = "generated"), and immediately
// enforces VerifyPartCheckpoint against dataStock (0 unexplained diffs from stock).
func GenerateLocalCaches(
	ctx context.Context,
	requestsDir string,
	systemRoot string,
	dataRoot string,
	dataStock *delta.StockManifest,
	led *delta.Ledger,
) (*LocalCacheReport, error) {
	if dataStock == nil || led == nil {
		return nil, fmt.Errorf("dataStock and ledger are required for local cache generation")
	}
	led.AttachStock(dataStock)

	rep := &LocalCacheReport{}
	recordGen := func(patchID, relPath, sha string, size int64, reason string) error {
		e := delta.Entry{
			Path:   relPath,
			Kind:   delta.KindFile,
			Patch:  patchID,
			Status: delta.StatusTested,
			SHA256: sha,
			Size:   size,
			Mode:   "0644",
			Owner:  "root:wheel",
			Origin: &delta.Origin{
				Kind: "generated",
				Name: patchID,
			},
			Reason: reason,
		}
		return led.RecordInstall(delta.PartData, e)
	}

	// 1. Shaders
	shReq, err := shaderreq.LoadRequestList(filepath.Join(requestsDir, "shaders.json"))
	if err != nil {
		return nil, err
	}
	shFiles, _, err := shaderreq.Generate(ctx, shReq, systemRoot, dataRoot)
	if err != nil {
		return nil, fmt.Errorf("gen/shaders: %w", err)
	}
	for _, f := range shFiles {
		if err := recordGen("gen-shaders", f.RelPath, f.SHA256, f.Size, f.Reason); err != nil {
			return nil, err
		}
	}
	rep.ShaderFiles = len(shFiles)

	// 2. Icons
	icReq, err := icons.LoadRequestList(filepath.Join(requestsDir, "icons.json"))
	if err != nil {
		return nil, err
	}
	icFiles, _, err := icons.Generate(ctx, icReq, systemRoot, dataRoot)
	if err != nil {
		return nil, fmt.Errorf("gen/icons: %w", err)
	}
	for _, f := range icFiles {
		if err := recordGen("gen-icons", f.RelPath, f.SHA256, f.Size, f.Reason); err != nil {
			return nil, err
		}
	}
	rep.IconFiles = len(icFiles)

	// 3. Seeds (font registry + User Template container stubs)
	sdReq, err := seeds.LoadRequestList(filepath.Join(requestsDir, "seeds.json"))
	if err != nil {
		return nil, err
	}
	sdFiles, _, err := seeds.Generate(ctx, sdReq, systemRoot, dataRoot)
	if err != nil {
		return nil, fmt.Errorf("gen/seeds: %w", err)
	}
	for _, f := range sdFiles {
		if err := recordGen("gen-seeds", f.RelPath, f.SHA256, f.Size, f.Reason); err != nil {
			return nil, err
		}
	}
	rep.SeedFiles = len(sdFiles)

	cp, err := VerifyPartCheckpoint(ctx, dataStock, dataRoot, led)
	if err != nil {
		return nil, err
	}
	rep.Checkpoint = cp
	return rep, nil
}
