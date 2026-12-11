package assemble

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/patcher/overlay"
	"github.com/lythka/hao/core/pyjson"
)

// A recipe at its turn, in set order. Its files are installed by this program (work/overlay). Its target step is done
// by this program where native.go has it; any other is still its own script, started exactly as golden-image.py starts
// it, with the same arguments and the same environment.

func init() {
	layerFuncs["recipes"] = (*assembler).recipes
	layerFuncs["cache-build"] = func(a *assembler, ctx context.Context, _ *work.Report) error {
		return a.runItems(ctx, "cache-build", nil)
	}
	layerFuncs["cache-install"] = func(a *assembler, ctx context.Context, _ *work.Report) error {
		return a.runItems(ctx, "cache-install", nil)
	}
	layerFuncs["posts"] = (*assembler).posts
}

// hookEnvironment is what every oclp-hook recipe gets on top of the assembler's environment: the runner-only facts the
// first two need (the donor DriverKit folder and tool) and the native donor folder golden-gate-native-identities reads
// Apple's originals from; the cryptex store, when the kit has one; for the cache rebuild its phase, and for its build
// phase the store of verified families.
func (a *assembler) hookEnvironment(it item) map[string]string {
	c := a.config
	env := maps.Clone(a.environment)
	env["TAHOE_DRIVERKIT_ARTIFACT"] = c.Donors["driverkit"]
	env["TAHOE_DONOR_TOOL"] = c.DonorTool
	env["TAHOE_NATIVE_ARTIFACT"] = c.Donors["native"]
	if it.phase != "" || a.cachePhase != "" {
		// the recipes after the cache rebuild run in its install phase's environment, as golden-image.py runs them
		env["HAO_CACHE_PHASE"] = it.phase
		if it.phase == "" {
			env["HAO_CACHE_PHASE"] = a.cachePhase
		}
		if it.phase == "build" && c.CacheFamily != "" {
			env["HAO_CACHE_FAMILY_STORE"] = c.CacheFamily
		}
	} else if c.CryptexCache != "" {
		// golden-gate-userspace reuses or stores its sealed cryptex images there
		env["GOLDEN_CRYPTEX_CACHE"] = c.CryptexCache
	}
	return env
}

// overlayTool adapts overlay.Installer's full-path Apple tool calls (such as /usr/bin/ditto) to places.
func overlayTool(run func(context.Context, ...string) error) func(context.Context, ...string) error {
	return func(ctx context.Context, argv ...string) error {
		if len(argv) > 0 {
			if base := filepath.Base(argv[0]); places[base] == argv[0] {
				argv = append([]string{base}, argv[1:]...)
			}
		}
		return run(ctx, argv...)
	}
}

// installOverlay installs RECIPE's declared files from the overlays (work/overlay, in place of the kit's
// golden-overlays.py), onto the volumes this build made and entered, and writes the record of what it did.
func (a *assembler) installOverlay(ctx context.Context, rep *work.Report, recipe string) error {
	record := filepath.Join(a.work, "overlays", recipe+".json")
	if err := os.MkdirAll(filepath.Dir(record), 0o755); err != nil {
		return err
	}
	in := &overlay.Installer{Plan: a.overlays, Pack: a.pack, Volumes: map[string]*overlay.Volume{}, Tool: overlayTool(a.cmd.run)}
	for _, key := range []string{overlay.System, overlay.Data, overlay.ESP} {
		if !slices.Contains(a.mounted, key) {
			continue
		}
		root, err := a.root(ctx, key)
		if err != nil {
			return err
		}
		in.Volumes[key] = &overlay.Volume{Root: root, Path: a.mounts[key]}
	}
	if step := a.overlays.Step(recipe); step != nil && slices.ContainsFunc(step.Files, func(f overlay.File) bool { return !f.FromPack() }) {
		files, err := os.OpenRoot(a.config.Overlays.Files)
		if err != nil {
			return fmt.Errorf("the staged files of the recipes cannot be read: %w", err)
		}
		defer files.Close()
		in.Files = &overlay.Volume{Root: files, Path: a.config.Overlays.Files}
	}
	done, err := in.Install(ctx, rep, recipe)
	if err != nil {
		return err
	}
	// the record is root's: never written through a file or link that is there
	if err := os.Remove(record); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := openNew(record)
	if err != nil {
		return err
	}
	if _, err = f.Write(done.JSON()); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := RecordOverlayDelta(a.deltas, a.overlays.Step(recipe), done); err != nil {
		return err
	}
	if err := a.writeDeltas(); err != nil {
		return err
	}
	a.cmd.say(fmt.Sprintf("overlays: %s: %d files from the overlays, %d folders made", recipe, len(done.Files), len(done.Folders)))
	return nil
}

