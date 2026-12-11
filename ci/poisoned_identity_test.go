package ci_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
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
	"github.com/lythka/hao/plan/schema3"
	"github.com/lythka/hao/producers/runtime/aot"
)

// Poisoned-identity sentinel values mandated by Standard F:
// every pure producer and patch must produce identical applicability and
// canonical byte output when build numbers, product names, Mac models,
// timestamps, and volume UUIDs are replaced with nonsense.
const (
	poisonBuildVersion   = "99Z999"
	poisonProductVersion = "99.9.9"
	poisonProductName    = "SyntheticOS"
	poisonMacModel       = "SyntheticMac99,1"
	poisonBoardID        = "Mac-FFFFFFFFFFFFFFFF"
	poisonVolumeUUID     = "99999999-9999-4999-9999-999999999999"
)

var (
	baselineTime = time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	poisonTime   = time.Date(2036, 1, 1, 0, 0, 0, 0, time.UTC)
)

func writeSystemVersion(t *testing.T, root, build, prodVer, prodName string) {
	t.Helper()
	p := filepath.Join(root, "System", "Library", "CoreServices", "SystemVersion.plist")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	d := &coreplist.PlistDict{
		Keys: []string{"ProductBuildVersion", "ProductName", "ProductVersion"},
		Values: []any{
			build,
			prodName,
			prodVer,
		},
	}
	raw, err := coreplist.WritePlist(d, false)
	if err != nil {
		t.Fatalf("write SystemVersion.plist: %v", err)
	}
	if err := os.WriteFile(p, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func setAllMtimes(t *testing.T, root string, ts time.Time) {
	t.Helper()
	var dirs []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.IsDir() {
			dirs = append(dirs, p)
			return nil
		}
		return os.Chtimes(p, ts, ts)
	})
	if err != nil {
		t.Fatalf("walk %s for mtime scramble: %v", root, err)
	}
	// Apply directory mtimes bottom-up so parent mtimes stick.
	for i := len(dirs) - 1; i >= 0; i-- {
		_ = os.Chtimes(dirs[i], ts, ts)
	}
}

