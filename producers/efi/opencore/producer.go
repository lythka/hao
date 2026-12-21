package opencore

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/work"
)

// stageStagedFile writes data into req.StageDir/rel and returns a validated Artifact + Delta Entry.
func stageStagedFile(stageDir, rel string, data, stockBytes []byte, patchName, opLabel, reason string) (artifact.Artifact, delta.Entry, error) {
	if stageDir == "" {
		return artifact.Artifact{}, delta.Entry{}, fmt.Errorf("%s: private StageDir is required", patchName)
	}
	dst := filepath.Join(stageDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return artifact.Artifact{}, delta.Entry{}, err
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		return artifact.Artifact{}, delta.Entry{}, err
	}
	dig := artifact.DigestBytes(data)
	verb := delta.VerbAdded
	var stockSHA string
	var ops []string
	if len(stockBytes) > 0 {
		stockSHA = work.SHA256(stockBytes)
		if opLabel != "" {
			verb = delta.VerbModified
			ops = []string{opLabel}
		} else {
			verb = delta.VerbReplaced
		}
	}
	art := artifact.Artifact{
		Name:   rel,
		Kind:   artifact.ArtifactBlob,
		Scope:  artifact.ScopeFile,
		Digest: dig,
		Size:   int64(len(data)),
		Path:   rel,
	}
	entry := delta.Entry{
		Path:        rel,
		Verb:        verb,
		Kind:        delta.KindFile,
		Patch:       patchName,
		Status:      delta.StatusTested,
		Reason:      reason,
		StockSHA256: stockSHA,
		SHA256:      string(dig),
		Size:        int64(len(data)),
		Mode:        "0644",
		Ops:         ops,
	}
	return art, entry, nil
}