// runItems runs the recipe steps of LAYER in set order. POST is the environment of a post's script; nil for hooks.
func (a *assembler) runItems(ctx context.Context, layer string, post map[string]string) error {
	for _, it := range a.items[layer] {
		if a.kept[it.step] {
			a.cmd.say("kept from the failed run: " + it.step)
			if err := a.run.Step(work.StepID(it.step), func(_ context.Context, rep *work.Report) error { rep.Keep(); return nil }); err != nil {
				return err
			}
			continue
		}
		var fn func(context.Context, *work.Report) error
		switch it.kind {
		case "overlay":
			fn = func(ctx context.Context, rep *work.Report) error { return a.installOverlay(ctx, rep, it.recipe) }
		case "recipe":
			if it.phase != "" {
				a.cachePhase = it.phase
			}
			fn = func(ctx context.Context, rep *work.Report) error {
				// A kit's recipes are the ones this program knows. A configuration that was written by hand may name a
				// script of its own under a recipe's name: it is started as it is, here and for the posts below.
				if native := nativeHooks[it.recipe]; native != nil && a.config.kitDir != "" {
					return native(a, ctx, rep, it)
				}
				return a.hookScript(ctx, it)
			}
		case "aot":
			fn = a.refreshAOT
		case "post":
			output := filepath.Join(a.work, "post", it.recipe)
			if err := os.MkdirAll(output, 0o755); err != nil {
				return err
			}
			env := maps.Clone(post)
			env["P"], env["PATCH_OUTPUT_DIR"] = it.folder, output
			fn = func(ctx context.Context, rep *work.Report) error {
				if native := nativePosts[it.recipe]; native != nil && a.config.kitDir != "" {
					return native(a, ctx, rep, it, env)
				}
				return a.kit(ctx, env, "sh", "-eu", it.script)
			}
		}
		if err := a.step(ctx, it.step, fn); err != nil {
			return err
		}
		if it.kind == "recipe" && it.recipe == "darwin27-kernel" {
			if err := a.keepCollections(ctx); err != nil {
				return err
			}
		}
	}
	return nil
}

const collections = "System/Library/KernelCollections"

// keepCollections keeps the kernel collections exactly as darwin27-kernel linked them, before later recipes: an assembly
// derives the OpenCore kernel repairs from the boot collection, and a kit whose install cannot link them takes all three.
// Plain byte copies are used instead of ditto because System/Library/KernelCollections carries SF_RESTRICTED from
// macOS 27's filesystem.dmg, which SIP refuses to set on a host build Mac's work folder.
func (a *assembler) keepCollections(ctx context.Context) error {
	system, err := a.root(ctx, "system")
	if err != nil {
		return err
	}
	if err := copyPlainFile(ctx, system, path.Join(collections, "BootKernelExtensions.kc"), filepath.Join(a.work, "BootKernelExtensions.kc")); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(a.work, "kc"), 0o755); err != nil {
		return err
	}
	for _, name := range []string{"BootKernelExtensions.kc", "BootKernelExtensions.kc.elides", "SystemKernelExtensions.kc"} {
		if err := copyPlainFile(ctx, system, path.Join(collections, name), filepath.Join(a.work, "kc", name)); err != nil {
			return err
		}
	}
	return nil
}

// copyPlainFile copies REL from ROOT to DST as a plain 0644 file, without BSD flags or extended attributes.
func copyPlainFile(ctx context.Context, root *os.Root, rel, dst string) error {
	in, err := root.Open(rel)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	out, err := openNew(dst)
	if err != nil {
		return err
	}
	_, err = work.Copy(ctx, out, in, nil)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(dst)
	}
	return err
}

// recipes runs every oclp-hook recipe of the set before the cache rebuild, in set order.
func (a *assembler) recipes(ctx context.Context, _ *work.Report) error {
	// A Spotlight index macOS may have started on the offline System is no image content: it goes before the recipes walk
	// the System (the snapshot drops it again).
	if err := a.cmd.run(ctx, "rm", "-rf", filepath.Join(a.mounts["system"], ".Spotlight-V100")); err != nil {
		return err
	}
	if a.config.kitDir != "" {
		return a.runRecipesScheduled(ctx)
	}
	return a.runItems(ctx, "recipes", nil)
}