func canonicalDirDigest(t *testing.T, root string, skipRel ...string) string {
	t.Helper()
	skip := map[string]bool{}
	for _, s := range skipRel {
		skip[s] = true
	}
	var paths []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if p == root {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if skip[rel] {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		paths = append(paths, rel)
		return nil
	})
	if err != nil {
		t.Fatalf("canonicalDirDigest %s: %v", root, err)
	}
	sort.Strings(paths)
	h := sha256.New()
	for _, rel := range paths {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		h.Write([]byte(rel))
		h.Write([]byte{0})
		h.Write([]byte(hex.EncodeToString(sum[:])))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func setPoisonEnv(t *testing.T) {
	t.Helper()
	t.Setenv("HAO_TARGET_MODEL", poisonMacModel)
	t.Setenv("HAO_BOARD_ID", poisonBoardID)
	t.Setenv("PRODUCT_BUILD_VERSION", poisonBuildVersion)
	t.Setenv("HAO_VOLUME_UUID", poisonVolumeUUID)
}

// TestPoisonedIdentity_CoreProtocol verifies Standard B1/B2/F invariants on core protocol types:
// inventories refuse build/model strings, trees and deltas ignore timestamps/volume UUIDs,
// and build-time producer identity stamps are invariant under poisoned environment variables.
func TestPoisonedIdentity_CoreProtocol(t *testing.T) {
	// 1. Inventory must reject OS build versions, Mac model names, and board IDs.
	forbidden := []string{
		poisonBuildVersion,
		"26B131",
		"27A220",
		"MacBookPro9,2",
		poisonMacModel,
		poisonBoardID,
		"Mac-6F01561E16C75D06",
	}
	for _, bad := range forbidden {
		inv := artifact.Inventory{
			Schema:       artifact.InventorySchema,
			Subject:      "system",
			Capabilities: []string{bad},
		}
		if err := inv.Validate(); err == nil {
			t.Errorf("Inventory.Validate() accepted forbidden identity string %q", bad)
		}
	}

	// Clean capability/content inventory must pass.
	cleanInv := artifact.Inventory{
		Schema:       artifact.InventorySchema,
		Subject:      "system",
		Capabilities: []string{"arch:x86_64", "gpu_family:intel_ivybridge"},
		Entries: []artifact.InventoryEntry{
			{
				Path:   "System/Library/Kernels/kernel",
				Kind:   artifact.KindFile,
				Digest: artifact.DigestBytes([]byte("kernel")),
				Size:   6,
				Archs:  []string{"x86_64"},
			},
		},
	}
	cleanInv.Canonicalize()
	if err := cleanInv.Validate(); err != nil {
		t.Fatalf("clean Inventory.Validate() failed: %v", err)
	}

	// 2. Tree digest is invariant under insertion order and filesystem metadata outside canonical fields.
	treeA := &artifact.Tree{
		Entries: []artifact.TreeEntry{
			{Path: "usr/lib/b.dylib", Kind: artifact.KindFile, Mode: 0o644, Digest: artifact.DigestBytes([]byte("b")), Size: 1},
			{Path: "usr/lib/a.dylib", Kind: artifact.KindFile, Mode: 0o644, Digest: artifact.DigestBytes([]byte("a")), Size: 1},
		},
	}
	treeB := &artifact.Tree{
		Entries: []artifact.TreeEntry{
			{Path: "usr/lib/a.dylib", Kind: artifact.KindFile, Mode: 0o644, Digest: artifact.DigestBytes([]byte("a")), Size: 1},
			{Path: "usr/lib/b.dylib", Kind: artifact.KindFile, Mode: 0o644, Digest: artifact.DigestBytes([]byte("b")), Size: 1},
		},
	}
	treeA.Canonicalize()
	treeB.Canonicalize()
	if treeA.Digest != treeB.Digest {
		t.Fatalf("Tree canonical digest depends on entry order: %s != %s", treeA.Digest, treeB.Digest)
	}

	// 3. In-process producer registry build-time stamps are invariant under poisoned env vars.
	baselineStamps := map[string]artifact.Digest{}
	for _, sp := range producer.Default().All() {
		if sp.Kind != producer.KindInProcess {
			continue
		}
		d, ok := producer.Default().Identity(sp.Name)
		if !ok || !d.Valid() {
			t.Fatalf("producer %q missing valid build-time stamp", sp.Name)
		}
		baselineStamps[sp.Name] = d
	}
	setPoisonEnv(t)
	for _, sp := range producer.Default().All() {
		if sp.Kind != producer.KindInProcess {
			continue
		}
		d, ok := producer.Default().Identity(sp.Name)
		if !ok || d != baselineStamps[sp.Name] {
			t.Fatalf("producer %q stamp drifted under poisoned env: %s != %s", sp.Name, d, baselineStamps[sp.Name])
		}
	}
}

// TestPoisonedIdentity_OpenCore verifies OpenCore user merge & AppleDouble hygiene
// produce byte-for-byte identical results under poisoned build version, model, mtime, and UUID.
func TestPoisonedIdentity_OpenCore(t *testing.T) {
	ctx := context.Background()

	makeESP := func(poison bool) string {
		dir := t.TempDir()
		ocDir := filepath.Join(dir, "EFI", "OC")
		if err := os.MkdirAll(ocDir, 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := func(bootArgs string) []byte {
			d := &coreplist.PlistDict{
				Keys: []string{"ACPI", "Booter", "DeviceProperties", "Kernel", "NVRAM", "PlatformInfo", "UEFI"},
				Values: []any{
					&coreplist.PlistDict{},
					&coreplist.PlistDict{},
					&coreplist.PlistDict{},
					&coreplist.PlistDict{
						Keys:   []string{"Block", "Emulate", "Force"},
						Values: []any{&coreplist.PlistArray{}, &coreplist.PlistDict{}, &coreplist.PlistArray{}},
					},
					&coreplist.PlistDict{
						Keys: []string{"Add", "Delete"},
						Values: []any{
							&coreplist.PlistDict{
								Keys: []string{"7C436110-AB2A-4BBB-A880-FE41995C9F82"},
								Values: []any{
									&coreplist.PlistDict{
										Keys:   []string{"boot-args"},
										Values: []any{bootArgs},
									},
								},
							},
							&coreplist.PlistDict{
								Keys:   []string{"7C436110-AB2A-4BBB-A880-FE41995C9F82"},
								Values: []any{&coreplist.PlistArray{Items: []any{"boot-args"}}},
							},
						},
					},
					&coreplist.PlistDict{},
					&coreplist.PlistDict{},
				},
			}
			b, err := coreplist.WritePlist(d, false)
			if err != nil {
				t.Fatal(err)
			}
			return b
		}
		if err := os.WriteFile(filepath.Join(ocDir, "config.plist"), cfg("-v keepsyms=1"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ocDir, "config-yours.plist"), cfg("debug=0x100"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ocDir, "._config.plist"), []byte("appledouble-junk"), 0o644); err != nil {
			t.Fatal(err)
		}
		if poison {
			setAllMtimes(t, dir, poisonTime)
		} else {
			setAllMtimes(t, dir, baselineTime)
		}
		return dir
	}

	runMerge := func(espDir string, poison bool) ([]byte, string) {
		espRoot, err := os.OpenRoot(espDir)
		if err != nil {
			t.Fatal(err)
		}
		defer espRoot.Close()

		hc := producer.HookContext{
			ESPRoot: espRoot,
			ESPPath: espDir,
		}
		if poison {
			hc.TargetModel = poisonMacModel
			hc.TargetData = []byte(`{"model":"` + poisonMacModel + `","board":"` + poisonBoardID + `"}`)
		}
		if _, err := producer.Default().Run(ctx, producer.OpOpenCoreMergeBack, producer.Request{Settings: hc}); err != nil {
			t.Fatalf("OpOpenCoreMergeBack(poison=%v): %v", poison, err)
		}
		if _, err := producer.Default().Run(ctx, producer.OpOpenCoreDropAppleDbl, producer.Request{
			Settings: producer.OpenCoreAuditRequest{ESPRoot: espRoot},
		}); err != nil {
			t.Fatalf("OpOpenCoreDropAppleDbl(poison=%v): %v", poison, err)
		}
		cfg, err := os.ReadFile(filepath.Join(espDir, "EFI", "OC", "config.plist"))
		if err != nil {
			t.Fatal(err)
		}
		return cfg, canonicalDirDigest(t, espDir)
	}

	baseCfg, baseDig := runMerge(makeESP(false), false)
	setPoisonEnv(t)
	poisonCfg, poisonDig := runMerge(makeESP(true), true)

	if !bytes.Equal(baseCfg, poisonCfg) {
		t.Fatalf("OpenCore MergeBack config.plist differed under poisoned identity:\nbase:\n%s\npoison:\n%s", baseCfg, poisonCfg)
	}
	if baseDig != poisonDig {
		t.Fatalf("OpenCore ESP canonical digest differed under poisoned identity: %s != %s", baseDig, poisonDig)
	}
}

// TestPoisonedIdentity_Schema3AndEditEngine verifies schema: 3 direct edits, installs,
// mkdirs, removals, and delta ledgers produce byte-identical outputs regardless of
// SystemVersion.plist, mtimes, model, or volume UUID.
func TestPoisonedIdentity_Schema3AndEditEngine(t *testing.T) {
	ctx := context.Background()

	anyReq := schema3.Constraint{Any: true}
	patchSpec := &schema3.Patch{
		Schema:  3,
		ID:      "poison-identity-probe",
		Version: 1,
		Status:  delta.StatusTested,
		Pack:    "poison-probe",
		Stage:   schema3.StageOCLPHook,
		Part:    delta.PartSystem,
		Summary: "synthetic direct-apply probe for poisoned-identity CI check",
		Requires: schema3.Requires{
			OS:       anyReq,
			Donor:    anyReq,
			CPU:      anyReq,
			GPU:      anyReq,
			Firmware: anyReq,
		},
		Mkdir: []schema3.MkdirItem{{Path: "usr/local/share/hao-probe", Mode: "0755", Reason: "probe dir"}},
		Install: []schema3.InstallItem{
			{
				From:   "file:payload.txt",
				To:     "usr/local/share/hao-probe/payload.txt",
				Mode:   "0644",
				Origin: schema3.Origin{Kind: "hao"},
				Reason: "install probe payload",
			},
		},
		Edit: []schema3.EditTarget{
			{
				Path:   "Library/Preferences/com.example.probe.plist",
				Origin: schema3.Origin{Kind: "hao"},
				Ops: []schema3.EditOp{
					{
						ID:     "enable-probe",
						Op:     "plist.set",
						Args:   json.RawMessage(`{"key":["EnableFeature"],"value":true}`),
						Reason: "enable probe flag",
					},
				},
			},
		},
		Remove: []schema3.RemoveItem{{Path: "Library/Preferences/obsolete.txt", Reason: "remove obsolete file"}},
	}

	runApply := func(poison bool) (string, []byte) {
		root := t.TempDir()
		if poison {
			writeSystemVersion(t, root, poisonBuildVersion, poisonProductVersion, poisonProductName)
		} else {
			writeSystemVersion(t, root, "27A220", "27.0", "macOS")
		}
		prefsDir := filepath.Join(root, "Library", "Preferences")
		if err := os.MkdirAll(prefsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		initPlist, err := coreplist.WritePlist(&coreplist.PlistDict{
			Keys:   []string{"EnableFeature", "Keep"},
			Values: []any{false, "value"},
		}, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(prefsDir, "com.example.probe.plist"), initPlist, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(prefsDir, "obsolete.txt"), []byte("remove-me"), 0o644); err != nil {
			t.Fatal(err)
		}
		if poison {
			setAllMtimes(t, root, poisonTime)
		} else {
			setAllMtimes(t, root, baselineTime)
		}

		ledger := delta.NewLedger("27A220", "26B131", "mbp92")
		if poison {
			ledger = delta.NewLedger(poisonBuildVersion, "99Y888", poisonMacModel)
		}
		src := schema3.MapSource{"file:payload.txt": []byte("canonical-payload\n")}
		if _, err := schema3.ApplyToRoot(ctx, patchSpec, root, src, ledger, nil); err != nil {
			t.Fatalf("ApplyToRoot(poison=%v): %v", poison, err)
		}
		d, err := ledger.Build(delta.PartSystem)
		if err != nil {
			t.Fatalf("ledger.Build(poison=%v): %v", poison, err)
		}
		entriesBytes, err := json.Marshal(d.Entries)
		if err != nil {
			t.Fatal(err)
		}
		dig := canonicalDirDigest(t, root, "System/Library/CoreServices/SystemVersion.plist")
		return dig, entriesBytes
	}

	baseDig, baseLedger := runApply(false)
	setPoisonEnv(t)
	poisonDig, poisonLedger := runApply(true)

	if baseDig != poisonDig {
		t.Fatalf("schema3 ApplyToRoot tree digest differed under poisoned identity: %s != %s", baseDig, poisonDig)
	}
	if !bytes.Equal(baseLedger, poisonLedger) {
		t.Fatalf("schema3 delta ledger differed under poisoned identity:\nbase:\n%s\npoison:\n%s", baseLedger, poisonLedger)
	}
}

// TestPoisonedIdentity_CacheProducers invokes all three cache producers through
// producer.Default() and verifies their outputs are invariant under poisoned
// SystemVersion.plist, Mac model, and volume UUIDs.
//
// Note: Step 7 (D) will replace the three cache formats so they no longer embed
// source file mtimes; at that point mtime scrambling should also be enabled here.
func TestPoisonedIdentity_CacheProducers(t *testing.T) {
	ctx := context.Background()
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}

	makeSystem := func(poison bool) string {
		sysRoot := t.TempDir()
		if poison {
			writeSystemVersion(t, sysRoot, poisonBuildVersion, poisonProductVersion, poisonProductName)
		} else {
			writeSystemVersion(t, sysRoot, "27A220", "27.0", "macOS")
		}
		files := map[string]string{
			"System/Library/CoreServices/Finder.app/Contents/Resources/Finder.icns":                      "icns-finder",
			"System/Library/CoreServices/Dock.app/Contents/Resources/Dock.icns":                          "icns-dock",
			"System/Library/Fonts/SFNS.ttf":                                                              "font-sfns",
			"System/Library/Frameworks/QuartzCore.framework/Versions/A/Resources/default.metallib":       "MTLB-qc",
			"System/Library/PrivateFrameworks/SkyLight.framework/Versions/A/Resources/default.metallib":  "MTLB-sl",
		}
		for rel, content := range files {
			abs := filepath.Join(sysRoot, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		// Keep identical mtimes for Step 2 (see TODO(Step 7 D) above) while poisoning
		// SystemVersion.plist, ProductName, Mac model, board ID, and volume UUID.
		setAllMtimes(t, sysRoot, baselineTime)
		return sysRoot
	}

	cases := []struct {
		op       string
		listFile string
	}{
		{producer.OpCachesIcons, filepath.Join(repoRoot, "release", "cache-requests", "icons.json")},
		{producer.OpCachesSeeds, filepath.Join(repoRoot, "release", "cache-requests", "seeds.json")},
		{producer.OpCachesShaderRequests, filepath.Join(repoRoot, "release", "cache-requests", "shaders.json")},
	}

	baseSys := makeSystem(false)
	poisonSys := makeSystem(true)

	for _, tc := range cases {
		t.Run(tc.op, func(t *testing.T) {
			baseData := t.TempDir()
			if _, err := producer.Default().Run(ctx, tc.op, producer.Request{
				Settings: producer.CacheGenRequest{
					ListPath:   tc.listFile,
					SystemRoot: baseSys,
					DataRoot:   baseData,
				},
			}); err != nil {
				t.Fatalf("%s(baseline): %v", tc.op, err)
			}

			setPoisonEnv(t)
			poisonData := t.TempDir()
			if _, err := producer.Default().Run(ctx, tc.op, producer.Request{
				Settings: producer.CacheGenRequest{
					ListPath:   tc.listFile,
					SystemRoot: poisonSys,
					DataRoot:   poisonData,
				},
			}); err != nil {
				t.Fatalf("%s(poison): %v", tc.op, err)
			}

			dBase := canonicalDirDigest(t, baseData)
			dPoison := canonicalDirDigest(t, poisonData)
			if dBase != dPoison {
				t.Fatalf("%s output differed under poisoned identity: %s != %s", tc.op, dBase, dPoison)
			}
		})
	}
}

// runPoisonCheck executes a producer through plan/pipeline.Execute under both
// baseline identity and fully poisoned identity (build version, product name,
// Mac model, board ID, scrambled mtimes, volume UUID, env vars) and fails if
// the result key, output digest, staged bytes, or identity-string scan differ.
func verifyPureProducerPoisonedIdentity(
	ctx context.Context,
	reg *producer.Registry,
	step pipeline.StepSpec,
	inputViews func(poison bool) map[string]artifact.View,
	seed func(sysDir, dataDir, efiDir string, poison bool) error,
) error {
	runOne := func(poison bool) (pipeline.StepOutcome, string, error) {
		sysDir, err := os.MkdirTemp("", "hao-pi-sys-*")
		if err != nil {
			return pipeline.StepOutcome{}, "", err
		}
		defer os.RemoveAll(sysDir)
		dataDir, err := os.MkdirTemp("", "hao-pi-data-*")
		if err != nil {
			return pipeline.StepOutcome{}, "", err
		}
		defer os.RemoveAll(dataDir)
		efiDir, err := os.MkdirTemp("", "hao-pi-efi-*")
		if err != nil {
			return pipeline.StepOutcome{}, "", err
		}
		defer os.RemoveAll(efiDir)

		if err := seed(sysDir, dataDir, efiDir, poison); err != nil {
			return pipeline.StepOutcome{}, "", err
		}
		if poison {
			os.Setenv("HAO_TARGET_MODEL", poisonMacModel)
			os.Setenv("HAO_BOARD_ID", poisonBoardID)
			os.Setenv("PRODUCT_BUILD_VERSION", poisonBuildVersion)
			os.Setenv("HAO_VOLUME_UUID", poisonVolumeUUID)
		} else {
			os.Setenv("HAO_TARGET_MODEL", "MacBookPro9,2")
			os.Setenv("HAO_BOARD_ID", "Mac-6F01561E16C75D06")
			os.Setenv("PRODUCT_BUILD_VERSION", "27A220")
			os.Setenv("HAO_VOLUME_UUID", "11111111-1111-4111-8111-111111111111")
		}

		cacheDir, err := os.MkdirTemp("", "hao-pi-cache-*")
		if err != nil {
			return pipeline.StepOutcome{}, "", err
		}
		defer os.RemoveAll(cacheDir)
		cache, err := pipeline.OpenStore(cacheDir)
		if err != nil {
			return pipeline.StepOutcome{}, "", err
		}

		meta := map[string]string{"model": "MacBookPro9,2", "os_build": "27A220"}
		if poison {
			meta = map[string]string{"model": poisonMacModel, "os_build": poisonBuildVersion, "board_id": poisonBoardID}
		}

		var views map[string]artifact.View
		if inputViews != nil {
			views = inputViews(poison)
		}
		rep, err := pipeline.Execute(ctx, pipeline.BuildRequest{
			Registry:         reg,
			Cache:            cache,
			Steps:            []pipeline.StepSpec{step},
			WantCapabilities: step.Provides,
			Parts: map[delta.Part]string{
				delta.PartSystem: sysDir,
				delta.PartData:   dataDir,
				delta.PartEFI:    efiDir,
			},
			InputViews:  views,
			ProfileMeta: meta,
		})
		if err != nil {
			return pipeline.StepOutcome{}, "", err
		}
		if len(rep.Outcomes) != 1 {
			return pipeline.StepOutcome{}, "", fmt.Errorf("expected 1 outcome, got %d", len(rep.Outcomes))
		}
		out := rep.Outcomes[0]

		// Scan every written artifact file for leaked identity strings (model, board ID, poisoned build/UUID).
		targetDir := sysDir
		if step.Part == delta.PartData {
			targetDir = dataDir
		} else if step.Part == delta.PartEFI {
			targetDir = efiDir
		}
		var treeHash strings.Builder
		for _, a := range out.Artifacts {
			if a.Path == "" {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(targetDir, filepath.FromSlash(a.Path)))
			if err != nil {
				continue
			}
			text := string(raw)
			if poison {
				for _, leak := range []string{poisonBuildVersion, poisonMacModel, poisonBoardID, poisonVolumeUUID} {
					if strings.Contains(text, leak) {
						return out, "", fmt.Errorf("artifact %s leaked poisoned identity token %q", a.Path, leak)
					}
				}
			}
			if artifact.ContainsIdentityString(text) {
				return out, "", fmt.Errorf("artifact %s contains forbidden identity string", a.Path)
			}
			fmt.Fprintf(&treeHash, "%s=%s\n", a.Path, artifact.DigestBytes(raw))
		}
		return out, treeHash.String(), nil
	}

	origEnv := map[string]string{
		"HAO_TARGET_MODEL":      os.Getenv("HAO_TARGET_MODEL"),
		"HAO_BOARD_ID":          os.Getenv("HAO_BOARD_ID"),
		"PRODUCT_BUILD_VERSION": os.Getenv("PRODUCT_BUILD_VERSION"),
		"HAO_VOLUME_UUID":       os.Getenv("HAO_VOLUME_UUID"),
	}
	defer func() {
		for k, v := range origEnv {
			if v == "" {
				os.Unsetenv(k)
			} else {
				os.Setenv(k, v)
			}
		}
	}()

	baseOut, baseTree, err := runOne(false)
	if err != nil {
		return fmt.Errorf("baseline run failed: %w", err)
	}
	poisonOut, poisonTree, err := runOne(true)
	if err != nil {
		return fmt.Errorf("poisoned run failed: %w", err)
	}
	if baseOut.OutputDigest != poisonOut.OutputDigest {
		return fmt.Errorf("output digest drifted under poisoned identity: baseline=%s poisoned=%s", baseOut.OutputDigest, poisonOut.OutputDigest)
	}
	if baseTree != poisonTree {
		return fmt.Errorf("output tree drifted under poisoned identity:\nbaseline:\n%s\npoisoned:\n%s", baseTree, poisonTree)
	}
	return nil
}

// TestPoisonedIdentity_AutoDiscoveredProducers auto-discovers EVERY registered
// producer in producer.Default().All() so any newly added producer automatically
// inherits poisoned-identity execution verification.
func TestPoisonedIdentity_AutoDiscoveredProducers(t *testing.T) {
	ctx := context.Background()
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}

	reqView, err := artifact.OpenDirView("requests", filepath.Join(root, "release", "cache-requests"))
	if err != nil {
		t.Fatal(err)
	}
	defer reqView.Close()

	seedStdSystem := func(sysDir, dataDir, efiDir string, poison bool) error {
		if poison {
			writeSystemVersion(t, sysDir, poisonBuildVersion, poisonProductVersion, poisonProductName)
		} else {
			writeSystemVersion(t, sysDir, "27A220", "27.0", "macOS")
		}
		d := &coreplist.PlistDict{Keys: []string{"Flag"}, Values: []any{false}}
		rawPlist, err := coreplist.WritePlist(d, false)
		if err != nil {
			return err
		}
		files := map[string][]byte{
			"System/Library/CoreServices/Feature.plist":                                            rawPlist,
			"System/Library/CoreServices/Finder.app/Contents/Resources/Finder.icns":                []byte("finder-icns"),
			"System/Library/Fonts/SFNS.ttf":                                                        []byte("sfns-ttf"),
			"System/Library/Frameworks/QuartzCore.framework/Versions/A/Resources/default.metallib": []byte("qc-metallib"),
		}
		for rel, b := range files {
			p := filepath.Join(sysDir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(p, b, 0o644); err != nil {
				return err
			}
		}
		ts := baselineTime
		if poison {
			ts = poisonTime
		}
		setAllMtimes(t, sysDir, ts)
		setAllMtimes(t, dataDir, ts)
		setAllMtimes(t, efiDir, ts)
		return nil
	}

	// Real compiled C11 aot-worker fixture for OpHelperAOT.
	helperTmp := t.TempDir()
	aotBin := compileWorkerC(t, filepath.Join(root, "producers/helpers/aot-worker/main.c"), filepath.Join(helperTmp, "aot-worker"))
	aotSHA := workertest.SHA256(aotBin)
	fakeTool := compileFakeAOTTool(t, helperTmp)
	libDir := filepath.Join(helperTmp, "lib")
	if err := os.MkdirAll(libDir, 0o755); err != nil {
		t.Fatal(err)
	}
	guestProg := filepath.Join(helperTmp, "guest-pi")
	if err := os.WriteFile(guestProg, []byte("arm64-guest"), 0o755); err != nil {
		t.Fatal(err)
	}
	aotWorker := aot.Helper(aotBin, aotSHA)
	aotWorker.Grace = 2 * time.Second

	// Execution fixtures covering every Pure producer, every KindHelper, and
	// every fixture-runnable legacy producer.
	fixtures := map[string]func(t *testing.T){
		producer.OpPureEditFile: func(t *testing.T) {
			step := pipeline.StepSpec{
				ID:        "pi-edit",
				Operation: producer.OpPureEditFile,
				Part:      delta.PartSystem,
				State:     "system-edit",
				Provides:  []string{"pi.edit"},
				Reads:     []string{"system"},
				Writes:    []string{"System/Library/CoreServices/Feature.plist"},
				Settings: producer.PureEditSettings{
					Part:       delta.PartSystem,
					Path:       "System/Library/CoreServices/Feature.plist",
					Patch:      "pi-edit",
					Op:         "plist.set",
					PlistKey:   []string{"Flag"},
					PlistValue: true,
					Reason:     "enable flag",
				},
			}
			if err := verifyPureProducerPoisonedIdentity(ctx, producer.Default(), step, nil, seedStdSystem); err != nil {
				t.Fatal(err)
			}
		},
		producer.OpPureKernelStage: func(t *testing.T) {
			step := pipeline.StepSpec{
				ID:        "pi-kernel",
				Operation: producer.OpPureKernelStage,
				Part:      delta.PartSystem,
				State:     "system-edit",
				Provides:  []string{"pi.kernel"},
				Inputs:    []string{"kernel"},
				Reads:     []string{"kernel"},
				Writes:    []string{"System/Library/Kernels/kernel"},
				Settings: producer.PureKernelStageSettings{
					SourcePath: "kernel",
					DestPath:   "System/Library/Kernels/kernel",
					Patch:      "pi-kernel",
				},
			}
			views := func(poison bool) map[string]artifact.View {
				ts := baselineTime
				if poison {
					ts = poisonTime
				}
				return map[string]artifact.View{
					"kernel": artifact.NewMapView("kernel", map[string]artifact.MapFile{
						"kernel": {Data: syntheticX86Kernel(), Mode: 0o644, ModTime: ts},
					}),
				}
			}
			if err := verifyPureProducerPoisonedIdentity(ctx, producer.Default(), step, views, seedStdSystem); err != nil {
				t.Fatal(err)
			}
		},
		producer.OpPureCachesIcons: func(t *testing.T) {
			step := pipeline.StepSpec{
				ID:        "pi-icons",
				Operation: producer.OpPureCachesIcons,
				Part:      delta.PartData,
				State:     "data-cache",
				Provides:  []string{"pi.icons"},
				Inputs:    []string{"requests"},
				Reads:     []string{"system", "requests"},
				Writes:    []string{"Library/Caches/com.apple.iconservices.store/manifest.json"},
				Settings:  producer.PureCacheSettings{ListRelPath: "icons.json", Patch: "pi-icons"},
			}
			views := func(bool) map[string]artifact.View { return map[string]artifact.View{"requests": reqView} }
			if err := verifyPureProducerPoisonedIdentity(ctx, producer.Default(), step, views, seedStdSystem); err != nil {
				t.Fatal(err)
			}
		},
		producer.OpPureCachesSeeds: func(t *testing.T) {
			step := pipeline.StepSpec{
				ID:        "pi-seeds",
				Operation: producer.OpPureCachesSeeds,
				Part:      delta.PartData,
				State:     "data-cache",
				Provides:  []string{"pi.seeds"},
				Inputs:    []string{"requests"},
				Reads:     []string{"system", "requests"},
				Writes:    []string{"Library/Caches/hao/seeds-manifest.json"},
				Settings:  producer.PureCacheSettings{ListRelPath: "seeds.json", Patch: "pi-seeds"},
			}
			views := func(bool) map[string]artifact.View { return map[string]artifact.View{"requests": reqView} }
			if err := verifyPureProducerPoisonedIdentity(ctx, producer.Default(), step, views, seedStdSystem); err != nil {
				t.Fatal(err)
			}
		},
		producer.OpPureCachesShaders: func(t *testing.T) {
			step := pipeline.StepSpec{
				ID:        "pi-shaders",
				Operation: producer.OpPureCachesShaders,
				Part:      delta.PartData,
				State:     "data-cache",
				Provides:  []string{"pi.shaders"},
				Inputs:    []string{"requests"},
				Reads:     []string{"system", "requests"},
				Writes:    []string{"Library/Caches/com.apple.metal/shader-index.json"},
				Settings:  producer.PureCacheSettings{ListRelPath: "shaders.json", Patch: "pi-shaders"},
			}
			views := func(bool) map[string]artifact.View { return map[string]artifact.View{"requests": reqView} }
			if err := verifyPureProducerPoisonedIdentity(ctx, producer.Default(), step, views, seedStdSystem); err != nil {
				t.Fatal(err)
			}
		},
		producer.OpHelperAOT: func(t *testing.T) {
			step := pipeline.StepSpec{
				ID:        "pi-helper-aot",
				Operation: producer.OpHelperAOT,
				State:     "preboot-edit",
				Provides:  []string{"pi.aot"},
				Helper:    &aotWorker,
				Settings: producer.AOTHelperRequest{
					Tool:     fakeTool,
					LibDir:   libDir,
					CPU:      "baseline",
					Programs: []string{guestProg},
					UUIDs:    []string{"guest-pi"},
					Threads:  1,
				},
			}
			if err := verifyPureProducerPoisonedIdentity(ctx, producer.Default(), step, nil, seedStdSystem); err != nil {
				t.Fatal(err)
			}
		},
		producer.OpFoldersSecure: func(t *testing.T) {
			runFolders := func(poison bool) string {
				dir := t.TempDir()
				if err := os.MkdirAll(filepath.Join(dir, "usr", "local", "bin"), 0o777); err != nil {
					t.Fatal(err)
				}
				if poison {
					setPoisonEnv(t)
					setAllMtimes(t, dir, poisonTime)
				} else {
					setAllMtimes(t, dir, baselineTime)
				}
				r, err := os.OpenRoot(dir)
				if err != nil {
					t.Fatal(err)
				}
				defer r.Close()
				if _, err := producer.Default().Run(ctx, producer.OpFoldersSecure, producer.Request{
					Settings: producer.HookContext{DataRoot: r},
				}); err != nil {
					t.Fatalf("OpFoldersSecure(poison=%v): %v", poison, err)
				}
				fi, err := os.Stat(filepath.Join(dir, "usr", "local", "bin"))
				if err != nil {
					t.Fatal(err)
				}
				return fmt.Sprintf("mode=%#o digest=%s", fi.Mode().Perm(), canonicalDirDigest(t, dir))
			}
			if a, b := runFolders(false), runFolders(true); a != b {
				t.Fatalf("OpFoldersSecure differed under poisoned identity: %s != %s", a, b)
			}
		},
		// Covered by dedicated tests in this file / helper_conformance_test.go:
		producer.OpCachesIcons:          func(t *testing.T) { /* covered in TestPoisonedIdentity_CacheProducers */ },
		producer.OpCachesSeeds:          func(t *testing.T) { /* covered in TestPoisonedIdentity_CacheProducers */ },
		producer.OpCachesShaderRequests: func(t *testing.T) { /* covered in TestPoisonedIdentity_CacheProducers */ },
		producer.OpOpenCoreMergeBack:    func(t *testing.T) { /* covered in TestPoisonedIdentity_OpenCore */ },
		producer.OpOpenCoreDropAppleDbl: func(t *testing.T) { /* covered in TestPoisonedIdentity_OpenCore */ },
		producer.OpHelperCacheRebuild:   func(t *testing.T) { /* covered in TestHelperConformance_CacheRebuild */ },
		producer.OpHelperShaderRepair:   func(t *testing.T) { /* covered in TestHelperConformance_ShaderRepair */ },
	}

	// Explicit, non-growing, zero-stale transitional ledger for legacy host-image/DMG
	// producers that still depend on real Apple/OCLP/KDK images (to be converted to
	// Pure: true producers with offline fixtures in Step 7).
	// ANY NEW producer added to the registry MUST have a fixture in `fixtures` above!
	legacyHostImageProducers := map[string]bool{
		producer.OpAOTInstall:           true,
		producer.OpAOTLook:              true,
		producer.OpApple27Mount:         true,
		producer.OpCodesigReserve:       true,
		producer.OpControlCenterGuards:  true,
		producer.OpCryptexPreflight:     true,
		producer.OpCryptexSeal:          true,
		producer.OpDonorApple27:         true,
		producer.OpDonorCompilerService: true,
		producer.OpDonorKCBuilder:       true,
		producer.OpDonorKDKCheck:        true,
		producer.OpDonorKDKExpand:       true,
		producer.OpDonorLiveText:        true,
		producer.OpDonorMetal27:         true,
		producer.OpDonorOCLP:            true,
		producer.OpDonorTahoe:           true,
		producer.OpEFIMake:              true,
		producer.OpEFIQEMUReference:     true,
		producer.OpHardwareApply:        true,
		producer.OpHardwareIntelKDK:     true,
		producer.OpIdentityCarrier:      true,
		producer.OpKernelLink:           true,
		producer.OpMetalMetallib:        true,
		producer.OpMetalQuad:            true,
		producer.OpMetalShaderRepair:    true,
		producer.OpNativeIdentities:     true,
		producer.OpOpenCoreAudit:        true,
		producer.OpOpenCoreBindRepairs:  true,
		producer.OpOpenCoreEarlyKexts:   true,
		producer.OpOpenCoreGeneric:      true,
		producer.OpOpenCoreLiveText:     true,
		producer.OpRuntimeArchive:       true,
		producer.OpRuntimeCryptexEmbed:  true,
		producer.OpRuntimeEmbed:         true,
		producer.OpRuntimeStamp:         true,
		producer.OpTahoeInstall:         true,
	}

	seenLegacy := map[string]bool{}
	for _, sp := range producer.Default().All() {
		if fn, ok := fixtures[sp.Name]; ok {
			t.Run("fixture/"+sp.Name, fn)
			continue
		}
		if sp.Pure || sp.Kind == producer.KindHelper {
			t.Errorf("pure/helper producer %q has NO poisoned-identity execution fixture in TestPoisonedIdentity_AutoDiscoveredProducers", sp.Name)
			continue
		}
		if !legacyHostImageProducers[sp.Name] {
			t.Errorf("NEW producer %q has NO poisoned-identity execution fixture (add a fixture; legacy list cannot grow)", sp.Name)
			continue
		}
		seenLegacy[sp.Name] = true
	}
	for name := range legacyHostImageProducers {
		if !seenLegacy[name] {
			t.Errorf("stale entry %q in legacyHostImageProducers: remove it from the transitional ledger", name)
		}
	}
}

// TestPoisonedIdentity_AutoDiscoveredPatches auto-discovers EVERY *.patch.json
// under patches/ and verifies validation, digest invariance under poisoned
// env/ProvenOn, capability-gated applicability invariance, and direct-apply
// invariance — while explicitly locking the shrinking transitional ledger of
// legacy build-allowlisted patches (Step 6 drives it to zero).
func TestPoisonedIdentity_AutoDiscoveredPatches(t *testing.T) {
	ctx := context.Background()
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	patches, err := schema3.Discover(filepath.Join(root, "patches"))
	if err != nil {
		t.Fatalf("schema3.Discover(patches): %v", err)
	}
	if len(patches) == 0 {
		t.Fatal("expected to auto-discover patches under patches/")
	}

	// Explicit, non-growing, zero-stale transitional ledger of legacy patches that
	// still list OS/donor build strings in Requires (to be replaced with content/
	// capability predicates in Step 6). ANY NEW patch MUST pass poisoned OS/donor!
	legacyBuildAllowlistedPatches := map[string]bool{
		"darwin27-kernel":                   true,
		"generic-skip-hello":                true,
		"golden-gate-av1-encoder-x86":       true,
		"golden-gate-control-center-guards": true,
		"golden-gate-corespotlight-compat":  true,
		"golden-gate-deep-sleep-off":        true,
		"golden-gate-dyld-internal":         true,
		"golden-gate-fat-kext-mount":        true,
		"golden-gate-font-registry":         true,
		"golden-gate-guest-region":          true,
		"golden-gate-hello":                 true,
		"golden-gate-icon-caches":           true,
		"golden-gate-launchd-warm":          true,
		"golden-gate-live-text-service":     true,
		"golden-gate-live-text-shared":      true,
		"golden-gate-metal-argbuf":          true,
		"golden-gate-metal-framebuffer":     true,
		"golden-gate-metal-libraries":       true,
		"golden-gate-metal27":               true,
		"golden-gate-model-gates-mbp92":     true,
		"golden-gate-native-identities":     true,
		"golden-gate-shader-caches":         true,
		"golden-gate-shared-cache":          true,
		"golden-gate-shared-cache-catalog":  true,
		"golden-gate-shared-cache-install":  true,
		"golden-gate-unsupported-daemons":   true,
		"golden-gate-update-policy":         true,
		"golden-gate-user-seed":             true,
		"golden-gate-user-template":         true,
		"golden-gate-userspace":             true,
		"golden-gate-wifi-compat":           true,
		"golden-gate-windowserver-filter":   true,
		"hao-opencore":                      true,
		"hao-runtime":                       true,
		"hao-runtime-fold":                  true,
		"hao-runtime-fold-catalog":          true,
		"hd4000-planes":                     true,
		"metal-compiler-compat":             true,
		"metalold-selectors":                true,
		"oclp-audio-modern":                 true,
		"oclp-intel-hd4000":                 true,
		"oclp-metal-3802":                   true,
		"oclp-wireless-modern":              true,
		"opencore-generic":                  true,
		"opencore-mbp92":                    true,
		"opencore-user":                     true,
		"rec-audio":                         true,
		"rec-bluetooth-input":               true,
		"rec-brightness-keys":               true,
		"rec-dev-ssh":                       true,
		"rec-display-ethernet":              true,
		"rec-installer-startup":             true,
		"rec-language-list":                 true,
		"rec-opencore":                      true,
		"rec-power":                         true,
		"rec-progress-phase":                true,
		"rec-python":                        true,
		"rec-reinstall":                     true,
		"rec-startup-guard":                 true,
		"rec-wifi":                          true,
		"rec-wifi-autojoin":                 true,
	}

	baseEnv := schema3.TargetEnv{OS: "27A220", Donor: "26B131", CPU: "x86_64", GPU: "intel-hd4000", Firmware: "efi"}
	poisonEnv := schema3.TargetEnv{OS: poisonBuildVersion, Donor: "99Y888", CPU: "x86_64", GPU: "intel-hd4000", Firmware: "efi"}

	seenAllowlisted := map[string]bool{}
	for _, p := range patches {
		if err := p.Validate(); err != nil {
			t.Errorf("patch %q failed Validate: %v", p.ID, err)
			continue
		}
		// 1. ContentDigest must be invariant under poisoned env AND poisoned ProvenOn metadata.
		baseDig, err := p.ContentDigest()
		if err != nil {
			t.Errorf("patch %q ContentDigest(base): %v", p.ID, err)
			continue
		}
		setPoisonEnv(t)
		cp := *p
		cp.ProvenOn = append(append([]schema3.ProofRecord(nil), p.ProvenOn...), schema3.ProofRecord{
			Model:    poisonMacModel,
			OS:       poisonBuildVersion,
			Donor:    "99Y888",
			Version:  p.Version,
			Digest:   baseDig,
			Evidence: "synthetic-poison-check",
		})
		poisonDig, err := cp.ContentDigest()
		if err != nil {
			t.Errorf("patch %q ContentDigest(poison): %v", p.ID, err)
			continue
		}
		if baseDig != poisonDig {
			t.Errorf("patch %q ContentDigest drifted under poisoned env/ProvenOn: %s != %s", p.ID, baseDig, poisonDig)
		}

		// 2. Applicability decision must be invariant under poisoned OS/donor build strings
		// (unless tracked in the shrinking legacy allowlist).
		baseMatch, _ := p.Requires.Matches(baseEnv)
		poisonMatch, _ := p.Requires.Matches(poisonEnv)
		hasBuildGate := !p.Requires.OS.Any || !p.Requires.Donor.Any
		if hasBuildGate {
			seenAllowlisted[p.ID] = true
			if !legacyBuildAllowlistedPatches[p.ID] {
				t.Errorf("NEW patch %q uses OS/donor build allowlist (os=%v donor=%v): new patches must use capability predicates and survive poisoned OS/donor", p.ID, p.Requires.OS.Values, p.Requires.Donor.Values)
			}
		} else if baseMatch != poisonMatch {
			t.Errorf("patch %q applicability drifted under poisoned OS/donor: base=%v poison=%v", p.ID, baseMatch, poisonMatch)
		}

		// 3. Direct-apply execution probe for every patch with only plain Mkdir/Install/Remove
		// (no binary Edit/Late/archive-unpack/generated-dir entries).
		hasSpecialInstall := false
		for _, ins := range p.Install {
			if strings.Contains(ins.From, "!") || strings.HasPrefix(ins.From, "generated:") {
				hasSpecialInstall = true
				break
			}
		}
		if !hasSpecialInstall && len(p.Edit) == 0 && len(p.Late) == 0 && (len(p.Mkdir)+len(p.Install)+len(p.Remove)) > 0 {
			runDirect := func(poison bool) (string, error) {
				dir := t.TempDir()
				if poison {
					writeSystemVersion(t, dir, poisonBuildVersion, poisonProductVersion, poisonProductName)
				} else {
					writeSystemVersion(t, dir, "27A220", "27.0", "macOS")
				}
				src := schema3.MapSource{}
				for _, ins := range p.Install {
					src[ins.From] = []byte("synthetic-payload-for-" + ins.To)
				}
				for _, rm := range p.Remove {
					isParentDir := false
					for _, ins := range p.Install {
						if strings.HasPrefix(ins.To, rm.Path+"/") {
							isParentDir = true
							break
						}
					}
					for _, mk := range p.Mkdir {
						if mk.Path == rm.Path || strings.HasPrefix(mk.Path, rm.Path+"/") {
							isParentDir = true
							break
						}
					}
					abs := filepath.Join(dir, filepath.FromSlash(rm.Path))
					if isParentDir {
						_ = os.MkdirAll(abs, 0o755)
					} else {
						_ = os.MkdirAll(filepath.Dir(abs), 0o755)
						_ = os.WriteFile(abs, []byte("to-remove"), 0o644)
					}
				}
				if poison {
					setAllMtimes(t, dir, poisonTime)
				} else {
					setAllMtimes(t, dir, baselineTime)
				}
				led := delta.NewLedger("27A220", "26B131", "mbp92")
				if poison {
					led = delta.NewLedger(poisonBuildVersion, "99Y888", poisonMacModel)
				}
				if _, err := schema3.ApplyToRoot(ctx, p, dir, src, led, nil); err != nil {
					return "", err
				}
				return canonicalDirDigest(t, dir, "System/Library/CoreServices/SystemVersion.plist"), nil
			}
			dBase, err1 := runDirect(false)
			dPoison, err2 := runDirect(true)
			if err1 != nil || err2 != nil {
				t.Errorf("patch %q direct-apply probe failed: base=%v poison=%v", p.ID, err1, err2)
			} else if dBase != dPoison {
				t.Errorf("patch %q direct-apply output differed under poisoned identity: %s != %s", p.ID, dBase, dPoison)
			}
		}
	}

	for id := range legacyBuildAllowlistedPatches {
		if !seenAllowlisted[id] {
			t.Errorf("stale entry %q in legacyBuildAllowlistedPatches: remove it from the transitional ledger", id)
		}
	}
}

// TestPoisonedIdentity_NegativeControls proves the poisoned-identity harness
// catches and FAILS on every class of identity/timestamp/build leakage.
func TestPoisonedIdentity_NegativeControls(t *testing.T) {
	ctx := context.Background()

	makeLeakyReg := func(opName string, bodyFn func(req producer.Request) ([]byte, error)) *producer.Registry {
		reg := producer.NewRegistry()
		reg.SetStamps(map[string]string{
			opName: string(artifact.DigestBytes([]byte("neg-control-" + opName))),
		})
		reg.MustRegister(producer.NewFunc(producer.Spec{
			Name:     opName,
			Family:   "test",
			Pure:     true,
			Provides: []string{"neg.cap"},
		}, func(_ context.Context, req producer.Request) (producer.Result, error) {
			b, err := bodyFn(req)
			if err != nil {
				return producer.Result{}, err
			}
			rel := "usr/share/neg.txt"
			dst := filepath.Join(req.StageDir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return producer.Result{}, err
			}
			if err := os.WriteFile(dst, b, 0o644); err != nil {
				return producer.Result{}, err
			}
			dig := artifact.DigestBytes(b)
			return producer.Result{
				Artifacts: []artifact.Artifact{{
					Name: rel, Kind: artifact.ArtifactBlob, Scope: artifact.ScopeFile,
					Digest: dig, Size: int64(len(b)), Path: rel,
				}},
				Delta: &delta.Delta{
					Schema: delta.SchemaVersion,
					Part:   delta.PartSystem,
					Entries: []delta.Entry{{
						Path: rel, Verb: delta.VerbAdded, Kind: delta.KindFile,
						Patch: opName, Status: delta.StatusTested,
						SHA256: string(dig), Size: int64(len(b)), Mode: "0644",
						Origin: &delta.Origin{Kind: "hao", Name: opName},
					}},
				},
			}, nil
		}))
		return reg
	}

	seed := func(sysDir, _, _ string, poison bool) error {
		if poison {
			writeSystemVersion(t, sysDir, poisonBuildVersion, poisonProductVersion, poisonProductName)
			setAllMtimes(t, sysDir, poisonTime)
		} else {
			writeSystemVersion(t, sysDir, "27A220", "27.0", "macOS")
			setAllMtimes(t, sysDir, baselineTime)
		}
		return nil
	}

	cases := []struct {
		name string
		fn   func(req producer.Request) ([]byte, error)
	}{
		{
			name: "model-leak-via-env",
			fn: func(producer.Request) ([]byte, error) {
				return []byte("model=" + os.Getenv("HAO_TARGET_MODEL")), nil
			},
		},
		{
			name: "build-version-leak-via-SystemVersion",
			fn: func(req producer.Request) ([]byte, error) {
				raw, err := req.Views["system"].ReadFile("System/Library/CoreServices/SystemVersion.plist")
				if err != nil {
					return nil, err
				}
				return raw, nil
			},
		},
		{
			name: "timestamp-leak-via-mtime",
			fn: func(req producer.Request) ([]byte, error) {
				fi, err := req.Views["system"].Stat("System/Library/CoreServices/SystemVersion.plist")
				if err != nil {
					return nil, err
				}
				return []byte(fi.ModTime().UTC().Format(time.RFC3339)), nil
			},
		},
		{
			name: "uuid-leak-via-env",
			fn: func(producer.Request) ([]byte, error) {
				return []byte("uuid=" + os.Getenv("HAO_VOLUME_UUID")), nil
			},
		},
		{
			name: "hardcoded-mac-model-in-output",
			fn: func(producer.Request) ([]byte, error) {
				return []byte("only-for-MacBookPro9,2"), nil
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			op := "neg." + tc.name
			reg := makeLeakyReg(op, tc.fn)
			step := pipeline.StepSpec{
				ID:        "neg-step",
				Operation: op,
				Part:      delta.PartSystem,
				State:     "system-edit",
				Provides:  []string{"neg.cap"},
				Reads:     []string{"system"},
				Writes:    []string{"usr/share/neg.txt"},
			}
			err := verifyPureProducerPoisonedIdentity(ctx, reg, step, nil, seed)
			if err == nil {
				t.Fatalf("negative control %q PASSED when it MUST HAVE FAILED!", tc.name)
			}
		})
	}

	// Negative control 6: build-allowlisted patch fails applicability invariance under poisoned OS.
	t.Run("build-gated-patch-applicability-drift", func(t *testing.T) {
		p := &schema3.Patch{
			Schema: 3, ID: "neg-build-gate", Version: 1, Status: delta.StatusTested,
			Pack: "test", Stage: schema3.StageOCLPHook, Summary: "neg",
			Requires: schema3.Requires{
				OS:       schema3.Constraint{Values: []string{"27A220"}},
				Donor:    schema3.Constraint{Any: true},
				CPU:      schema3.Constraint{Any: true},
				GPU:      schema3.Constraint{Any: true},
				Firmware: schema3.Constraint{Any: true},
			},
		}
		m1, _ := p.Requires.Matches(schema3.TargetEnv{OS: "27A220"})
		m2, _ := p.Requires.Matches(schema3.TargetEnv{OS: poisonBuildVersion})
		if m1 == m2 {
			t.Fatal("negative control FAILED: build-gated patch should have drifted between baseline and poisoned OS")
		}
		if errors.Is(nil, os.ErrNotExist) {
			t.Fatal("unreachable")
		}
	})
}
