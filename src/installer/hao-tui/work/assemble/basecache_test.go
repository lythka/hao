package assemble

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/kit/files"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

func makeBaseCacheKitFixture(t *testing.T) (kitDir string, mkConfig func(local string, mutate func(*Config)) *Config) {
	t.Helper()
	kitDir = filepath.Join(t.TempDir(), "kit")
	put := func(rel, content string) {
		p := filepath.Join(kitDir, rel)
		must(t, os.MkdirAll(filepath.Dir(p), 0o755))
		must(t, os.WriteFile(p, []byte(content), 0o644))
	}
	put("copy-inventory.json", `{"image_sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`)
	put("hooks/02-golden-gate-userspace/inputs/golden_gate_userspace/filesystem.dmg", "fake-dmg")
	put("hooks/01-darwin27-kernel/inputs/darwin27_kernel", "fake-kernel")
	put("hooks/05-sample-fix/payload.bin", "recipe-v1")
	put("kdk/KDK_26B131/System/Library/Extensions/Dummy.kext/Info.plist", "dummy")
	put("assembly-source/fl", "fl-bin")
	put("assembly-source/esp/EFI/OC/config.plist", "esp-cfg")
	put("assembly-inputs/extensions/manifest.json", "ext")
	put("assembly-inputs/native/manifest.json", "nat")
	put("assembly-inputs/boot/manifest.json", "boot")
	put("assembly-inputs/recovery/manifest.json", "rec")
	put("assembly-inputs/hardware/manifest.json", "hw")
	must(t, files.Record(context.Background(), nil, kitDir))

	mkConfig = func(local string, mutate func(*Config)) *Config {
		c := &Config{
			kitDir:        kitDir,
			Work:          filepath.Join(local, "work"),
			Image:         filepath.Join(local, "target.img"),
			SizeBytes:     64 * 1024,
			Name:          "macOS 27",
			CopyInventory: filepath.Join(kitDir, "copy-inventory.json"),
			CopySHA256:    "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			Payload:       filepath.Join(kitDir, "hooks/02-golden-gate-userspace/inputs/golden_gate_userspace"),
			Kernel:        filepath.Join(local, "hooks/01-darwin27-kernel/inputs/darwin27_kernel"),
			KDK:           filepath.Join(kitDir, "kdk/KDK_26B131"),
			FL:            filepath.Join(local, "source/fl"),
			ESP:           filepath.Join(local, "source/esp"),
			Donors: map[string]string{
				"extensions": filepath.Join(kitDir, "assembly-inputs/extensions"),
				"native":     filepath.Join(kitDir, "assembly-inputs/native"),
				"boot":       filepath.Join(kitDir, "assembly-inputs/boot"),
				"recovery":   filepath.Join(kitDir, "assembly-inputs/recovery"),
			},
			Hardware: &Hardware{Artifact: filepath.Join(kitDir, "assembly-inputs/hardware")},
			Finish:   []string{"firmlinks", "snapshot"},
		}
		if mutate != nil {
			mutate(c)
		}
		return c
	}
	return kitDir, mkConfig
}

func keyFor(t *testing.T, c *Config) string {
	t.Helper()
	fin, err := finishKinds(c)
	must(t, err)
	a := &assembler{config: c, finish: fin}
	key, err := a.baseCacheKey()
	must(t, err)
	return key
}

func TestBaseCacheKeyDeterminismAndSensitivity(t *testing.T) {
	kitDir, mkConfig := makeBaseCacheKitFixture(t)
	local1 := filepath.Join(t.TempDir(), "local-1")
	local2 := filepath.Join(t.TempDir(), "local-2")

	k1 := keyFor(t, mkConfig(local1, nil))
	if len(k1) != 64 {
		t.Fatalf("expected 64-char sha256 key, got %q", k1)
	}
	// Different local staging path must produce the exact same content-addressed key.
	if k2 := keyFor(t, mkConfig(local2, nil)); k2 != k1 {
		t.Fatalf("key changed across different local paths: %s vs %s", k1, k2)
	}

	// Changing base-layer config knobs MUST invalidate the key.
	if k := keyFor(t, mkConfig(local1, func(c *Config) { c.CopySHA256 = strings.Repeat("b", 64) })); k == k1 {
		t.Fatal("CopySHA256 change did not invalidate base cache key")
	}
	if k := keyFor(t, mkConfig(local1, func(c *Config) { c.SizeBytes = 128 * 1024 })); k == k1 {
		t.Fatal("SizeBytes change did not invalidate base cache key")
	}
	if k := keyFor(t, mkConfig(local1, func(c *Config) { c.Name = "Other" })); k == k1 {
		t.Fatal("Name change did not invalidate base cache key")
	}
	if k := keyFor(t, mkConfig(local1, func(c *Config) { c.Finish = nil })); k == k1 {
		t.Fatal("Finish firmlinks change did not invalidate base cache key")
	}

	// Changing a post-hardware recipe file in kit-files.jsonl must NOT change the base key.
	must(t, os.WriteFile(filepath.Join(kitDir, "hooks/05-sample-fix/payload.bin"), []byte("recipe-v2"), 0o644))
	must(t, os.Remove(filepath.Join(kitDir, files.ListName)))
	must(t, files.Record(context.Background(), nil, kitDir))
	if k := keyFor(t, mkConfig(local1, nil)); k != k1 {
		t.Fatalf("post-hardware recipe edit changed base cache key: %s vs %s", k1, k)
	}

	// Changing a base-layer file (e.g. ESP or kernel) MUST change the base key.
	must(t, os.WriteFile(filepath.Join(kitDir, "assembly-source/esp/EFI/OC/config.plist"), []byte("esp-v2"), 0o644))
	must(t, os.Remove(filepath.Join(kitDir, files.ListName)))
	must(t, files.Record(context.Background(), nil, kitDir))
	if k := keyFor(t, mkConfig(local1, nil)); k == k1 {
		t.Fatal("ESP edit did not invalidate base cache key")
	}
}

