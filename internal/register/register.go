// Package register wires all in-process and helper producers into core's
// producer.Registry along with their build-time generated identity stamps.
// Only cmd/ entrypoints (and integration tests) import this package.
package register

//go:generate go run ../genstamp -out stamps_gen.go

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	cryptex "github.com/lythka/hao/producers/cryptex/seal"
	"github.com/lythka/hao/producers/cryptex/seal/cachefix"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/disk/dmg"
	"github.com/lythka/hao/producers/edit/codesig"
	"github.com/lythka/hao/producers/runtime/aot"
	"github.com/lythka/hao/producers/inputs/apple27"
	"github.com/lythka/hao/producers/inputs/compilerservice"
	"github.com/lythka/hao/producers/inputs/kcbuilder"
	"github.com/lythka/hao/producers/inputs/kdk"
	"github.com/lythka/hao/producers/inputs/livetext"
	"github.com/lythka/hao/producers/inputs/metal27"
	"github.com/lythka/hao/producers/inputs/oclp"
	"github.com/lythka/hao/producers/inputs/tahoe"
	"github.com/lythka/hao/producers/caches/icons"
	haoruntimepkg "github.com/lythka/hao/producers/runtime/archive"
	"github.com/lythka/hao/producers/caches/seeds"
	"github.com/lythka/hao/producers/runtime/controlcenter"
	"github.com/lythka/hao/producers/runtime/folders"
	"github.com/lythka/hao/producers/inputs/hardware"
	"github.com/lythka/hao/producers/runtime/identity"
	"github.com/lythka/hao/producers/kernel"
	hrt "github.com/lythka/hao/producers/runtime/step"
	"github.com/lythka/hao/producers/efi"
	"github.com/lythka/hao/producers/efi/opencore"
	"github.com/lythka/hao/producers/metal/metallib"
	"github.com/lythka/hao/producers/metal/quad"
	shaderrepair "github.com/lythka/hao/producers/metal/repair"
	shaderreq "github.com/lythka/hao/producers/metal/requests"
)

var once sync.Once

func init() {
	RegisterAll(producer.Default())
}

// RegisterAll registers all hao producers and loads their build-time identity stamps into reg.
// When called on producer.Default(), registration happens at most once.
func RegisterAll(reg *producer.Registry) {
	if reg == producer.Default() {
		once.Do(func() { registerInto(reg) })
		return
	}
	registerInto(reg)
}