// runRecipesScheduled schedules disjoint pre-cache recipe steps concurrently via work.Schedule while
// enforcing exact path contracts and whole-System barriers (e.g. hao-runtime legacyStubs walk and
// golden-gate-userspace prespecialization gate).
func (a *assembler) runRecipesScheduled(ctx context.Context) error {
	items := a.items["recipes"]
	if len(items) == 0 {
		return nil
	}
	for _, key := range []string{"system", "data", "preboot"} {
		if slices.Contains(a.mounted, key) {
			if _, err := a.root(ctx, key); err != nil {
				return err
			}
		}
	}
	tasks := a.buildRecipeTasks(items)
	return work.Schedule(ctx, tasks, work.Pool{CPU: max(4, runtime.GOMAXPROCS(0)), DiskIO: 4})
}

func (a *assembler) buildRecipeTasks(items []item) []work.Task {
	lastWriter := map[string]work.StepID{}
	var allPrev []work.StepID
	var lastBarrier work.StepID
	tasks := make([]work.Task, 0, len(items))

	for i, raw := range items {
		it := raw
		id := work.StepID(fmt.Sprintf("rec-%02d:%s", i, it.step))
		var outputs []string
		seenOut := map[string]bool{}
		addOut := func(k string) {
			if !seenOut[k] {
				seenOut[k] = true
				outputs = append(outputs, k)
			}
		}

		barrier := false
		cpu, disk, weight := 1, work.DiskMed, 1.0

		switch it.kind {
		case "overlay":
			if a.overlays != nil {
				if step := a.overlays.Step(it.recipe); step != nil {
					for _, f := range step.Files {
						addOut("path:" + f.Volume + "/" + f.Path)
						if f.Volume == overlay.System && (strings.HasPrefix(f.Path, "System/Library/Extensions/") || strings.HasPrefix(f.Path, "System/Library/Kernels/")) {
							addOut("path:system/extensions")
						}
					}
					if len(step.Files) > 500 {
						cpu, disk, weight = 4, work.DiskHigh, 4.0
					}
				}
			}
			addOut("recipe:" + it.recipe)
		case "recipe":
			addOut("recipe:" + it.recipe)
			switch {
			case it.recipe == "darwin27-kernel":
				addOut("vol:preboot")
				addOut("path:system/extensions")
				addOut("path:system/kc")
				cpu, disk, weight = 4, work.DiskMed, 15.0
			case it.recipe == "golden-gate-userspace":
				// GatePrespecialization inspects System libraries before subsequent wifi/override overlays.
				addOut("vol:preboot")
				barrier = true
				cpu, disk, weight = 2, work.DiskLow, 1.5
			case runtimeRecipes[it.recipe]:
				// Embed walks all of System (legacyStubs), so System must be quiescent across it.
				barrier = true
				cpu, disk, weight = max(4, runtime.GOMAXPROCS(0)), work.DiskHigh, 20.0
			case it.recipe == "golden-gate-control-center-guards":
				addOut("path:system/System/Library/CoreServices/ControlCenter.app/Contents/MacOS/ControlCenter")
				addOut("path:system/System/Library/CoreServices/golden-gate-control-center-guards.json")
				cpu, disk, weight = 2, work.DiskLow, 1.5
			default:
				// Any other hook step conservatively acts as a barrier.
				barrier = true
			}
		default:
			barrier = true
		}

		var after []work.PolicyEdge
		seenAfter := map[work.StepID]bool{}
		addAfter := func(prev work.StepID, reason string) {
			if prev != "" && !seenAfter[prev] {
				seenAfter[prev] = true
				after = append(after, work.PolicyEdge{After: prev, Reason: reason})
			}
		}
		if barrier {
			for _, prev := range allPrev {
				addAfter(prev, "barrier before "+it.step)
			}
		} else {
			if lastBarrier != "" {
				addAfter(lastBarrier, "after barrier "+string(lastBarrier))
			}
			for _, outKey := range outputs {
				if prev, ok := lastWriter[outKey]; ok {
					addAfter(prev, "shared recipe output "+outKey)
				}
			}
		}
		for _, outKey := range outputs {
			lastWriter[outKey] = id
		}
		allPrev = append(allPrev, id)
		if barrier {
			lastBarrier = id
		}

		tasks = append(tasks, work.Task{
			ID: id, Outputs: outputs, After: after, CPU: cpu, Disk: disk, Weight: weight,
			MountState: work.MountSystemRW,
			Run: func(ctx context.Context, _ work.Budget) error {
				return a.runOneItem(ctx, it, nil)
			},
		})
	}
	return tasks
}

