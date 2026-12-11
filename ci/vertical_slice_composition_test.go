package ci_test

import (
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/delta"
	coreplist "github.com/lythka/hao/core/plist"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/worker/workertest"
	_ "github.com/lythka/hao/internal/register"
	"github.com/lythka/hao/plan/pipeline"
	"github.com/lythka/hao/producers/runtime/aot"
)

func seedPristineIPSW(t *testing.T, sysDir, dataDir string) {
	t.Helper()
	// Plain arm64 SystemVersion + one plist + minimal Finder icon & Metal lib
	writeSystemVersion(t, sysDir, "26B131", "27.0", "macOS")

	d := &coreplist.PlistDict{Keys: []string{"EnableFeature"}, Values: []any{false}}
	rawPlist, err := coreplist.WritePlist(d, false)
	if err != nil {
		t.Fatal(err)
	}
	for rel, data := range map[string][]byte{
		"System/Library/CoreServices/Feature.plist":                                         rawPlist,
		"System/Library/CoreServices/Finder.app/Contents/Resources/Finder.icns":             []byte("stock-finder-icns"),
		"System/Library/Frameworks/QuartzCore.framework/Versions/A/Resources/default.metallib": []byte("stock-qc-metallib"),
		"System/Library/Fonts/SFNS.ttf":                                                     []byte("stock-sfns-ttf"),
	} {
		p := filepath.Join(sysDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "Library"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func syntheticX86Kernel() []byte {
	b := make([]byte, 64)
	binary.LittleEndian.PutUint32(b[0:4], 0xfeedfacf) // MH_MAGIC_64
	binary.LittleEndian.PutUint32(b[4:8], 0x01000007) // CPU_TYPE_X86_64
	copy(b[16:], "synthetic-x86-kernel")
	return b
}

// TestOneProductionPathAllFiveCompositionsAndVerticalSlice proves Item 4 + Vertical Slice:
//
// ALL FIVE compositions execute through the EXACT SAME planner (plan/pipeline.Plan),
// content-addressed executor (plan/pipeline.Execute), pure registered producers
// (edit.file, kernel.stage, caches.{icons,seeds,shaders}.pure, helper.aot), and
// disk/apply delta applier + independent pristine verifier:
//   1. stock IPSW (0 edits, 0 Intel/EFI/donors)
//   2. stock + one edit (plist.set via edit.file)
//   3. stock + x86 kernel (kernel.stage)
//   4. mbp92 (full composed feature set including optional caches + AOT helper)
//   5. mbp92 without optional caches (same profile minus optional cache capabilities;
//      reuses cached System/kernel/edit results with 100% cache hit!)
func TestOneProductionPathAllFiveCompositionsAndVerticalSlice(t *testing.T) {
	ctx := context.Background()
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}

	// Shared executor content-addressed cache across all 5 compositions!
	cache, err := pipeline.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// Read-only static views (kernel blob + real release/cache-requests).
	kernelView := artifact.NewMapView("kernel", map[string]artifact.MapFile{
		"kernel": {Data: syntheticX86Kernel(), Mode: 0o644, ModTime: baselineTime},
	})
	reqView, err := artifact.OpenDirView("requests", filepath.Join(root, "release", "cache-requests"))
	if err != nil {
		t.Fatal(err)
	}
	defer reqView.Close()

	// Compile real C11 aot-worker helper so the vertical slice includes BOTH
	// native in-process producers AND a real external worker helper!
	helperTmp := t.TempDir()
	aotBin := compileWorkerC(t, filepath.Join(root, "producers/helpers/aot-worker/main.c"), filepath.Join(helperTmp, "aot-worker"))
	aotSHA := workertest.SHA256(aotBin)
	fakeTool := compileFakeAOTTool(t, helperTmp)
	libDir := filepath.Join(helperTmp, "lib")
	if err := os.MkdirAll(libDir, 0o755); err != nil {
		t.Fatal(err)
	}
	guestProg := filepath.Join(helperTmp, "guest-app")
	if err := os.WriteFile(guestProg, []byte("arm64-guest"), 0o755); err != nil {
		t.Fatal(err)
	}
	aotWorker := aot.Helper(aotBin, aotSHA)
	aotWorker.Grace = 2 * time.Second

	// Reusable declarative step definitions (zero engine code changes to compose!).
	stepOneEdit := pipeline.StepSpec{
		ID:        "edit-feature-flag",
		Operation: producer.OpPureEditFile,
		Part:      delta.PartSystem,
		State:     "system-edit",
		Provides:  []string{"edit.feature"},
		Reads:     []string{"system"},
		Writes:    []string{"System/Library/CoreServices/Feature.plist"},
		Effects:   []string{"delta:system"},
		Settings: producer.PureEditSettings{
			Part:       delta.PartSystem,
			Path:       "System/Library/CoreServices/Feature.plist",
			Patch:      "feature-enable",
			Op:         "plist.set",
			PlistKey:   []string{"EnableFeature"},
			PlistValue: true,
			Reason:     "enable feature flag",
		},
	}
	stepX86Kernel := pipeline.StepSpec{
		ID:        "stage-x86-kernel",
		Operation: producer.OpPureKernelStage,
		Part:      delta.PartSystem,
		State:     "system-edit",
		Provides:  []string{"kernel.x86_64"},
		Inputs:    []string{"kernel"},
		Reads:     []string{"system", "kernel"},
		Writes:    []string{"System/Library/Kernels/kernel"},
		Effects:   []string{"delta:system"},
		Settings: producer.PureKernelStageSettings{
			SourcePath: "kernel",
			DestPath:   "System/Library/Kernels/kernel",
			Patch:      "darwin27-kernel",
		},
	}
	stepEFIConfig := pipeline.StepSpec{
		ID:        "stage-efi-marker",
		Operation: producer.OpPureEditFile,
		Part:      delta.PartEFI,
		State:     "efi-finalize",
		Provides:  []string{"efi.opencore"},
		Requires:  []string{"kernel.x86_64"},
		Writes:    []string{"EFI/OC/config.plist"},
		Effects:   []string{"delta:efi"},
		Settings: producer.PureEditSettings{
			Part:       delta.PartEFI,
			Path:       "EFI/OC/config.plist",
			Patch:      "hao-opencore",
			Op:         "write",
			NewBytes:   []byte("<plist version=\"1.0\"><dict/></plist>\n"),
			OriginKind: "opencore",
			OriginName: "hao-opencore",
		},
	}
	stepAOTHelper := pipeline.StepSpec{
		ID:        "generate-aot-helper",
		Operation: producer.OpHelperAOT,
		State:     "preboot-edit",
		Provides:  []string{"runtime.aot"},
		Requires:  []string{"kernel.x86_64"},
		Effects:   []string{"artifact:aot"},
		Helper:    &aotWorker,
		Settings: aot.HelperRequest{
			Tool:     fakeTool,
			LibDir:   libDir,
			CPU:      "baseline",
			Programs: []string{guestProg},
			UUIDs:    []string{"guest-app"},
			Threads:  1,
		},
	}
	optionalCacheSteps := []pipeline.StepSpec{
		{
			ID:        "cache-icons",
			Operation: producer.OpPureCachesIcons,
			Part:      delta.PartData,
			State:     "data-cache",
			Provides:  []string{"optional.caches.icons"},
			Inputs:    []string{"requests"},
			Reads:     []string{"system", "requests"},
			Writes:    []string{"Library/Caches/com.apple.iconservices.store/manifest.json"},
			Effects:   []string{"delta:data"},
			Settings:  producer.PureCacheSettings{ListRelPath: "icons.json", Patch: "gen-icons"},
		},
		{
			ID:        "cache-seeds",
			Operation: producer.OpPureCachesSeeds,
			Part:      delta.PartData,
			State:     "data-cache",
			Provides:  []string{"optional.caches.seeds"},
			Inputs:    []string{"requests"},
			Reads:     []string{"system", "requests"},
			Writes:    []string{"Library/Caches/hao/seeds-manifest.json"},
			Effects:   []string{"delta:data"},
			Settings:  producer.PureCacheSettings{ListRelPath: "seeds.json", Patch: "gen-seeds"},
		},
		{
			ID:        "cache-shaders",
			Operation: producer.OpPureCachesShaders,
			Part:      delta.PartData,
			State:     "data-cache",
			Provides:  []string{"optional.caches.shaders"},
			Inputs:    []string{"requests"},
			Reads:     []string{"system", "requests"},
			Writes:    []string{"Library/Caches/com.apple.metal/shader-index.json"},
			Effects:   []string{"delta:data"},
			Settings:  producer.PureCacheSettings{ListRelPath: "shaders.json", Patch: "gen-shaders"},
		},
	}

	run := func(name string, steps []pipeline.StepSpec, wantCaps []string, withEFI bool) (*pipeline.ExecutionReport, string, string, string) {
		t.Helper()
		sysDir, dataDir, efiDir := t.TempDir(), t.TempDir(), t.TempDir()
		seedPristineIPSW(t, sysDir, dataDir)
		parts := map[delta.Part]string{
			delta.PartSystem: sysDir,
			delta.PartData:   dataDir,
		}
		if withEFI {
			parts[delta.PartEFI] = efiDir
		}
		rep, err := pipeline.Execute(ctx, pipeline.BuildRequest{
			Cache:            cache,
			Steps:            steps,
			WantCapabilities: wantCaps,
			Parts:            parts,
			InputViews: map[string]artifact.View{
				"kernel":   kernelView,
				"requests": reqView,
			},
			ProfileMeta: map[string]string{"profile": name},
		})
		if err != nil {
			t.Fatalf("%s: Execute failed: %v", name, err)
		}
		for part, cp := range rep.Checkpoints {
			if len(cp.Findings) != 0 {
				t.Fatalf("%s: part %s had %d unexplained findings: %+v", name, part, len(cp.Findings), cp.Findings)
			}
		}
		return rep, sysDir, dataDir, efiDir
	}

	// 1. Stock IPSW: zero steps, zero Intel/EFI/donors, 0 diffs from pristine.
	repStock, sysStock, _, _ := run("stock", nil, nil, false)
	if len(repStock.Outcomes) != 0 || repStock.Checkpoints[delta.PartSystem].Declared.Total != 0 {
		t.Fatalf("stock: expected 0 outcomes/changes, got %+v", repStock)
	}
	if _, err := os.Stat(filepath.Join(sysStock, "System/Library/Kernels/kernel")); !os.IsNotExist(err) {
		t.Fatal("stock must not contain an x86 kernel")
	}

	// 2. Stock + one edit: exactly 1 modified file, verified against pristine.
	repEdit, _, _, _ := run("stock+edit", []pipeline.StepSpec{stepOneEdit}, []string{"edit.feature"}, false)
	if repEdit.Checkpoints[delta.PartSystem].Declared.Modified != 1 || repEdit.Checkpoints[delta.PartSystem].Declared.Total != 1 {
		t.Fatalf("stock+edit: expected 1 modified file, got %+v", repEdit.Checkpoints[delta.PartSystem].Declared)
	}

	// 3. Stock + x86 kernel: exactly 1 added kernel file, verified against pristine.
	repKernel, sysKernel, _, _ := run("stock+x86-kernel", []pipeline.StepSpec{stepX86Kernel}, []string{"kernel.x86_64"}, false)
	if repKernel.Checkpoints[delta.PartSystem].Declared.Added != 1 {
		t.Fatalf("stock+x86-kernel: expected 1 added kernel, got %+v", repKernel.Checkpoints[delta.PartSystem].Declared)
	}
	if b, err := os.ReadFile(filepath.Join(sysKernel, "System/Library/Kernels/kernel")); err != nil || len(b) != 64 {
		t.Fatalf("stock+x86-kernel: kernel missing or wrong size: %v", err)
	}

	// 4. mbp92 (full composition: edit + x86 kernel + EFI + AOT helper + 3 optional caches).
	// Note: edit-feature-flag and stage-x86-kernel were ALREADY cached by runs 2 & 3!
	mbp92Steps := append([]pipeline.StepSpec{stepOneEdit, stepX86Kernel, stepEFIConfig, stepAOTHelper}, optionalCacheSteps...)
	repMBP92, _, dataMBP92, efiMBP92 := run(
		"mbp92",
		mbp92Steps,
		[]string{"edit.feature", "kernel.x86_64", "efi.opencore", "runtime.aot", "optional.caches.icons", "optional.caches.seeds", "optional.caches.shaders"},
		true,
	)
	if repMBP92.CacheHits < 1 {
		t.Fatalf("mbp92 expected cache reuse of already-computed steps, got hits=%d misses=%d", repMBP92.CacheHits, repMBP92.CacheMisses)
	}
	if repMBP92.Checkpoints[delta.PartData].Declared.Added != 3 {
		t.Fatalf("mbp92 expected 3 optional cache files on Data, got %+v", repMBP92.Checkpoints[delta.PartData].Declared)
	}
	if _, err := os.Stat(filepath.Join(efiMBP92, "EFI/OC/config.plist")); err != nil {
		t.Fatalf("mbp92 EFI config missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataMBP92, "Library/Caches/com.apple.metal/shader-index.json")); err != nil {
		t.Fatalf("mbp92 optional shader cache missing: %v", err)
	}

	// 5. mbp92 without optional caches: same composition minus optional cache steps.
	// Every single remaining step MUST hit the content-addressed cache (100% cache hit, 0 misses!),
	// and Data MUST remain 100% pristine (0 declared changes)!
	mbp92NoCacheSteps := []pipeline.StepSpec{stepOneEdit, stepX86Kernel, stepEFIConfig, stepAOTHelper}
	repNoCache, _, _, _ := run(
		"mbp92-no-caches",
		mbp92NoCacheSteps,
		[]string{"edit.feature", "kernel.x86_64", "efi.opencore", "runtime.aot"},
		true,
	)
	if repNoCache.CacheHits != len(mbp92NoCacheSteps) || repNoCache.CacheMisses != 0 {
		t.Fatalf("mbp92-no-caches expected 100%% cache hit (%d/0), got %d/%d",
			len(mbp92NoCacheSteps), repNoCache.CacheHits, repNoCache.CacheMisses)
	}
	if repNoCache.Checkpoints[delta.PartData].Declared.Total != 0 {
		t.Fatalf("mbp92-no-caches Data must be pristine (0 changes), got %+v", repNoCache.Checkpoints[delta.PartData].Declared)
	}
}

// TestScreenChangesInvalidateZeroProducerStamps proves Item 3 directly against
// the real build-time stamp graph: no producer package transitively depends on
// screens/, cmd/, or plan/, so modifying any screen cannot alter any producer
// implementation hash or invalidate any executor cache key.
func TestScreenChangesInvalidateZeroProducerStamps(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "list", "-f", "{{.ImportPath}}\t{{join .Deps \" \"}}", "./producers/...")
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list ./producers/... failed: %v\n%s", err, out)
	}
	forbidden := []string{
		"github.com/lythka/hao/screens",
		"github.com/lythka/hao/cmd",
		"github.com/lythka/hao/plan",
		"github.com/lythka/hao/disk",
	}
	checked := 0
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		checked++
		pkg, deps, _ := strings.Cut(line, "\t")
		for _, dep := range strings.Fields(deps) {
			for _, bad := range forbidden {
				if dep == bad || strings.HasPrefix(dep, bad+"/") {
					t.Errorf("producer %s transitively depends on %s (would invalidate producer stamps on %s edits)", pkg, dep, bad)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("expected at least one discovered producer package")
	}
}
