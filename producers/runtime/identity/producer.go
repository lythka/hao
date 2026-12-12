package identity

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/core/producer"
)

// PlanCarrierForProducer adapts Carrier into core/producer.IdentityCarrierResult.
func PlanCarrierForProducer(cache, row *os.Root) (*producer.IdentityCarrierResult, error) {
	planned, err := Carrier(cache, row)
	if err != nil {
		return nil, err
	}
	files := make([]producer.CarrierFile, len(planned.Files))
	for i, f := range planned.Files {
		edits := make([]producer.CarrierEdit, len(f.Edits))
		for j, e := range f.Edits {
			edits[j] = producer.CarrierEdit{Offset: e.Offset, Before: e.Before, After: e.After, Reason: e.Reason}
		}
		files[i] = producer.CarrierFile{Name: f.Name, Edits: edits}
	}
	return &producer.IdentityCarrierResult{
		Files: files,
		Text:  planned.Text,
		Data:  planned.Data,
		Stubs: planned.Stubs,
		Hooks: planned.Hooks,
	}, nil
}

// Producers returns the pure stamped B2 Producer for native identities.
func Producers() []producer.Producer {
	return []producer.Producer{
		producer.NewFunc(producer.Spec{
			Name:        producer.OpNativeIdentities,
			Family:      "runtime",
			Package:     "producers/runtime/identity",
			Pure:        true,
			Reads:       []string{"system", "pristine", "native_donor"},
			Writes:      []string{"system"},
			HookRecipes: []string{"golden-gate-native-identities"},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			if req.StageDir == "" {
				return producer.Result{}, errors.New("identity.native: private StageDir is required")
			}
			sysView, pristView, donorView := req.Views["system"], req.Views["pristine"], req.Views["native_donor"]
			if sysView == nil || sysView.Root() == nil || pristView == nil || pristView.Root() == nil || donorView == nil || donorView.Root() == nil {
				return producer.Result{}, errors.New("identity.native: read-only system, pristine, and native_donor views are required")
			}
			stageRoot, err := os.OpenRoot(req.StageDir)
			if err != nil {
				return producer.Result{}, err
			}
			defer stageRoot.Close()
			listed, err := loadPrograms(programsText)
			if err != nil {
				return producer.Result{}, err
			}
			who := owner{os.Getuid(), os.Getgid()}
			got, recText, err := installTo(ctx, req.Report, sysView.Root(), stageRoot, []*os.Root{pristView.Root(), donorView.Root()}, []string{"pristine", "native_donor"}, who, listed)
			if err != nil {
				return producer.Result{}, err
			}
			if err = realFolders(stageRoot, path.Dir(Record), who); err != nil {
				return producer.Result{}, err
			}
			if err = writeNew(stageRoot, Record, recText, who); err != nil {
				return producer.Result{}, err
			}
			var lines []string
			lines = append(lines, fmt.Sprintf("native-identities: walk (%d entries, %d executables' headers read)", got.walk.entries, got.walk.executables))
			for _, r := range got.Rows {
				lines = append(lines, fmt.Sprintf("native identity: %s %s -> %s (%s unchanged)", r.Path, r.Observed, r.Reference, r.Same))
			}
			lines = append(lines, fmt.Sprintf("native-identities: %d rows, %d ad hoc programs without one", len(got.Rows), len(got.Skipped.Paths)))

			var arts []artifact.Artifact
			var entries []delta.Entry
			err = fs.WalkDir(stageRoot.FS(), ".", func(p string, d fs.DirEntry, werr error) error {
				if werr != nil || d.IsDir() {
					return werr
				}
				raw, rerr := stageRoot.ReadFile(p)
				if rerr != nil {
					return rerr
				}
				dig := artifact.DigestBytes(raw)
				arts = append(arts, artifact.Artifact{
					Name: p, Kind: artifact.ArtifactBlob, Scope: artifact.ScopeFile,
					Digest: dig, Size: int64(len(raw)), Path: p,
				})
				entries = append(entries, delta.Entry{
					Path: p, Verb: delta.VerbAdded, Kind: delta.KindFile,
					Patch: "golden-gate-native-identities", Status: delta.StatusTested,
					Reason: "Apple-signed original or native identities record",
					SHA256: string(dig), Size: int64(len(raw)), Mode: "0644",
				})
				return nil
			})
			if err != nil {
				return producer.Result{Lines: lines}, err
			}
			d := &delta.Delta{Schema: delta.SchemaVersion, Part: delta.PartSystem, Entries: entries}
			d.Canonicalize()
			return producer.Result{Artifacts: arts, Delta: d, Lines: lines}, nil
		}),
	}
}