// posts runs the set's post recipes in set order with the System read-only, then fills the cryptex images' holes and
// writes the manifests.
func (a *assembler) posts(ctx context.Context, rep *work.Report) error {
	if err := a.refreshMount(ctx, "preboot"); err != nil {
		return err
	}
	// post recipes get a read-only System
	if err := a.unmountVolume(ctx, "system", a.mounts["system"]); err != nil {
		return err
	}
	if err := a.mountSystemReadonly(ctx); err != nil {
		return err
	}
	if a.after {
		info, err := a.cmd.plist(ctx, "diskutil", "info", "-plist", a.devices["system"])
		if err != nil {
			return err
		}
		if writable, ok := info["WritableVolume"].(bool); !ok || writable {
			return fmt.Errorf("the System volume is not read-only for the posts after the snapshot (diskutil WritableVolume %v)", info["WritableVolume"])
		}
	}
	env := maps.Clone(a.environment)
	for variable, key := range map[string]string{"SYS": "system", "DATA": "data", "PRE": "preboot", "REC": "recovery", "ESP": "esp"} {
		env[variable] = a.mounts[key]
	}
	if a.config.kitDir != "" {
		if err := a.runPostsScheduled(ctx, env); err != nil {
			return err
		}
	} else if err := a.runItems(ctx, "posts", env); err != nil {
		return err
	}
	if err := a.cmd.run(ctx, "rm", "-rf", filepath.Join(a.mounts["data"], ".Spotlight-V100")); err != nil {
		return err
	}
	if err := a.fixOwners(ctx, "posts", []string{"data", "preboot", "recovery"}); err != nil {
		return err
	}
	// Allocate Preboot cryptex image holes concurrently with hashing read-only System + Data manifests.
	var tailTasks []work.Task
	preboot, err := a.root(ctx, "preboot")
	if err != nil {
		return err
	}
	current := path.Join(a.group, "cryptex1/current")
	if st, err := preboot.Stat(current); err == nil && st.IsDir() { // after the last writer of the cryptex images
		tailTasks = append(tailTasks, work.Task{
			ID: "posts:allocate-cryptex", Outputs: []string{"vol:preboot-cryptex"}, CPU: 1, Disk: work.DiskHigh, Weight: 3.0,
			MountState: work.MountSystemRO,
			Run: func(ctx context.Context, _ work.Budget) error {
				filled, err := a.allocateCryptexImages(ctx, preboot, current, filepath.Join(a.mounts["preboot"], current), -1)
				if err != nil {
					return err
				}
				a.cmd.say("cryptex holes filled " + string(pyjson.Dumps(filled, -1, false)))
				return nil
			},
		})
	}
	if declared, err := os.ReadFile(a.config.Declared); a.config.Declared != "" && err == nil {
		system, err := a.root(ctx, "system")
		if err != nil {
			return err
		}
		data, err := a.root(ctx, "data")
		if err != nil {
			return err
		}
		tailTasks = append(tailTasks, work.Task{
			ID: "posts:manifests", Outputs: []string{"path:data/manifests"}, CPU: 4, Disk: work.DiskMed, Weight: 3.0,
			MountState: work.MountSystemRO,
			Run: func(ctx context.Context, _ work.Budget) error {
				m, err := writeManifests(ctx, declared, system, data, rep.Add)
				if err != nil {
					return err
				}
				a.manifests = m
				a.cmd.say(fmt.Sprintf("manifests for %d recipes in %s", a.manifests.Len(), manifestsDir))
				return nil
			},
		})
	}
	if len(tailTasks) > 0 {
		if err := work.Schedule(ctx, tailTasks, work.Pool{CPU: max(4, runtime.GOMAXPROCS(0)), DiskIO: 4}); err != nil {
			return err
		}
	}
	return a.cmd.run(ctx, "sync")
}

