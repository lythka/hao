package opencore

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/core/producer"
)

func collectESPFiles(esp *os.Root, dirs []string, files []string, removed []string, reason string) *delta.Delta {
	var entries []delta.Entry
	seen := map[string]bool{}
	add := func(p string, verb delta.Verb) {
		p = path.Clean(p)
		if p == "" || p == "." || seen[p] {
			return
		}
		seen[p] = true
		entries = append(entries, delta.Entry{Path: p, Verb: verb, Reason: reason})
	}
	for _, dir := range dirs {
		if esp == nil {
			continue
		}
		_ = fs.WalkDir(esp.FS(), dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			add(p, "")
			return nil
		})
	}
	for _, f := range files {
		add(f, "")
	}
	for _, r := range removed {
		add(r, delta.VerbRemoved)
	}
	return &delta.Delta{Part: delta.PartEFI, Entries: entries}
}

// Producers returns all stamped B2 Producers owned by producers/efi/opencore.
// stampFn injects HaoExec stamping without cross-family registry dispatch.
func Producers(stampFn func(kc, exe []byte, kext string) ([]byte, string, error)) []producer.Producer {
	return []producer.Producer{
		producer.NewFunc(producer.Spec{
			Name:         producer.OpOpenCoreEarlyKexts,
			Family:       "efi",
			Package:      "producers/efi/opencore",
			Reads:        []string{"system", "esp", "recipe"},
			Writes:       []string{"esp"},
			PostRecipes:  []string{"opencore-mbp92"},
			StageRecipes: []string{"opencore-mbp92"},
			StageAssets: map[string][]producer.StageAsset{
				"opencore-mbp92": {
					{Src: "internal/install/efi/opencore/data/early-kexts.txt", Dst: "src/early-kexts.txt"},
				},
			},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			hc, ok := req.Settings.(producer.HookContext)
			if !ok {
				return producer.Result{}, fmt.Errorf("efi.opencore.early_kexts: expected HookContext, got %T", req.Settings)
			}
			var roots []byte
			var err error
			if v := req.Views["recipe"]; v != nil {
				roots, err = v.ReadFile("src/early-kexts.txt")
			} else {
				roots, err = os.ReadFile(filepath.Join(hc.Folder, "src/early-kexts.txt"))
			}
			if err != nil {
				return producer.Result{}, err
			}
			kextDirs, err := earlyKexts(hc.SystemRoot, hc.ESPRoot, roots)
			if err != nil {
				return producer.Result{}, err
			}
			if hc.LintConfig != nil {
				if err := hc.LintConfig(ctx); err != nil {
					return producer.Result{}, err
				}
			}
			removed, err := dropAppleDouble(ctx, hc.ESPRoot)
			if err != nil {
				return producer.Result{}, err
			}
			return producer.Result{
				Delta: collectESPFiles(hc.ESPRoot, kextDirs, []string{Config}, removed, "early Tahoe display/network kexts and OpenCore config"),
			}, nil
		}),
		producer.NewFunc(producer.Spec{
			Name:         producer.OpOpenCoreGeneric,
			Family:       "efi",
			Package:      "producers/efi/opencore",
			Reads:        []string{"esp", "recipe"},
			Writes:       []string{"esp"},
			PostRecipes:  []string{"opencore-generic"},
			StageRecipes: []string{"opencore-generic"},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			hc, ok := req.Settings.(producer.HookContext)
			if !ok {
				return producer.Result{}, fmt.Errorf("efi.opencore.generic: expected HookContext, got %T", req.Settings)
			}
			ref, err := os.OpenRoot(filepath.Join(hc.Folder, "inputs/qemu_reference_efi"))
			if err != nil {
				return producer.Result{}, err
			}
			defer ref.Close()
			line, err := Generic(hc.ESPRoot, ref, filepath.Join(hc.Folder, "inputs/oclp_source"))
			var lines []string
			if line != "" {
				lines = append(lines, line)
			}
			if err != nil {
				return producer.Result{Lines: lines}, err
			}
			if hc.LintConfig != nil {
				if err = hc.LintConfig(ctx); err != nil {
					return producer.Result{Lines: lines}, err
				}
			}
			removed, err := dropAppleDouble(ctx, hc.ESPRoot)
			if err != nil {
				return producer.Result{Lines: lines}, err
			}
			return producer.Result{
				Lines: lines,
				Delta: collectESPFiles(hc.ESPRoot, []string{path.Join(kextDir, smcKext), path.Join(kextDir, "CryptexFixup.kext")}, []string{Config}, removed, "generic OpenCore kexts and config"),
			}, nil
		}),
		producer.NewFunc(producer.Spec{
			Name:        producer.OpOpenCoreMergeBack,
			Family:      "efi",
			Package:     "producers/efi/opencore",
			Reads:       []string{"esp"},
			Writes:      []string{"esp"},
			PostRecipes: []string{"opencore-user"},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			hc, ok := req.Settings.(producer.HookContext)
			if !ok {
				return producer.Result{}, fmt.Errorf("efi.opencore.merge_back: expected HookContext, got %T", req.Settings)
			}
			line, err := MergeBack(hc.ESPRoot)
			var lines []string
			if line != "" {
				lines = append(lines, line)
			}
			if err != nil {
				return producer.Result{Lines: lines}, err
			}
			if hc.LintConfig != nil {
				if err = hc.LintConfig(ctx); err != nil {
					return producer.Result{Lines: lines}, err
				}
			}
			removed, err := dropAppleDouble(ctx, hc.ESPRoot)
			if err != nil {
				return producer.Result{Lines: lines}, err
			}
			return producer.Result{
				Lines: lines,
				Delta: collectESPFiles(hc.ESPRoot, nil, []string{Config}, removed, "merged user OpenCore config"),
			}, nil
		}),
		producer.NewFunc(producer.Spec{
			Name:        producer.OpOpenCoreLiveText,
			Family:      "efi",
			Package:     "producers/efi/opencore",
			Reads:       []string{"system", "esp"},
			Writes:      []string{"esp"},
			PostRecipes: []string{"golden-gate-live-text-service"},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			hc, ok := req.Settings.(producer.HookContext)
			if !ok {
				return producer.Result{}, fmt.Errorf("efi.opencore.livetext: expected HookContext, got %T", req.Settings)
			}
			if err := LiveText(hc.SystemRoot, hc.ESPRoot); err != nil {
				return producer.Result{}, err
			}
			if hc.LintConfig != nil {
				if err := hc.LintConfig(ctx); err != nil {
					return producer.Result{}, err
				}
			}
			removed, err := dropAppleDouble(ctx, hc.ESPRoot)
			if err != nil {
				return producer.Result{}, err
			}
			return producer.Result{
				Delta: collectESPFiles(hc.ESPRoot, nil, []string{Config}, removed, "Live Text OpenCore config patch"),
			}, nil
		}),
		producer.NewFunc(producer.Spec{
			Name:         producer.OpOpenCoreBindRepairs,
			Family:       "efi",
			Package:      "producers/efi/opencore",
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
			hc, ok := req.Settings.(producer.HookContext)
			if !ok {
				return producer.Result{}, fmt.Errorf("efi.opencore.bind_repairs: expected HookContext, got %T", req.Settings)
			}
			var beforeAppleDouble []string
			if hc.ESPRoot != nil {
				_ = fs.WalkDir(hc.ESPRoot.FS(), ".", func(p string, d fs.DirEntry, err error) error {
					if err == nil && !d.IsDir() && strings.HasPrefix(path.Base(p), "._") {
						beforeAppleDouble = append(beforeAppleDouble, p)
					}
					return nil
				})
			}
			if err := (Step{
				System:     hc.SystemRoot,
				ESP:        hc.ESPRoot,
				SystemPath: hc.SystemPath,
				ESPPath:    hc.ESPPath,
				RecipePath: hc.Folder,
				Output:     hc.OutputDir,
				Target:     hc.TargetData,
				Run:        hc.RunArgv,
				Say:        req.Say,
				Stamp:      stampFn,
			}).Apply(ctx); err != nil {
				return producer.Result{}, err
			}
			var removed []string
			if hc.ESPRoot != nil {
				for _, p := range beforeAppleDouble {
					if _, err := hc.ESPRoot.Lstat(p); os.IsNotExist(err) {
						removed = append(removed, p)
					}
				}
			}
			return producer.Result{
				Delta: collectESPFiles(hc.ESPRoot, []string{commpageKext, haoExec}, []string{Config}, removed, "bound kernel repairs, IntelCommpage/HaoExec kexts, and OpenCore config"),
			}, nil
		}),
		producer.NewFunc(producer.Spec{
			Name:    producer.OpOpenCoreAudit,
			Family:  "efi",
			Package: "producers/efi/opencore",
			Reads:   []string{"esp", "reasons"},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			ar, ok := req.Settings.(producer.OpenCoreAuditRequest)
			if !ok {
				return producer.Result{}, fmt.Errorf("efi.opencore.audit: expected OpenCoreAuditRequest, got %T", req.Settings)
			}
			return producer.Result{}, Audit(ctx, ar.ESPRoot, ar.ReasonsRoot, ar.TargetData)
		}),
		producer.NewFunc(producer.Spec{
			Name:    producer.OpOpenCoreDropAppleDbl,
			Family:  "efi",
			Package: "producers/efi/opencore",
			Writes:  []string{"esp"},
		}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
			ar, ok := req.Settings.(producer.OpenCoreAuditRequest)
			if !ok {
				return producer.Result{}, fmt.Errorf("efi.opencore.drop_appledouble: expected OpenCoreAuditRequest, got %T", req.Settings)
			}
			removed, err := dropAppleDouble(ctx, ar.ESPRoot)
			if err != nil {
				return producer.Result{}, err
			}
			return producer.Result{
				Delta: collectESPFiles(nil, nil, nil, removed, "removed macOS FAT32 AppleDouble sidecar"),
			}, nil
		}),
	}
}
