package ci_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/delta"
	coreplist "github.com/lythka/hao/core/plist"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/plan/schema3"
	_ "github.com/lythka/hao/internal/register"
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
