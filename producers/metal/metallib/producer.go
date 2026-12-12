package metallib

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
	"github.com/lythka/hao/core/worker"
	shaderrepair "github.com/lythka/hao/producers/metal/repair"
)

// Producer returns the pure stamped B2 Producer for Metal library repair rows.
// runWorker is injected by wiring to dispatch the external shader-repair helper without cross-family dispatch.
func Producer(
	runWorker func(ctx context.Context, rep *work.Report, w worker.Worker, req any, out string) (*worker.Result, error),
) producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:    producer.OpMetalMetallib,
		Family:  "metal",
		Package: "producers/metal/metallib",
		Pure:    true,
		Reads:   []string{"repo", "system", "worker"},
		Writes:  []string{"row"},
		Rows:    Rows,
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		if req.StageDir == "" {
			return producer.Result{}, errors.New("metal.metallib: private StageDir is required")
		}
		repoView, sysView, workerView := req.Views["repo"], req.Views["system"], req.Views["worker"]
		if repoView == nil || repoView.Root() == nil || sysView == nil || sysView.Root() == nil || workerView == nil || workerView.Root() == nil {
			return producer.Result{}, errors.New("metal.metallib: read-only repo, system, and worker views are required")
		}
		ms, ok := req.Settings.(producer.MetalMetallibSettings)
		if !ok || ms.WorkerFile == "" || len(ms.WorkerSHA256) != 64 {
			return producer.Result{}, fmt.Errorf("metal.metallib: expected MetalMetallibSettings with WorkerFile and WorkerSHA256, got %T", req.Settings)
		}
		w := worker.Worker{
			Path:   filepath.Join(workerView.Root().Name(), filepath.FromSlash(ms.WorkerFile)),
			SHA256: ms.WorkerSHA256,
			Phases: shaderrepair.Phases,
			Stops:  shaderrepair.Stops,
		}
		if err := StageFromSystem(ctx, req.Report, repoView.Root().Name(), sysView.Root(), w, runWorker, ms.Rows, ms.Commit, req.StageDir); err != nil {
			return producer.Result{}, err
		}
		var arts []artifact.Artifact
		err := filepath.WalkDir(req.StageDir, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil || d.IsDir() {
				return werr
			}
			raw, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(req.StageDir, p)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			arts = append(arts, artifact.Artifact{
				Name: rel, Kind: artifact.ArtifactBlob, Scope: artifact.ScopeFile,
				Digest: artifact.DigestBytes(raw), Size: int64(len(raw)), Path: rel,
			})
			return nil
		})
		return producer.Result{Artifacts: arts}, err
	})
}
