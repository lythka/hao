package livetext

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
)

var shaderPhases = []worker.Phase{{ID: "repair", Doing: "rewriting shaders for the HD 4000", Unit: "functions"}}

var shaderStops = map[string]func(facts map[string]string) *work.Stop{
	"input-differs": func(f map[string]string) *work.Stop {
		why := f["library"] + ": " + f["reason"]
		if f["function"] != "" {
			why += " in " + f["function"]
		}
		return &work.Stop{What: "a Metal library of macOS 27 is not one hao can repair", Why: why, Left: "nothing was put in place",
			Do: []string{"Send a report: it is a fault in this release of hao."}}
	},
	"worker-failed": func(map[string]string) *work.Stop {
		return &work.Stop{What: "the repair of the Metal libraries went wrong", Left: "nothing was put in place",
			Do: []string{"Start again. If it happens again, send a report: it is a fault in hao."}}
	},
}

// Producer returns the pure stamped B2 Producer for Live Text runtime row completion.
// runWorker is injected by wiring to dispatch the external shader-repair helper without cross-family dispatch.
func Producer(
	runWorker func(ctx context.Context, rep *work.Report, w worker.Worker, req any, out string) (*worker.Result, error),
) producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:    producer.OpDonorLiveText,
		Family:  "inputs",
		Package: "producers/inputs/livetext",
		Pure:    true,
		Reads:   []string{"row", "system", "worker"},
		Writes:  []string{"row"},
		Rows:    []string{Row},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		if req.StageDir == "" {
			return producer.Result{}, errors.New("donor.livetext: private StageDir is required")
		}
		rowView, sysView, workerView := req.Views["row"], req.Views["system"], req.Views["worker"]
		if rowView == nil || rowView.Root() == nil || sysView == nil || sysView.Root() == nil || workerView == nil || workerView.Root() == nil {
			return producer.Result{}, errors.New("donor.livetext: read-only row, system, and worker views are required")
		}
		ls, ok := req.Settings.(producer.LiveTextSettings)
		if !ok || ls.WorkerFile == "" || len(ls.WorkerSHA256) != 64 {
			return producer.Result{}, fmt.Errorf("donor.livetext: expected LiveTextSettings with WorkerFile and WorkerSHA256, got %T", req.Settings)
		}
		w := worker.Worker{
			Path:   filepath.Join(workerView.Root().Name(), filepath.FromSlash(ls.WorkerFile)),
			SHA256: ls.WorkerSHA256,
			Phases: shaderPhases,
			Stops:  shaderStops,
		}
		if err := StageFromSystem(ctx, req.Report, rowView.Root().Name(), sysView.Root(), w, runWorker, req.StageDir); err != nil {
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