// runPostsScheduled schedules independent post recipes concurrently via work.Schedule while preserving
// strict set-order chaining for ESP writers and any overlapping Data paths.
func (a *assembler) runPostsScheduled(ctx context.Context, post map[string]string) error {
	items := a.items["posts"]
	if len(items) == 0 {
		return nil
	}
	// Group consecutive overlay + post items for the same recipe into one task unit.
	type unit struct {
		recipe string
		items  []item
		id     work.StepID
	}
	var units []unit
	for _, it := range items {
		if len(units) > 0 && units[len(units)-1].recipe == it.recipe {
			units[len(units)-1].items = append(units[len(units)-1].items, it)
			continue
		}
		units = append(units, unit{recipe: it.recipe, items: []item{it}, id: work.StepID("post-unit:" + it.recipe)})
	}

	// Pre-open mounted volumes once so concurrent post units never race on first-open diskutil checks.
	for _, key := range []string{"system", "data", "esp"} {
		if slices.Contains(a.mounted, key) {
			if _, err := a.root(ctx, key); err != nil {
				return err
			}
		}
	}

	espRecipes := map[string]bool{
		"opencore-mbp92":               true,
		"hao-opencore":                 true,
		"golden-gate-live-text-service": true,
	}
	lastWriter := map[string]work.StepID{}
	tasks := make([]work.Task, 0, len(units))

	for _, u := range units {
		u := u
		var outputs []string
		seenOut := map[string]bool{}
		addOut := func(k string) {
			if !seenOut[k] {
				seenOut[k] = true
				outputs = append(outputs, k)
			}
		}
		if espRecipes[u.recipe] {
			addOut("vol:esp")
		}
		if a.overlays != nil {
			if step := a.overlays.Step(u.recipe); step != nil {
				for _, f := range step.Files {
					if f.Volume == overlay.ESP {
						addOut("vol:esp")
					} else {
						addOut("path:" + f.Volume + "/" + f.Path)
					}
				}
				for _, d := range step.Dirs {
					if d.Volume == overlay.ESP {
						addOut("vol:esp")
					}
				}
			}
		}
		if len(outputs) == 0 {
			addOut("post:" + u.recipe)
		}

		var after []work.PolicyEdge
		seenAfter := map[work.StepID]bool{}
		for _, outKey := range outputs {
			if prev, ok := lastWriter[outKey]; ok && !seenAfter[prev] {
				seenAfter[prev] = true
				after = append(after, work.PolicyEdge{After: prev, Reason: "shared post output " + outKey})
			}
			lastWriter[outKey] = u.id
		}

		tasks = append(tasks, work.Task{
			ID: u.id, Outputs: outputs, After: after, CPU: 1, Disk: work.DiskMed, Weight: 1.5,
			MountState: work.MountSystemRO,
			Run: func(ctx context.Context, _ work.Budget) error {
				for _, it := range u.items {
					if err := a.runOneItem(ctx, it, post); err != nil {
						return err
					}
				}
				return nil
			},
		})
	}
	return work.Schedule(ctx, tasks, work.Pool{CPU: max(4, runtime.GOMAXPROCS(0)), DiskIO: 4})
}

func (a *assembler) runOneItem(ctx context.Context, it item, post map[string]string) error {
	if a.kept[it.step] {
		a.cmd.say("kept from the failed run: " + it.step)
		return a.run.Step(work.StepID(it.step), func(_ context.Context, rep *work.Report) error { rep.Keep(); return nil })
	}
	var fn func(context.Context, *work.Report) error
	switch it.kind {
	case "overlay":
		fn = func(ctx context.Context, rep *work.Report) error { return a.installOverlay(ctx, rep, it.recipe) }
	case "recipe":
		if it.phase != "" {
			a.cachePhase = it.phase
		}
		fn = func(ctx context.Context, rep *work.Report) error {
			if native := nativeHooks[it.recipe]; native != nil && a.config.kitDir != "" {
				return native(a, ctx, rep, it)
			}
			return a.hookScript(ctx, it)
		}
	case "aot":
		fn = a.refreshAOT
	case "post":
		output := filepath.Join(a.work, "post", it.recipe)
		if err := os.MkdirAll(output, 0o755); err != nil {
			return err
		}
		env := maps.Clone(post)
		env["P"], env["PATCH_OUTPUT_DIR"] = it.folder, output
		fn = func(ctx context.Context, rep *work.Report) error {
			if native := nativePosts[it.recipe]; native != nil && a.config.kitDir != "" {
				return native(a, ctx, rep, it, env)
			}
			return a.kit(ctx, env, "sh", "-eu", it.script)
		}
	}
	if err := a.step(ctx, it.step, fn); err != nil {
		return err
	}
	if it.kind == "recipe" && it.recipe == "darwin27-kernel" {
		return a.keepCollections(ctx)
	}
	return nil
}
