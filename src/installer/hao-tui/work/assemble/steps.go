package assemble

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/overlay"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/folders"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/kernel"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/opencore"
)

// A recipe at its turn, in set order. Its files are installed by this program (work/overlay). Its target step is still
// its own script, started exactly as golden-image.py starts it, with the same arguments and the same environment.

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
	// This executable comes from Build, never from the caller's environment.
	delete(env, "HAO_ASSEMBLE_STEP_TOOL")
	if a.build.StepTool != "" && (it.recipe == "golden-gate-userspace" || it.recipe == "golden-gate-shared-cache-install" || it.recipe == "hao-runtime-fold-catalog") {
		env["HAO_ASSEMBLE_STEP_TOOL"] = a.build.StepTool
	}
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

// installOverlay installs RECIPE's declared files from the overlays (work/overlay, in place of the kit's
// golden-overlays.py), onto the volumes this build made and entered, and writes the record of what it did.
func (a *assembler) installOverlay(ctx context.Context, rep *work.Report, recipe string) error {
	record := filepath.Join(a.work, "overlays", recipe+".json")
	if err := os.MkdirAll(filepath.Dir(record), 0o755); err != nil {
		return err
	}
	in := &overlay.Installer{Plan: a.overlays, Volumes: map[string]*overlay.Volume{}, Tool: a.cmd.run}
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
	if step := a.overlays.Step(recipe); step != nil && len(step.Files) > 0 {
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
			fn = func(ctx context.Context, _ *work.Report) error {
				// A relocated kit owns the kernel inputs beside its script. Standalone guest
				// configurations may instead supply an independent external hook.
				if it.recipe == "darwin27-kernel" && a.config.kitDir != "" {
					sys, err := a.root(ctx, "system")
					if err != nil {
						return err
					}
					if err = a.refreshMount(ctx, "preboot"); err != nil {
						return err
					}
					pre, err := a.root(ctx, "preboot")
					if err != nil {
						return err
					}
					h, err := os.OpenRoot(filepath.Dir(it.script))
					if err != nil {
						return err
					}
					defer h.Close()
					return kernel.Link(ctx, sys, pre, h, a.group, func(ctx context.Context, tool string, args ...string) error {
						if filepath.IsAbs(tool) {
							return a.kit(ctx, a.environment, append([]string{tool}, args...)...)
						}
						return a.cmd.run(ctx, append([]string{tool}, args...)...)
					})
				}
				if a.config.kitDir != "" && (it.recipe == "golden-gate-control-center-guards" || it.recipe == "golden-gate-native-identities") {
					return a.programHook(ctx, it)
				}
				return a.kit(ctx, a.hookEnvironment(it), "sh", "-eu", it.script, a.mounts["system"])
			}
		case "post":
			output := filepath.Join(a.work, "post", it.recipe)
			if err := os.MkdirAll(output, 0o755); err != nil {
				return err
			}
			env := maps.Clone(post)
			delete(env, "HAO_ASSEMBLE_STEP_TOOL")
			if it.recipe == "hao-opencore" && a.build.StepTool != "" {
				env["HAO_ASSEMBLE_STEP_TOOL"] = a.build.StepTool
			}
			env["P"], env["PATCH_OUTPUT_DIR"] = it.folder, output
			fn = func(ctx context.Context, rep *work.Report) error {
				if it.recipe == "hao-command" {
					data, err := a.root(ctx, "data")
					if err != nil {
						return err
					}
					return folders.Secure(ctx, rep, data)
				}
				if it.recipe == "golden-gate-live-text-service" || it.recipe == "opencore-mbp92" {
					sys, err := a.root(ctx, "system")
					if err != nil {
						return err
					}
					esp, err := a.root(ctx, "esp")
					if err != nil {
						return err
					}
					if it.recipe == "opencore-mbp92" {
						roots, readErr := os.ReadFile(filepath.Join(it.folder, "src/early-kexts.txt"))
						if readErr != nil {
							return readErr
						}
						err = opencore.EarlyKexts(sys, esp, roots)
					} else {
						err = opencore.LiveText(sys, esp)
					}
					if err != nil {
						return err
					}
					return a.cmd.run(ctx, "plutil", "-lint", filepath.Join(a.mounts["esp"], opencore.Config))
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
func (a *assembler) keepCollections(ctx context.Context) error {
	from := filepath.Join(a.mounts["system"], collections)
	if err := a.cmd.run(ctx, "ditto", filepath.Join(from, "BootKernelExtensions.kc"), filepath.Join(a.work, "BootKernelExtensions.kc")); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(a.work, "kc"), 0o755); err != nil {
		return err
	}
	for _, name := range []string{"BootKernelExtensions.kc", "BootKernelExtensions.kc.elides", "SystemKernelExtensions.kc"} {
		if err := a.cmd.run(ctx, "ditto", filepath.Join(from, name), filepath.Join(a.work, "kc", name)); err != nil {
			return err
		}
	}
	return nil
}

// recipes runs every oclp-hook recipe of the set before the cache rebuild, in set order.
func (a *assembler) recipes(ctx context.Context, _ *work.Report) error {
	// A Spotlight index macOS may have started on the offline System is no image content: it goes before the recipes walk
	// the System (the snapshot drops it again).
	if err := a.cmd.run(ctx, "rm", "-rf", filepath.Join(a.mounts["system"], ".Spotlight-V100")); err != nil {
		return err
	}
	return a.runItems(ctx, "recipes", nil)
}

// posts runs the set's post recipes in set order with the System read-only, then fills the cryptex images' holes and
// writes the manifests.
func (a *assembler) posts(ctx context.Context, rep *work.Report) error {
	if err := a.refreshMount(ctx, "preboot"); err != nil {
		return err
	}
	// post recipes get a read-only System
	if err := a.unmount(ctx, a.mounts["system"]); err != nil {
		return err
	}
	a.unmounted("system")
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
	if err := a.runItems(ctx, "posts", env); err != nil {
		return err
	}
	if err := a.cmd.run(ctx, "rm", "-rf", filepath.Join(a.mounts["data"], ".Spotlight-V100")); err != nil {
		return err
	}
	if err := a.fixOwners(ctx, "posts", []string{"data", "preboot", "recovery"}); err != nil {
		return err
	}
	preboot, err := a.root(ctx, "preboot")
	if err != nil {
		return err
	}
	current := path.Join(a.group, "cryptex1/current")
	if st, err := preboot.Stat(current); err == nil && st.IsDir() { // after the last writer of the cryptex images
		filled, err := a.allocateCryptexImages(ctx, preboot, current, filepath.Join(a.mounts["preboot"], current), -1)
		if err != nil {
			return err
		}
		a.cmd.say("cryptex holes filled " + string(dumps(filled, -1, false)))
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
		if a.manifests, err = writeManifests(declared, system, data, rep.Add); err != nil {
			return err
		}
		a.cmd.say(fmt.Sprintf("manifests for %d recipes in %s", len(a.manifests.keys), manifestsDir))
	}
	return a.cmd.run(ctx, "sync")
}
