package assemble

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/lythka/hao/internal/core/delta"
	"github.com/lythka/hao/internal/core/producer"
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
// gen/icons, gen/seeds) against systemRoot via core's producer registry, writes outputs into
// dataRoot, records every generated file in led under delta.PartData (Origin.Kind = "generated"),
// and immediately enforces VerifyPartCheckpoint against dataStock (0 unexplained diffs from stock).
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
	runCache := func(op, listFile, patchID, label string) (int, error) {
		res, err := producer.Default().Run(ctx, op, producer.Request{
			Settings: producer.CacheGenRequest{
				ListPath:   filepath.Join(requestsDir, listFile),
				SystemRoot: systemRoot,
				DataRoot:   dataRoot,
			},
		})
		if err != nil {
			return 0, fmt.Errorf("%s: %w", label, err)
		}
		out, ok := res.Output.(producer.CacheGenResult)
		if !ok {
			return 0, fmt.Errorf("%s: unexpected output %T", label, res.Output)
		}
		for _, f := range out.Files {
			e := delta.Entry{
				Path:   f.RelPath,
				Kind:   delta.KindFile,
				Patch:  patchID,
				Status: delta.StatusTested,
				SHA256: f.SHA256,
				Size:   f.Size,
				Mode:   "0644",
				Owner:  "root:wheel",
				Origin: &delta.Origin{
					Kind: "generated",
					Name: patchID,
				},
				Reason: f.Reason,
			}
			if err := led.RecordInstall(delta.PartData, e); err != nil {
				return 0, err
			}
		}
		return len(out.Files), nil
	}

	var err error
	if rep.ShaderFiles, err = runCache(producer.OpCachesShaderRequests, "shaders.json", "gen-shaders", "gen/shaders"); err != nil {
		return nil, err
	}
	if rep.IconFiles, err = runCache(producer.OpCachesIcons, "icons.json", "gen-icons", "gen/icons"); err != nil {
		return nil, err
	}
	if rep.SeedFiles, err = runCache(producer.OpCachesSeeds, "seeds.json", "gen-seeds", "gen/seeds"); err != nil {
		return nil, err
	}

	cp, err := VerifyPartCheckpoint(ctx, dataStock, dataRoot, led)
	if err != nil {
		return nil, err
	}
	rep.Checkpoint = cp
	return rep, nil
}
