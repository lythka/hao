package runtime

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/core/producer"
)

// Producer returns the pure stamped B2 Producer for runtime archive completion.
func Producer() producer.Producer {
	return producer.NewFunc(producer.Spec{
		Name:    producer.OpRuntimeArchive,
		Family:  "runtime",
		Package: "producers/runtime/archive",
		Pure:    true,
		Reads:   []string{"archive", "system", "x86", "cryptex_os", "cryptex_app"},
		Writes:  []string{"archive"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		if req.StageDir == "" {
			return producer.Result{}, errors.New("runtime.archive: private StageDir is required")
		}
		archView := req.Views["archive"]
		sysView := req.Views["system"]
		x86View := req.Views["x86"]
		if archView == nil || archView.Root() == nil || sysView == nil || sysView.Root() == nil || x86View == nil || x86View.Root() == nil {
			return producer.Result{}, errors.New("runtime.archive: read-only archive, system, and x86 views are required")
		}
		var cryptex map[string]string
		if osView := req.Views["cryptex_os"]; osView != nil && osView.Root() != nil {
			if cryptex == nil {
				cryptex = map[string]string{}
			}
			cryptex["OS"] = osView.Root().Name()
		}
		if appView := req.Views["cryptex_app"]; appView != nil && appView.Root() != nil {
			if cryptex == nil {
				cryptex = map[string]string{}
			}
			cryptex["App"] = appView.Root().Name()
		}
		made, err := stageTo(ctx, req.Report, Archive{
			Top:     archView.Root().Name(),
			Root:    sysView.Root().Name(),
			X86:     x86View.Root().Name(),
			Cryptex: cryptex,
		}, req.StageDir)
		if err != nil {
			return producer.Result{Lines: made.Log}, err
		}
		var arts []artifact.Artifact
		var entries []delta.Entry
		err = filepath.WalkDir(req.StageDir, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil || d.IsDir() {
				return werr
			}
			raw, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			st, err := d.Info()
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(req.StageDir, p)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			dig := artifact.DigestBytes(raw)
			arts = append(arts, artifact.Artifact{
				Name: rel, Kind: artifact.ArtifactBlob, Scope: artifact.ScopeFile,
				Digest: dig, Size: int64(len(raw)), Path: rel,
			})
			entries = append(entries, delta.Entry{
				Path: rel, Verb: delta.VerbAdded, Kind: delta.KindFile,
				Patch: "hao-runtime-archive", Status: delta.StatusTested,
				Reason: "completed runtime launcher stub or patched dyld",
				SHA256: string(dig), Size: int64(len(raw)), Mode: fmt.Sprintf("%04o", st.Mode().Perm()),
			})
			return nil
		})
		if err != nil {
			return producer.Result{Lines: made.Log}, err
		}
		d := &delta.Delta{Schema: delta.SchemaVersion, Part: delta.PartSystem, Entries: entries}
		d.Canonicalize()
		return producer.Result{Artifacts: arts, Delta: d, Lines: made.Log}, nil
	})
}