func TestBaseCacheMissSaveAndHitSkip(t *testing.T) {
	kitDir, mkConfig := makeBaseCacheKitFixture(t)
	cacheDir := filepath.Join(t.TempDir(), "base-cache")

	// Build a synthetic runner + layer stub that models layout..efi-bundle cleanly on fake volumes.
	makeRunnerAndBuild := func(local string, sharedVolumes *[]*fakeVolume, sharedESP *string) (*Build, *world, *[]string) {
		c := mkConfig(local, nil)
		// Need a valid Config with raw JSON for build.json serialization.
		base := fixtureConfig(t, local)
		base.kitDir = kitDir
		base.SizeBytes = c.SizeBytes
		base.CopyInventory = c.CopyInventory
		base.CopySHA256 = c.CopySHA256
		base.Payload = c.Payload
		base.Kernel = c.Kernel
		base.KDK = c.KDK
		base.FL = c.FL
		base.ESP = c.ESP
		base.Donors = c.Donors
		base.Hardware = c.Hardware
		base.Finish = c.Finish

		b, w := worldBuild(t, base)
		b.BaseCacheDir = cacheDir
		if *sharedVolumes != nil {
			w.volumes = *sharedVolumes
			w.grouped = true
			w.systemCopied = true
			w.esp = *sharedESP
		}
		var ran []string
		b.layers = map[string]layerFunc{}
		for _, l := range Layers {
			layerName := l.Name
			b.layers[layerName] = func(a *assembler, ctx context.Context, rep *work.Report) error {
				ran = append(ran, layerName)
				switch layerName {
				case "layout":
					if err := a.target.prepare(ctx, a.cmd); err != nil {
						return err
					}
					if err := partition(ctx, a.cmd, a.target, a.config.Name); err != nil {
						return err
					}
					w.mu.Lock()
					w.volumes = []*fakeVolume{
						{device: "disk71s1", uuid: "SYSTEM-UUID", name: "macOS 27", roles: []string{"System"}},
						{device: "disk71s2", uuid: "DATA-UUID", name: "macOS 27 - Data", roles: []string{"Data"}, group: "DATA-UUID"},
						{device: "disk71s3", uuid: "PREBOOT-UUID", name: "Preboot", roles: []string{"Preboot"}},
						{device: "disk71s4", uuid: "RECOVERY-UUID", name: "Recovery", roles: []string{"Recovery"}},
						{device: "disk71s5", uuid: "VM-UUID", name: "VM", roles: []string{"VM"}},
					}
					w.volumes[0].group = "DATA-UUID"
					w.grouped = true
					w.systemCopied = true
					w.mu.Unlock()
					a.container = "disk71"
					a.group = "DATA-UUID"
					a.setDevice("system", "disk71s1")
					a.setDevice("data", "disk71s2")
					a.setDevice("preboot", "disk71s3")
					a.setDevice("recovery", "disk71s4")
					a.setDevice("vm", "disk71s5")
					a.setDevice("esp", espDevice(a.target))
					a.uuids = map[string]string{
						"system": "SYSTEM-UUID", "data": "DATA-UUID", "preboot": "PREBOOT-UUID", "recovery": "RECOVERY-UUID",
					}
					for _, k := range volumeKeys {
						if err := a.mount(ctx, k); err != nil {
							return err
						}
					}
					uuidsText := "SYSU=SYSTEM-UUID\nDATU=DATA-UUID\nPBU=PREBOOT-UUID\nRCU=RECOVERY-UUID\nGRP=DATA-UUID\nNAME='macOS 27'\n"
					must(t, os.WriteFile(filepath.Join(a.work, "uuids.env"), []byte(uuidsText), 0o644))
					must(t, os.WriteFile(filepath.Join(a.work, "set-id.json"), []byte(`{}`), 0o644))
					must(t, os.WriteFile(filepath.Join(a.work, firmlinksFile), []byte("/Library\tLibrary\n"), 0o644))
				case "hardware":
					// Snapshot current fake volumes for the second run's mock world.
					w.mu.Lock()
					*sharedVolumes = w.volumes
					*sharedESP = w.esp
					w.mu.Unlock()
				}
				for _, it := range a.items[layerName] {
					if err := a.step(ctx, it.step, func(context.Context, *work.Report) error { return nil }); err != nil {
						return err
					}
				}
				return nil
			}
		}
		return b, w, &ran
	}

	var sharedVolumes []*fakeVolume
	var sharedESP string

	// Run 1: cold MISS -> runs all 12 layers, cleanly unmounts & detaches after hardware, saves base cache, re-adopts, finishes.
	local1 := filepath.Join(t.TempDir(), "local1")
	b1, _, ran1 := makeRunnerAndBuild(local1, &sharedVolumes, &sharedESP)
	must(t, began(t, b1))

	rec1 := readRecord(t, b1.Config)
	if rec1.Str("status") != "assembled" {
		t.Fatalf("run 1 status = %q, want assembled", rec1.Str("status"))
	}
	if !slices.Contains(*ran1, "layout") || !slices.Contains(*ran1, "hardware") || !slices.Contains(*ran1, "recipes") {
		t.Fatalf("run 1 ran unexpected layers: %v", *ran1)
	}
	// Verify cache entry exists and has meta.json + target.img + uuids.env + set-id.json + firmlinks.
	entries, err := os.ReadDir(cacheDir)
	must(t, err)
	if len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), "base-") {
		t.Fatalf("expected 1 base-* cache entry, got %v", entries)
	}
	entryDir := filepath.Join(cacheDir, entries[0].Name())
	for _, fn := range []string{"meta.json", "target.img", "uuids.env", "set-id.json", firmlinksFile} {
		if _, err := os.Stat(filepath.Join(entryDir, fn)); err != nil {
			t.Fatalf("cache entry missing %s: %v", fn, err)
		}
	}

	// Run 2: warm HIT -> clones target.img, skips layout..hardware, runs only recipes..efi-bundle!
	local2 := filepath.Join(t.TempDir(), "local2")
	b2, _, ran2 := makeRunnerAndBuild(local2, &sharedVolumes, &sharedESP)
	must(t, began(t, b2))

	rec2 := readRecord(t, b2.Config)
	if rec2.Str("status") != "assembled" {
		t.Fatalf("run 2 status = %q, want assembled", rec2.Str("status"))
	}
	for _, skipped := range []string{"layout", "golden-system", "group-volumes", "golden-finalize", "boot-and-esp", "hardware"} {
		if slices.Contains(*ran2, skipped) {
			t.Fatalf("run 2 should have skipped %s on cache hit, ran: %v", skipped, *ran2)
		}
	}
	if !slices.Equal(*ran2, []string{"recipes", "cache-build", "cache-install", "snapshot", "posts", "efi-bundle"}) {
		t.Fatalf("run 2 ran %v, want recipes..efi-bundle", *ran2)
	}
	// Verify build.json records reused=true for layout..hardware.
	reusedCount := 0
	for _, s := range rec2.List("steps") {
		row := s.(*pyjson.Object)
		if r, _ := row.Get("reused").(bool); r {
			reusedCount++
		}
	}
	if reusedCount != baseCacheResumeLayer {
		t.Fatalf("expected %d reused base steps in build.json, got %d", baseCacheResumeLayer, reusedCount)
	}

	// Run 3: corrupt cache entry (bad meta.json) -> falls back gracefully to cold build!
	must(t, os.WriteFile(filepath.Join(entryDir, "meta.json"), []byte("{corrupt"), 0o644))
	local3 := filepath.Join(t.TempDir(), "local3")
	var freshVolumes []*fakeVolume
	var freshESP string
	b3, _, ran3 := makeRunnerAndBuild(local3, &freshVolumes, &freshESP)
	must(t, began(t, b3))
	if readRecord(t, b3.Config).Str("status") != "assembled" {
		t.Fatal("run 3 should have fallen back cleanly to cold build")
	}
	if !slices.Contains(*ran3, "layout") || !slices.Contains(*ran3, "hardware") {
		t.Fatalf("run 3 did not fall back to cold build; ran: %v", *ran3)
	}
}

func TestPruneBaseCacheKeepsNewestTwo(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	names := []string{"base-old1", "base-old2", "base-recent", "base-current"}
	for i, n := range names {
		p := filepath.Join(dir, n)
		must(t, os.Mkdir(p, 0o755))
		mt := now.Add(time.Duration(i) * time.Minute)
		must(t, os.Chtimes(p, mt, mt))
	}
	pruneBaseCache(dir, "base-current", 2)
	var kept []string
	entries, err := os.ReadDir(dir)
	must(t, err)
	for _, e := range entries {
		kept = append(kept, e.Name())
	}
	slices.Sort(kept)
	if !slices.Equal(kept, []string{"base-current", "base-recent"}) {
		t.Fatalf("pruneBaseCache kept %v, want [base-current base-recent]", kept)
	}
}