func registerInto(reg *producer.Registry) {
	reg.SetStamps(producerStamps)

	// Stage-only metadata for recipes without an assemble-time Go hook.
	reg.RegisterStageMetadata(
		[]string{"dev-capture", "dev-diagnostics"},
		nil, nil, nil,
	)

	// 1. Kernel collection linker (darwin27-kernel)
	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:         producer.OpKernelLink,
		Family:       "kernel",
		Package:      "producers/kernel",
		Reads:        []string{"system", "hook"},
		Writes:       []string{"preboot"},
		HookRecipes:  []string{"darwin27-kernel"},
		StageRecipes: []string{"darwin27-kernel"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		hc, ok := req.Settings.(producer.HookContext)
		if !ok {
			return producer.Result{}, fmt.Errorf("kernel.link: expected HookContext, got %T", req.Settings)
		}
		h, err := os.OpenRoot(hc.Folder)
		if err != nil {
			return producer.Result{}, err
		}
		defer h.Close()
		err = kernel.Link(ctx, hc.SystemRoot, hc.PrebootRoot, h, hc.Group, hc.RunTool)
		return producer.Result{}, err
	}))

	// 2. Cryptex seal & shared-cache rebuild (golden-gate-userspace, golden-gate-shared-cache-install)
	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:         producer.OpCryptexSeal,
		Family:       "cryptex",
		Package:      "producers/cryptex/seal",
		Reads:        []string{"system", "preboot", "data", "recipe", "cache", "driverkit"},
		Writes:       []string{"preboot", "data"},
		HookRecipes:  []string{"golden-gate-userspace", "golden-gate-shared-cache-install"},
		StageRecipes: []string{"golden-gate-userspace", "golden-gate-shared-cache", "golden-gate-shared-cache-catalog", "golden-gate-shared-cache-install"},
		BuildRecipes: []string{"golden-gate-userspace", "golden-gate-shared-cache-install"},
		ReadFromShare: map[string]string{
			"golden-gate-userspace": "golden_gate_userspace\nhao_runtime\n",
		},
		StageAssets: map[string][]producer.StageAsset{
			"golden-gate-userspace": {
				{Src: "cryptex/seal/cachefix/data/compat-locators.json", Dst: "compat-locators.json"},
				{Src: "cryptex/seal/cachefix/data/model-gates.json", Dst: "model-gates.json"},
				{Src: "cryptex/seal/cachefix/data/prespecialization-26B131.json", Dst: "prespecialization-26B131.json"},
			},
		},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		hc, ok := req.Settings.(producer.HookContext)
		if !ok {
			return producer.Result{}, fmt.Errorf("cryptex.seal: expected HookContext, got %T", req.Settings)
		}
		step := &cryptex.Step{
			Tools:           cryptex.Tools{DMG: dmg.Engine{Run: hc.RunApple}, Apple: hc.RunApple, Say: req.Say},
			System:          hc.SystemPath,
			Preboot:         hc.PrebootPath,
			PrebootRoot:     hc.PrebootRoot,
			PrebootDevice:   hc.PrebootDevice,
			Data:            hc.DataPath,
			DataDevice:      hc.DataDevice,
			Group:           hc.Group,
			Recipe:          hc.UserspaceDir,
			Cache:           hc.CacheRecipeDir,
			Families:        hc.CacheFamilyDir,
			DriverKit:       hc.DriverKitDir,
			Target:          cachefix.Target{Model: hc.TargetModel, Data: hc.TargetData},
			SealedCacheDir:  hc.SealedCacheDir,
			KitInputsDigest: hc.KitInputsDigest,
			CheckPrivate:    hc.CheckPrivate,
		}
		if hc.Phase == "prepare" || hc.Recipe == "golden-gate-userspace" {
			if err := step.Prepare(ctx); err != nil || step.Cache != "" {
				return producer.Result{}, err
			}
			return producer.Result{}, step.Apply(ctx, req.Report)
		}
		return producer.Result{}, step.Apply(ctx, req.Report)
	}))

	// 3. Cryptex preflight
	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpCryptexPreflight,
		Family:  "cryptex",
		Package: "producers/cryptex/seal",
		Reads:   []string{"cache", "overlays"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		pr, ok := req.Settings.(producer.CryptexPreflightRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("cryptex.preflight: expected CryptexPreflightRequest, got %T", req.Settings)
		}
		return producer.Result{}, cryptex.PreflightKit(ctx, pr.CacheDir, pr.OverlayFiles, nil)
	}))

	// 4. Runtime stub embedding (hao-runtime, hao-runtime-fold, hao-runtime-fold-catalog)
	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:         producer.OpRuntimeEmbed,
		Family:       "runtime",
		Package:      "producers/runtime/step",
		Reads:        []string{"system", "payload"},
		Writes:       []string{"system"},
		HookRecipes:  []string{"hao-runtime", "hao-runtime-fold", "hao-runtime-fold-catalog"},
		StageRecipes: []string{"hao-runtime", "hao-runtime-fold", "hao-runtime-fold-catalog"},
		ReadFromShare: map[string]string{
			"hao-runtime": "hao_runtime\n",
		},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		hc, ok := req.Settings.(producer.HookContext)
		if !ok {
			return producer.Result{}, fmt.Errorf("runtime.embed: expected HookContext, got %T", req.Settings)
		}
		payload := filepath.Join(hc.Folder, "inputs", strings.ReplaceAll(hc.Recipe, "-", "_"))
		if err := hrt.InstallFiles(ctx, req.Report, hc.SystemPath, payload); err != nil {
			return producer.Result{}, err
		}
		done, err := hrt.Embed(ctx, req.Report, hc.SystemPath, payload)
		var lines []string
		if done.Line != "" {
			lines = append(lines, done.Line)
		}
		return producer.Result{Lines: lines}, err
	}))

	// 5. Control Center guards (golden-gate-control-center-guards)
	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:        producer.OpControlCenterGuards,
		Family:      "runtime",
		Package:     "producers/runtime/controlcenter",
		Reads:       []string{"system", "pristine"},
		Writes:      []string{"system"},
		HookRecipes: []string{"golden-gate-control-center-guards"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		hc, ok := req.Settings.(producer.HookContext)
		if !ok {
			return producer.Result{}, fmt.Errorf("controlcenter.guards: expected HookContext, got %T", req.Settings)
		}
		var lines []string
		err := hc.WithPristine(ctx, func(pristine *os.Root) error {
			done, err := controlcenter.Install(ctx, req.Report, hc.SystemRoot, pristine, "")
			if done != nil {
				lines = append(lines, done.Lines...)
			}
			return err
		})
		return producer.Result{Lines: lines}, err
	}))

	// 6. Native identities (golden-gate-native-identities)
	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:        producer.OpNativeIdentities,
		Family:      "runtime",
		Package:     "producers/runtime/identity",
		Reads:       []string{"system", "pristine", "native_donor"},
		Writes:      []string{"system"},
		HookRecipes: []string{"golden-gate-native-identities"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		hc, ok := req.Settings.(producer.HookContext)
		if !ok {
			return producer.Result{}, fmt.Errorf("identity.native: expected HookContext, got %T", req.Settings)
		}
		if hc.NativeDonorDir == "" {
			return producer.Result{}, errors.New("native-identities: the kit names no Tahoe native donors")
		}
		native, err := os.OpenRoot(filepath.Join(hc.NativeDonorDir, "payload/system"))
		if err != nil {
			return producer.Result{}, fmt.Errorf("native-identities: %w", err)
		}
		defer native.Close()
		var lines []string
		err = hc.WithPristine(ctx, func(pristine *os.Root) error {
			done, err := identity.Install(ctx, req.Report, hc.SystemRoot, "", pristine, native)
			if done != nil {
				lines = append(lines, done.Lines...)
			}
			return err
		})
		return producer.Result{Lines: lines}, err
	}))

	// 7. Data folder security (hao-command)
	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:        producer.OpFoldersSecure,
		Family:      "runtime",
		Package:     "producers/runtime/folders",
		Reads:       []string{"data"},
		Writes:      []string{"data"},
		PostRecipes: []string{"hao-command"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		hc, ok := req.Settings.(producer.HookContext)
		if !ok {
			return producer.Result{}, fmt.Errorf("folders.secure: expected HookContext, got %T", req.Settings)
		}
		return producer.Result{}, folders.Secure(ctx, req.Report, hc.DataRoot)
	}))

	// 8. OpenCore post-step producers
	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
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
		roots, err := os.ReadFile(filepath.Join(hc.Folder, "src/early-kexts.txt"))
		if err != nil {
			return producer.Result{}, err
		}
		if err := opencore.EarlyKexts(hc.SystemRoot, hc.ESPRoot, roots); err != nil {
			return producer.Result{}, err
		}
		if hc.LintConfig != nil {
			return producer.Result{}, hc.LintConfig(ctx)
		}
		return producer.Result{}, nil
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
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
		line, err := opencore.Generic(hc.ESPRoot, ref, filepath.Join(hc.Folder, "inputs/oclp_source"))
		var lines []string
		if line != "" {
			lines = append(lines, line)
		}
		if err != nil {
			return producer.Result{Lines: lines}, err
		}
		if hc.LintConfig != nil {
			err = hc.LintConfig(ctx)
		}
		return producer.Result{Lines: lines}, err
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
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
		line, err := opencore.MergeBack(hc.ESPRoot)
		var lines []string
		if line != "" {
			lines = append(lines, line)
		}
		if err != nil {
			return producer.Result{Lines: lines}, err
		}
		if hc.LintConfig != nil {
			err = hc.LintConfig(ctx)
		}
		return producer.Result{Lines: lines}, err
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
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
		if err := opencore.LiveText(hc.SystemRoot, hc.ESPRoot); err != nil {
			return producer.Result{}, err
		}
		if hc.LintConfig != nil {
			return producer.Result{}, hc.LintConfig(ctx)
		}
		return producer.Result{}, nil
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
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
		err := opencore.Step{
			System:     hc.SystemRoot,
			ESP:        hc.ESPRoot,
			SystemPath: hc.SystemPath,
			ESPPath:    hc.ESPPath,
			RecipePath: hc.Folder,
			Output:     hc.OutputDir,
			Target:     hc.TargetData,
			Run:        hc.RunArgv,
			Say:        req.Say,
		}.Apply(ctx)
		return producer.Result{}, err
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpOpenCoreAudit,
		Family:  "efi",
		Package: "producers/efi/opencore",
		Reads:   []string{"esp", "reasons"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		ar, ok := req.Settings.(producer.OpenCoreAuditRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("efi.opencore.audit: expected OpenCoreAuditRequest, got %T", req.Settings)
		}
		return producer.Result{}, opencore.Audit(ctx, ar.ESPRoot, ar.ReasonsRoot, ar.TargetData)
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpOpenCoreDropAppleDbl,
		Family:  "efi",
		Package: "producers/efi/opencore",
		Writes:  []string{"esp"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		ar, ok := req.Settings.(producer.OpenCoreAuditRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("efi.opencore.drop_appledouble: expected OpenCoreAuditRequest, got %T", req.Settings)
		}
		return producer.Result{}, opencore.DropAppleDouble(ctx, ar.ESPRoot)
	}))

	// 9. Hardware overlay & Intel KDK
	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpHardwareApply,
		Family:  "inputs",
		Package: "producers/inputs/hardware",
		Reads:   []string{"artifact", "system", "data"},
		Writes:  []string{"system", "data"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		hr, ok := req.Settings.(producer.HardwareApplyRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("hardware.apply: expected HardwareApplyRequest, got %T", req.Settings)
		}
		body, err := hardware.Apply(ctx, req.Report, hardware.Config{
			Artifact: hr.Artifact,
			System:   hr.System,
			Data:     hr.Data,
			Report:   hr.Report,
			UID:      hr.UID,
			GID:      hr.GID,
		})
		return producer.Result{Output: producer.HardwareApplyResult{Body: body}}, err
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpHardwareIntelKDK,
		Family:  "inputs",
		Package: "producers/inputs/hardware",
		Reads:   []string{"kdk"},
		Writes:  []string{"system"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		kr, ok := req.Settings.(producer.HardwareIntelKDKRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("hardware.intel_kdk: expected HardwareIntelKDKRequest, got %T", req.Settings)
		}
		k, err := hardware.IntelKDK(ctx, req.Report, kr.ExtensionsDir, kr.OutDir)
		return producer.Result{Output: producer.HardwareIntelKDKResult{Excluded: k.Excluded, Thinned: k.Thinned}}, err
	}))

	// 10. Tahoe donor install
	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpTahoeInstall,
		Family:  "inputs",
		Package: "producers/inputs/tahoe",
		Reads:   []string{"artifact"},
		Writes:  []string{"target"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		tr, ok := req.Settings.(producer.TahoeInstallRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("donor.tahoe.install: expected TahoeInstallRequest, got %T", req.Settings)
		}
		return producer.Result{}, tahoe.Install(ctx, req.Report, tr.ArtifactDir, tr.TargetRoot, tr.Role)
	}))

	// 11. AOT caches look & install
	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpAOTLook,
		Family:  "runtime",
		Package: "producers/runtime/aot",
		Reads:   []string{"system"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		lr, ok := req.Settings.(producer.AOTLookRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("aot.look: expected AOTLookRequest, got %T", req.Settings)
		}
		s, err := aot.Look(ctx, req.Report, lr.SystemRoot)
		if err != nil {
			return producer.Result{}, err
		}
		conv := func(in []aot.Program) []producer.AOTProgram {
			out := make([]producer.AOTProgram, len(in))
			for i, p := range in {
				out[i] = producer.AOTProgram{Path: p.Path, Why: p.Why, Raw: p}
			}
			return out
		}
		return producer.Result{
			Output: producer.AOTLookResult{
				Line:    s.Line(),
				Stale:   conv(s.Stale),
				Missing: conv(s.Missing),
			},
		}, nil
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpAOTInstall,
		Family:  "runtime",
		Package: "producers/runtime/aot",
		Reads:   []string{"scratch"},
		Writes:  []string{"system"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		ir, ok := req.Settings.(producer.AOTInstallRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("aot.install: expected AOTInstallRequest, got %T", req.Settings)
		}
		progs := make([]aot.Program, 0, len(ir.Programs))
		for _, p := range ir.Programs {
			if raw, ok := p.Raw.(aot.Program); ok {
				progs = append(progs, raw)
			} else {
				progs = append(progs, aot.Program{Path: p.Path, Why: p.Why})
			}
		}
		return producer.Result{}, aot.Install(ir.SystemRoot, ir.ScratchDir, progs)
	}))

	// 12. Local cache generators (icons, seeds, shader requests)
	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpCachesIcons,
		Family:  "caches",
		Package: "producers/caches/icons",
		Reads:   []string{"system", "requests"},
		Writes:  []string{"data"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		cr, ok := req.Settings.(producer.CacheGenRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("caches.icons: expected CacheGenRequest, got %T", req.Settings)
		}
		list, err := icons.LoadRequestList(cr.ListPath)
		if err != nil {
			return producer.Result{}, err
		}
		files, _, err := icons.Generate(ctx, list, cr.SystemRoot, cr.DataRoot)
		if err != nil {
			return producer.Result{}, err
		}
		out := make([]producer.CacheGenFile, len(files))
		for i, f := range files {
			out[i] = producer.CacheGenFile{RelPath: f.RelPath, SHA256: f.SHA256, Size: f.Size, Reason: f.Reason}
		}
		return producer.Result{Output: producer.CacheGenResult{Files: out}}, nil
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpCachesSeeds,
		Family:  "caches",
		Package: "producers/caches/seeds",
		Reads:   []string{"system", "requests"},
		Writes:  []string{"data"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		cr, ok := req.Settings.(producer.CacheGenRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("caches.seeds: expected CacheGenRequest, got %T", req.Settings)
		}
		list, err := seeds.LoadRequestList(cr.ListPath)
		if err != nil {
			return producer.Result{}, err
		}
		files, _, err := seeds.Generate(ctx, list, cr.SystemRoot, cr.DataRoot)
		if err != nil {
			return producer.Result{}, err
		}
		out := make([]producer.CacheGenFile, len(files))
		for i, f := range files {
			out[i] = producer.CacheGenFile{RelPath: f.RelPath, SHA256: f.SHA256, Size: f.Size, Reason: f.Reason}
		}
		return producer.Result{Output: producer.CacheGenResult{Files: out}}, nil
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpCachesShaderRequests,
		Family:  "metal",
		Package: "producers/metal/requests",
		Reads:   []string{"system", "requests"},
		Writes:  []string{"data"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		cr, ok := req.Settings.(producer.CacheGenRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("caches.shader_requests: expected CacheGenRequest, got %T", req.Settings)
		}
		list, err := shaderreq.LoadRequestList(cr.ListPath)
		if err != nil {
			return producer.Result{}, err
		}
		files, _, err := shaderreq.Generate(ctx, list, cr.SystemRoot, cr.DataRoot)
		if err != nil {
			return producer.Result{}, err
		}
		out := make([]producer.CacheGenFile, len(files))
		for i, f := range files {
			out[i] = producer.CacheGenFile{RelPath: f.RelPath, SHA256: f.SHA256, Size: f.Size, Reason: f.Reason}
		}
		return producer.Result{Output: producer.CacheGenResult{Files: out}}, nil
	}))

	// 13. Cross-family producer sub-operations
	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpIdentityCarrier,
		Family:  "runtime",
		Package: "producers/runtime/identity",
		Reads:   []string{"cache", "carrier_row"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		cr, ok := req.Settings.(producer.IdentityCarrierRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("identity.carrier: expected IdentityCarrierRequest, got %T", req.Settings)
		}
		planned, err := identity.Carrier(cr.Cache, cr.Row)
		if err != nil {
			return producer.Result{}, err
		}
		files := make([]producer.CarrierFile, len(planned.Files))
		for i, f := range planned.Files {
			edits := make([]producer.CarrierEdit, len(f.Edits))
			for j, e := range f.Edits {
				edits[j] = producer.CarrierEdit{Offset: e.Offset, Before: e.Before, After: e.After, Reason: e.Reason}
			}
			files[i] = producer.CarrierFile{Name: f.Name, Edits: edits}
		}
		return producer.Result{
			Output: &producer.IdentityCarrierResult{
				Files: files,
				Text:  planned.Text,
				Data:  planned.Data,
				Stubs: planned.Stubs,
				Hooks: planned.Hooks,
			},
		}, nil
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpRuntimeCryptexEmbed,
		Family:  "runtime",
		Package: "producers/runtime/step",
		Reads:   []string{"payload", "cryptex"},
		Writes:  []string{"cryptex"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		er, ok := req.Settings.(producer.RuntimeCryptexEmbedRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("runtime.cryptex_embed: expected RuntimeCryptexEmbedRequest, got %T", req.Settings)
		}
		l, err := hrt.ReadLaunchers(er.PayloadDir)
		if err != nil {
			return producer.Result{}, err
		}
		n, already, err := l.Embed(er.CryptexName, er.MountDir)
		return producer.Result{
			Output: producer.RuntimeCryptexEmbedResult{Embedded: n, Already: already},
		}, err
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpRuntimeStamp,
		Family:  "runtime",
		Package: "producers/runtime/step",
		Reads:   []string{"kc", "exe"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		sr, ok := req.Settings.(producer.RuntimeStampRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("runtime.stamp: expected RuntimeStampRequest, got %T", req.Settings)
		}
		stamped, line, err := hrt.StampBytes(sr.KC, sr.Exe, sr.Kext)
		return producer.Result{
			Output: producer.RuntimeStampResult{Stamped: stamped, Line: line},
		}, err
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpCodesigReserve,
		Family:  "edit",
		Package: "producers/edit/codesig",
		Reads:   []string{"macho"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		rr, ok := req.Settings.(producer.CodesigReserveRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("codesig.reserve: expected CodesigReserveRequest, got %T", req.Settings)
		}
		out, err := codesig.Reserve(rr.Bytes)
		return producer.Result{Output: producer.CodesigReserveResult{Bytes: out}}, err
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpApple27Mount,
		Family:  "inputs",
		Package: "producers/inputs/apple27",
		Reads:   []string{"image"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		mr, ok := req.Settings.(producer.MountRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("donor.apple27.mount: expected MountRequest, got %T", req.Settings)
		}
		return producer.Result{}, apple27.Mounted(ctx, req.Report, mr.WorkDir, mr.ImagePath, mr.Use, mr.Options...)
	}))

	// 14. Host-side donor / EFI / shader row builders
	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpDonorApple27,
		Family:  "inputs",
		Package: "producers/inputs/apple27",
		Rows:    []string{"golden_gate_userspace", "golden_gate_basesystem", "golden_gate_installer_art", "darwin27_kernel"},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		ar, ok := req.Settings.(producer.Apple27Request)
		if !ok {
			return producer.Result{}, fmt.Errorf("donor.apple27: expected Apple27Request, got %T", req.Settings)
		}
		m := apple27.New(apple27.Config{
			IPSW:    ar.IPSW,
			IPSWPin: ar.IPSWPin,
			Tool:    ar.Tool,
			ToolPin: ar.ToolPin,
			Work:    ar.Work,
			Commit:  ar.Commit,
		})
		defer m.Close()
		switch ar.Action {
		case "userspace":
			return producer.Result{}, m.Userspace(ctx, req.Report, ar.Out, ar.Pin)
		case "basesystem":
			return producer.Result{}, m.BaseSystem(ctx, req.Report, ar.Out, ar.Pin)
		case "installer_art":
			return producer.Result{}, m.InstallerArt(ctx, req.Report, ar.BasePath, ar.Out, ar.Pin)
		case "kernel":
			return producer.Result{}, m.Kernel(ctx, req.Report, ar.ImagePath, ar.Out, ar.Pin)
		default:
			return producer.Result{}, fmt.Errorf("donor.apple27: unknown action %q", ar.Action)
		}
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpDonorKDKExpand,
		Family:  "inputs",
		Package: "producers/inputs/kdk",
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		kr, ok := req.Settings.(producer.KDKExpandRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("donor.kdk.expand: expected KDKExpandRequest, got %T", req.Settings)
		}
		return producer.Result{}, kdk.Expand(ctx, req.Report, kdk.Config{
			Image: kr.Image,
			Pin:   kr.Pin,
			Work:  kr.Work,
			Out:   kr.Out,
		})
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpDonorKDKCheck,
		Family:  "inputs",
		Package: "producers/inputs/kdk",
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		kr, ok := req.Settings.(producer.KDKCheckRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("donor.kdk.check: expected KDKCheckRequest, got %T", req.Settings)
		}
		return producer.Result{}, kdk.CheckExpanded(ctx, kr.KDKDir, kr.DonorPath)
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpEFIMake,
		Family:  "efi",
		Package: "producers/efi",
		Rows:    []string{efi.Row},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		er, ok := req.Settings.(producer.EFIMakeRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("efi.make: expected EFIMakeRequest, got %T", req.Settings)
		}
		archives := make(map[string]efi.Archive, len(er.Archives))
		for k, v := range er.Archives {
			archives[k] = efi.Archive{Path: v.Path, Pin: v.Pin}
		}
		return producer.Result{}, efi.Make(ctx, req.Report, efi.Config{
			Record:    er.Record,
			RecordPin: er.RecordPin,
			Base:      er.Base,
			Name:      er.Name,
			Settings:  er.Settings,
			Archives:  archives,
			Work:      er.Work,
			Out:       er.Out,
		})
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpEFIQEMUReference,
		Family:  "efi",
		Package: "producers/efi",
		Rows:    []string{efi.QEMURow},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		qr, ok := req.Settings.(producer.EFIQEMURequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("efi.qemu_reference: expected EFIQEMURequest, got %T", req.Settings)
		}
		return producer.Result{}, efi.MakeQEMUReference(ctx, req.Report, efi.QEMUConfig{
			Out:        qr.Out,
			OpenCore:   qr.OpenCore,
			OCLPSource: qr.OCLPSource,
			HFSPlus:    qr.HFSPlus,
			VirtualSMC: qr.VirtualSMC,
			ConfigPath: qr.ConfigPath,
		})
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpRuntimeArchive,
		Family:  "runtime",
		Package: "producers/runtime/archive",
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		rr, ok := req.Settings.(producer.RuntimeArchiveRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("runtime.archive: expected RuntimeArchiveRequest, got %T", req.Settings)
		}
		made, err := haoruntimepkg.Make(ctx, req.Report, haoruntimepkg.Archive{
			Top:     rr.Top,
			Root:    rr.Root,
			X86:     rr.X86,
			Cryptex: rr.Cryptex,
		})
		return producer.Result{Output: producer.RuntimeArchiveResult{Log: made.Log}}, err
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpMetalShaderRepair,
		Family:  "metal",
		Package: "producers/metal/repair",
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		sr, ok := req.Settings.(producer.ShaderRepairWorkerRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("metal.shader_repair: expected ShaderRepairWorkerRequest, got %T", req.Settings)
		}
		w, err := shaderrepair.New(sr.Store)
		return producer.Result{Output: producer.ShaderRepairWorkerResult{Worker: w}}, err
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpMetalMetallib,
		Family:  "metal",
		Package: "producers/metal/metallib",
		Rows:    metallib.Rows,
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		rb, ok := req.Settings.(producer.RowBuildRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("metal.metallib: expected RowBuildRequest, got %T", req.Settings)
		}
		w := rb.Repair
		if w.Path == "" {
			var err error
			w, err = shaderrepair.New(rb.Store)
			if err != nil {
				return producer.Result{}, err
			}
		}
		return producer.Result{}, metallib.Make(ctx, req.Report, metallib.Config{
			Top:    rb.Top,
			Store:  rb.Store,
			Repair: w,
			Rows:   rb.Rows,
			Image:  rb.ImagePath,
			Work:   rb.WorkDir,
			Commit: rb.Commit,
		})
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpMetalQuad,
		Family:  "metal",
		Package: "producers/metal/quad",
		Rows:    []string{quad.Row},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		rb, ok := req.Settings.(producer.RowBuildRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("metal.quad: expected RowBuildRequest, got %T", req.Settings)
		}
		return producer.Result{}, quad.Make(ctx, req.Report, quad.Config{
			Store: rb.Store,
			OCLP:  rb.OCLPPath,
			Work:  rb.WorkDir,
		})
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpDonorOCLP,
		Family:  "inputs",
		Package: "producers/inputs/oclp",
		Rows:    []string{oclp.Row},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		rb, ok := req.Settings.(producer.RowBuildRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("donor.oclp: expected RowBuildRequest, got %T", req.Settings)
		}
		c := oclp.Config{Top: rb.Top, Store: rb.Store, Work: rb.WorkDir, Commit: rb.Commit}
		if rb.Extra != nil {
			c.Image, _ = rb.Extra["image"].(string)
			c.ImagePin, _ = rb.Extra["image_pin"].(apple27.Pin)
			c.Source, _ = rb.Extra["source"].(string)
			c.SourcePin, _ = rb.Extra["source_pin"].(apple27.Pin)
		}
		return producer.Result{}, oclp.Make(ctx, req.Report, c)
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpDonorTahoe,
		Family:  "inputs",
		Package: "producers/inputs/tahoe",
		Rows:    tahoe.Rows,
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		rb, ok := req.Settings.(producer.RowBuildRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("donor.tahoe: expected RowBuildRequest, got %T", req.Settings)
		}
		c := tahoe.Config{Top: rb.Top, Store: rb.Store, Images: rb.ImagePath, Work: rb.WorkDir, Commit: rb.Commit}
		if rb.Extra != nil {
			c.Package, _ = rb.Extra["package"].(string)
			c.PackagePin, _ = rb.Extra["package_pin"].(apple27.Pin)
			c.Image, _ = rb.Extra["image"].(string)
			c.ImagePin, _ = rb.Extra["image_pin"].(apple27.Pin)
			c.Taken, _ = rb.Extra["taken"].(func() error)
			c.KDK, _ = rb.Extra["kdk"].(string)
			c.Tool, _ = rb.Extra["tool"].(string)
			c.ToolPin, _ = rb.Extra["tool_pin"].(apple27.Pin)
		}
		return producer.Result{}, tahoe.Make(ctx, req.Report, c)
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpDonorKCBuilder,
		Family:  "inputs",
		Package: "producers/inputs/kcbuilder",
		Rows:    []string{kcbuilder.Row},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		rb, ok := req.Settings.(producer.RowBuildRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("donor.kcbuilder: expected RowBuildRequest, got %T", req.Settings)
		}
		c := kcbuilder.Config{Top: rb.Top, Store: rb.Store, Work: rb.WorkDir, Commit: rb.Commit}
		if rb.Extra != nil {
			c.Cache, _ = rb.Extra["cache"].(string)
			c.CachePin, _ = rb.Extra["cache_pin"].(apple27.Pin)
		}
		return producer.Result{}, kcbuilder.Make(ctx, req.Report, c)
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpDonorLiveText,
		Family:  "inputs",
		Package: "producers/inputs/livetext",
		Rows:    []string{livetext.Row},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		rb, ok := req.Settings.(producer.RowBuildRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("donor.livetext: expected RowBuildRequest, got %T", req.Settings)
		}
		w := rb.Repair
		if w.Path == "" && rb.Store != nil {
			var err error
			w, err = shaderrepair.New(rb.Store)
			if err != nil {
				return producer.Result{}, err
			}
		}
		return producer.Result{}, livetext.Make(ctx, req.Report, livetext.Config{
			Store:  rb.Store,
			System: rb.ImagePath,
			Repair: w,
			Work:   rb.WorkDir,
		})
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpDonorCompilerService,
		Family:  "inputs",
		Package: "producers/inputs/compilerservice",
		Rows:    []string{compilerservice.Row},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		rb, ok := req.Settings.(producer.RowBuildRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("donor.compilerservice: expected RowBuildRequest, got %T", req.Settings)
		}
		return producer.Result{}, compilerservice.Make(ctx, req.Report, compilerservice.Config{
			Store: rb.Store,
			OCLP:  rb.OCLPPath,
			Work:  rb.WorkDir,
		})
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:    producer.OpDonorMetal27,
		Family:  "inputs",
		Package: "producers/inputs/metal27",
		Rows:    []string{metal27.Row},
	}, func(ctx context.Context, req producer.Request) (producer.Result, error) {
		rb, ok := req.Settings.(producer.RowBuildRequest)
		if !ok {
			return producer.Result{}, fmt.Errorf("donor.metal27: expected RowBuildRequest, got %T", req.Settings)
		}
		return producer.Result{}, metal27.Make(ctx, req.Report, metal27.Config{
			Top:     rb.Top,
			Store:   rb.Store,
			Rosetta: rb.ImagePath,
			Work:    rb.WorkDir,
		})
	}))

	// 15. External worker helpers (KindHelper, Standard C):
	// Only non-Go (C++/LLVM) or cross-architecture (Rosetta x86_64) operations run as separate helpers;
	// pure Go producers (including OpCryptexSeal and OpRuntimeEmbed) stay in process.
	reg.RegisterOrReplace(producer.NewHelper(producer.Spec{
		Name:   producer.OpHelperCacheRebuild,
		Family: "cryptex",
		Reads:  []string{"system", "os", "app", "data"},
		Writes: []string{"cache-family"},
	}))

	reg.RegisterOrReplace(producer.NewHelper(producer.Spec{
		Name:   producer.OpHelperShaderRepair,
		Family: "metal",
		Reads:  []string{"metallib"},
		Writes: []string{"metallib"},
	}))

	reg.RegisterOrReplace(producer.NewHelper(producer.Spec{
		Name:   producer.OpHelperAOT,
		Family: "runtime",
		Reads:  []string{"system", "aot-tool"},
		Writes: []string{"aot-cache"},
	}))
}