// Producers returns all stamped B2 Producers owned by producers/efi/opencore.
// stampFn injects HaoExec stamping without cross-family registry dispatch.
func Producers(stampFn func(kc, exe []byte, kext string) ([]byte, string, error)) []producer.Producer {
	return []producer.Producer{
		producer.NewFunc(producer.Spec{
			Name:         producer.OpOpenCoreEarlyKexts,
			Family:       "efi",
			Package:      "producers/efi/opencore",
			Pure:         true,
			Reads:        []string{"system", "esp", "recipe"},
			Writes:       []string{"esp"},
			PostRecipes:  []string{"opencore-mbp92", "opencore-mbp82"},
			StageRecipes: []string{"opencore-mbp92", "opencore-mbp82"},
			StageAssets: map[string][]producer.StageAsset{
				"opencore-mbp92": {
					{Src: "internal/install/efi/opencore/data/early-kexts.txt", Dst: "src/early-kexts.txt"},
				},
				"opencore-mbp82": {
					{Src: "internal/install/efi/opencore/data/early-kexts-mbp82.txt", Dst: "src/early-kexts.txt"},
				},
			},
		}, func(_ context.Context, req producer.Request) (producer.Result, error) {
			if req.StageDir == "" {
				return producer.Result{}, errors.New("efi.opencore.early_kexts: private StageDir is required")
			}
			sysView, espView, recView := req.Views["system"], req.Views["esp"], req.Views["recipe"]
			if sysView == nil || sysView.Root() == nil || espView == nil || espView.Root() == nil || recView == nil {
				return producer.Result{}, errors.New("efi.opencore.early_kexts: read-only system, esp, and recipe views are required")
			}
			roots, err := recView.ReadFile("src/early-kexts.txt")
			if err != nil {
				return producer.Result{}, err
			}
			origCfg, _ := espView.ReadFile(Config)
			stageRoot, err := os.OpenRoot(req.StageDir)
			if err != nil {
				return producer.Result{}, err
			}
			defer stageRoot.Close()
			patchName := "opencore-mbp92"
			gpuMode := ""
			if s, ok := req.Settings.(producer.OpenCoreEarlyKextsSettings); ok {
				if s.Recipe != "" {
					patchName = s.Recipe
				}
				gpuMode = s.GPUMode
			}
			kextDirs, err := earlyKextsTo(sysView.Root(), espView.Root(), stageRoot, roots)
			if err != nil {
				return producer.Result{}, err
			}
			if patchName == "opencore-mbp82" && gpuMode != "" {
				curCfg, rerr := stageRoot.ReadFile(Config)
				if rerr != nil {
					return producer.Result{}, rerr
				}
				updCfg, gerr := applyMBP82GPUMode(curCfg, gpuMode)
				if gerr != nil {
					return producer.Result{}, gerr
				}
				if werr := stageRoot.WriteFile(Config, updCfg, 0o644); werr != nil {
					return producer.Result{}, werr
				}
				if gpuMode == "igpu" {
					blockerRel := igpuDemuxBlockerDir + "/Contents/Info.plist"
					if merr := stageRoot.MkdirAll(path.Dir(blockerRel), 0o755); merr != nil {
						return producer.Result{}, merr
					}
					if berr := stageRoot.WriteFile(blockerRel, []byte(igpuDemuxBlockerPlistXML), 0o644); berr != nil {
						return producer.Result{}, berr
					}
					kextDirs = append(kextDirs, igpuDemuxBlockerDir)
				}
			}
			var arts []artifact.Artifact
			var entries []delta.Entry
			addStaged := func(rel string, stockBytes []byte, opLabel string) error {
				raw, rerr := stageRoot.ReadFile(rel)
				if rerr != nil {
					return rerr
				}
				dig := artifact.DigestBytes(raw)
				verb := delta.VerbAdded
				var stockSHA string
				var ops []string
				if len(stockBytes) > 0 {
					stockSHA = work.SHA256(stockBytes)
					if opLabel != "" {
						verb = delta.VerbModified
						ops = []string{opLabel}
					} else {
						verb = delta.VerbReplaced
					}
				}
				arts = append(arts, artifact.Artifact{
					Name: rel, Kind: artifact.ArtifactBlob, Scope: artifact.ScopeFile,
					Digest: dig, Size: int64(len(raw)), Path: rel,
				})
				entries = append(entries, delta.Entry{
					Path: rel, Verb: verb, Kind: delta.KindFile, Patch: patchName,
					Status: delta.StatusTested, Reason: "early Tahoe display/network kexts and OpenCore config",
					StockSHA256: stockSHA, SHA256: string(dig), Size: int64(len(raw)), Mode: "0644", Ops: ops,
				})
				return nil
			}
			for _, dir := range kextDirs {
				if err := fs.WalkDir(stageRoot.FS(), dir, func(p string, d fs.DirEntry, werr error) error {
					if werr != nil || d.IsDir() {
						return werr
					}
					existing, _ := espView.ReadFile(p)
					return addStaged(p, existing, "")
				}); err != nil {
					return producer.Result{}, err
				}
			}
			if err := addStaged(Config, origCfg, "opencore.early_kexts"); err != nil {
				return producer.Result{}, err
			}
			d := &delta.Delta{Schema: delta.SchemaVersion, Part: delta.PartEFI, Entries: entries}
			d.Canonicalize()
			return producer.Result{Artifacts: arts, Delta: d}, nil
		}),
		producer.NewFunc(producer.Spec{
			Name:         producer.OpOpenCoreGeneric,
			Family:       "efi",
			Package:      "producers/efi/opencore",
			Pure:         true,
			Reads:        []string{"esp", "recipe"},
			Writes:       []string{"esp"},
			PostRecipes:  []string{"opencore-generic"},
			StageRecipes: []string{"opencore-generic"},
		}, func(_ context.Context, req producer.Request) (producer.Result, error) {
			if req.StageDir == "" {
				return producer.Result{}, errors.New("efi.opencore.generic: private StageDir is required")
			}
			espView, recView := req.Views["esp"], req.Views["recipe"]
			if espView == nil || espView.Root() == nil || recView == nil || recView.Path() == "" {
				return producer.Result{}, errors.New("efi.opencore.generic: read-only esp and recipe views are required")
			}
			ref, err := os.OpenRoot(filepath.Join(recView.Path(), "inputs/qemu_reference_efi"))
			if err != nil {
				return producer.Result{}, err
			}
			defer ref.Close()
			origCfg, _ := espView.ReadFile(Config)
			stageRoot, err := os.OpenRoot(req.StageDir)
			if err != nil {
				return producer.Result{}, err
			}
			defer stageRoot.Close()
			line, err := genericTo(espView.Root(), stageRoot, ref, filepath.Join(recView.Path(), "inputs/oclp_source"))
			var lines []string
			if line != "" {
				lines = append(lines, line)
			}
			if err != nil {
				return producer.Result{Lines: lines}, err
			}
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
				verb := delta.VerbAdded
				var stockSHA string
				var ops []string
				if p == Config && len(origCfg) > 0 {
					verb = delta.VerbModified
					stockSHA = work.SHA256(origCfg)
					ops = []string{"opencore.generic"}
				} else if existing, eerr := espView.ReadFile(p); eerr == nil {
					verb = delta.VerbReplaced
					stockSHA = work.SHA256(existing)
				}
				arts = append(arts, artifact.Artifact{
					Name: p, Kind: artifact.ArtifactBlob, Scope: artifact.ScopeFile,
					Digest: dig, Size: int64(len(raw)), Path: p,
				})
				entries = append(entries, delta.Entry{
					Path: p, Verb: verb, Kind: delta.KindFile, Patch: "opencore-generic",
					Status: delta.StatusTested, Reason: "generic OpenCore kexts and config",
					StockSHA256: stockSHA, SHA256: string(dig), Size: int64(len(raw)), Mode: "0644", Ops: ops,
				})
				return nil
			})
			if err != nil {
				return producer.Result{Lines: lines}, err
			}
			d := &delta.Delta{Schema: delta.SchemaVersion, Part: delta.PartEFI, Entries: entries}
			d.Canonicalize()
			return producer.Result{Artifacts: arts, Delta: d, Lines: lines}, nil
		}),
		producer.NewFunc(producer.Spec{
			Name:        producer.OpOpenCoreMergeBack,
			Family:      "efi",
			Package:     "producers/efi/opencore",
			Pure:        true,
			Reads:       []string{"esp"},
			Writes:      []string{"esp"},
			PostRecipes: []string{"opencore-user"},
		}, func(_ context.Context, req producer.Request) (producer.Result, error) {
			espView := req.Views["esp"]
			if espView == nil {
				return producer.Result{}, errors.New("efi.opencore.merge_back: read-only esp view is required")
			}
			cfgBytes, err := espView.ReadFile(Config)
			if err != nil {
				return producer.Result{}, err
			}
			yoursBytes, err := espView.ReadFile(YoursConfig)
			if err != nil {
				return producer.Result{}, err
			}
			out, bootArgs, err := mergeUserConfig(cfgBytes, yoursBytes)
			if err != nil {
				return producer.Result{}, err
			}
			art, entry, err := stageStagedFile(req.StageDir, Config, out, cfgBytes, "opencore-user", "opencore.merge_back", "merged user OpenCore config")
			if err != nil {
				return producer.Result{}, err
			}
			d := &delta.Delta{Schema: delta.SchemaVersion, Part: delta.PartEFI, Entries: []delta.Entry{entry}}
			d.Canonicalize()
			return producer.Result{
				Artifacts: []artifact.Artifact{art},
				Delta:     d,
				Lines:     []string{fmt.Sprintf("opencore-user: boot-args %q", bootArgs)},
			}, nil
		}),
		producer.NewFunc(producer.Spec{
			Name:        producer.OpOpenCoreLiveText,
			Family:      "efi",
			Package:     "producers/efi/opencore",
			Pure:        true,
			Reads:       []string{"system", "esp"},
			Writes:      []string{"esp"},
			PostRecipes: []string{"golden-gate-live-text-service"},
		}, func(_ context.Context, req producer.Request) (producer.Result, error) {
			sysView, espView := req.Views["system"], req.Views["esp"]
			if sysView == nil || espView == nil {
				return producer.Result{}, errors.New("efi.opencore.livetext: read-only system and esp views are required")
			}
			if err := checkRuntime(sysView); err != nil {
				return producer.Result{}, err
			}
			cfgBytes, err := espView.ReadFile(Config)
			if err != nil {
				return producer.Result{}, err
			}
			edited, err := editLiveText(cfgBytes)
			if err != nil {
				return producer.Result{}, err
			}
			art, entry, err := stageStagedFile(req.StageDir, Config, edited, cfgBytes, "golden-gate-live-text-service", "opencore.livetext", "Live Text OpenCore config patch")
			if err != nil {
				return producer.Result{}, err
			}
			d := &delta.Delta{Schema: delta.SchemaVersion, Part: delta.PartEFI, Entries: []delta.Entry{entry}}
			d.Canonicalize()
			return producer.Result{
				Artifacts: []artifact.Artifact{art},
				Delta:     d,
			}, nil
		}),
		producer.NewFunc(producer.Spec{
			Name:         producer.OpOpenCoreBindRepairs,
			Family:       "efi",
			Package:      "producers/efi/opencore",
			Pure:         true,
			Reads:        []string{"system", "esp", "recipe"},
			Writes:       []string{"esp"},
			PostRecipes:  []string{"hao-opencore"},
			StageRecipes: []string{"hao-opencore"},
			BuildRecipes: []string{"hao-opencore"},
			ReadFromShare: map[string]string{
				"hao-opencore": "hao_runtime\n",
			},
			StageAssets: map[string][]producer.StageAsset{
				"hao-opencore": {
					{Src: "internal/install/efi/opencore/data/config-reasons.json", Dst: "src/config-reasons.json"},
					{Src: "internal/install/efi/opencore/data/kext-provenance.json", Dst: "src/kext-provenance.json"},
				},
			},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			if req.StageDir == "" {
				return producer.Result{}, errors.New("efi.opencore.bind_repairs: private StageDir is required")
			}
			sysView, espView, recView := req.Views["system"], req.Views["esp"], req.Views["recipe"]
			if sysView == nil || sysView.Root() == nil || espView == nil || espView.Root() == nil || recView == nil || recView.Root() == nil {
				return producer.Result{}, errors.New("efi.opencore.bind_repairs: read-only system, esp, and recipe views are required")
			}
			stageRoot, err := os.OpenRoot(req.StageDir)
			if err != nil {
				return producer.Result{}, err
			}
			defer stageRoot.Close()
			records, err := (Step{
				System:     sysView.Root(),
				ESP:        espView.Root(),
				SystemPath: sysView.Root().Name(),
				ESPPath:    espView.Root().Name(),
				RecipePath: recView.Root().Name(),
				Scratch:    filepath.Dir(req.StageDir),
				Say:        req.Say,
				Stamp:      stampFn,
			}).stageTo(ctx, stageRoot)
			if err != nil {
				return producer.Result{}, err
			}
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
				verb := delta.VerbAdded
				var stockSHA string
				var ops []string
				if orig, oerr := espView.ReadFile(p); oerr == nil {
					stockSHA = work.SHA256(orig)
					if p == Config {
						verb = delta.VerbModified
						ops = []string{"opencore.bind-repairs"}
					} else {
						verb = delta.VerbReplaced
					}
				}
				arts = append(arts, artifact.Artifact{
					Name: p, Kind: artifact.ArtifactBlob, Scope: artifact.ScopeFile,
					Digest: dig, Size: int64(len(raw)), Path: p,
				})
				entries = append(entries, delta.Entry{
					Path: p, Verb: verb, Kind: delta.KindFile,
					Patch: "hao-opencore", Status: delta.StatusTested,
					Reason:      "bound kernel repairs, IntelCommpage/HaoExec kexts, and OpenCore config",
					Ops:         ops,
					SHA256:      string(dig),
					Size:        int64(len(raw)),
					Mode:        "0644",
					StockSHA256: stockSHA,
				})
				return nil
			})
			if err != nil {
				return producer.Result{}, err
			}
			d := &delta.Delta{Schema: delta.SchemaVersion, Part: delta.PartEFI, Entries: entries}
			d.Canonicalize()
			return producer.Result{
				Artifacts: arts,
				Delta:     d,
				Output:    producer.OpenCoreBindRepairsResult{Records: records},
			}, nil
		}),
		producer.NewFunc(producer.Spec{
			Name:    producer.OpOpenCoreAudit,
			Family:  "efi",
			Package: "producers/efi/opencore",
			Pure:    true,
			Reads:   []string{"esp", "reasons"},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			espView, reasonsView := req.Views["esp"], req.Views["reasons"]
			if espView == nil || espView.Root() == nil || reasonsView == nil || reasonsView.Root() == nil {
				return producer.Result{}, errors.New("efi.opencore.audit: read-only esp and reasons views are required")
			}
			var targetData []byte
			if req.Settings != nil {
				as, ok := req.Settings.(producer.OpenCoreAuditSettings)
				if !ok {
					return producer.Result{}, fmt.Errorf("efi.opencore.audit: expected OpenCoreAuditSettings, got %T", req.Settings)
				}
				targetData = as.TargetData
			}
			return producer.Result{}, Audit(ctx, espView.Root(), reasonsView.Root(), targetData)
		}),
		producer.NewFunc(producer.Spec{
			Name:    producer.OpOpenCoreDropAppleDbl,
			Family:  "efi",
			Package: "producers/efi/opencore",
			Pure:    true,
			Reads:   []string{"esp"},
			Writes:  []string{"esp"},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			espView := req.Views["esp"]
			if espView == nil || espView.Root() == nil {
				return producer.Result{}, errors.New("efi.opencore.drop_appledouble: read-only esp view is required")
			}
			var entries []delta.Entry
			err := fs.WalkDir(espView.Root().FS(), ".", func(p string, d fs.DirEntry, werr error) error {
				if werr != nil {
					return werr
				}
				if cerr := context.Cause(ctx); cerr != nil {
					return cerr
				}
				if !d.IsDir() && strings.HasPrefix(path.Base(p), "._") {
					var stockSHA string
					if raw, rerr := espView.ReadFile(p); rerr == nil {
						stockSHA = work.SHA256(raw)
					}
					entries = append(entries, delta.Entry{
						Path:        p,
						Verb:        delta.VerbRemoved,
						Kind:        delta.KindFile,
						Patch:       "efi.opencore.drop_appledouble",
						Status:      delta.StatusTested,
						Reason:      "removed macOS FAT32 AppleDouble sidecar",
						StockSHA256: stockSHA,
					})
				}
				return nil
			})
			if err != nil {
				return producer.Result{}, err
			}
			d := &delta.Delta{Schema: delta.SchemaVersion, Part: delta.PartEFI, Entries: entries}
			d.Canonicalize()
			return producer.Result{Delta: d}, nil
		}),
	}
}
