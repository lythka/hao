package assemble

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/plan/detect"
	"github.com/lythka/hao/internal/plan/sys"
	"github.com/lythka/hao/internal/engine/delta"
	"github.com/lythka/hao/internal/engine/schema3"
	"github.com/lythka/hao/internal/image/step/controlcenter"
	"github.com/lythka/hao/cryptex/seal"
	"github.com/lythka/hao/cryptex/seal/cachefix"
	"github.com/lythka/hao/internal/image/step/folders"
	"github.com/lythka/hao/internal/image/step/identity"
	"github.com/lythka/hao/internal/image/step/kernel"
	"github.com/lythka/hao/internal/install/efi/opencore"
	hrt "github.com/lythka/hao/internal/image/step/runtime"
)

// The target steps this program does itself, by recipe. A recipe that is not here runs its own script.

// nativeHooks are the steps of oclp-hook recipes, with the System writable.
var nativeHooks = map[string]func(a *assembler, ctx context.Context, rep *work.Report, it item) error{
	"darwin27-kernel":                   (*assembler).linkCollections,
	"golden-gate-userspace":             (*assembler).buildCryptexes,
	"hao-runtime":                       (*assembler).embedRuntime,
	"hao-runtime-fold":                  (*assembler).embedRuntime,
	"hao-runtime-fold-catalog":          (*assembler).embedRuntime,
	"golden-gate-control-center-guards": (*assembler).guardControlCenter,
	cacheRecipe:                         (*assembler).rebuildCache,
	"golden-gate-native-identities":     (*assembler).listNativeIdentities,
}

func hookDir(it item) string {
	if it.folder != "" {
		return it.folder
	}
	return filepath.Dir(it.script)
}

func hookPath(h Hook) string {
	if h.Folder != "" {
		return h.Folder
	}
	return filepath.Dir(h.Script)
}

// embedRuntime is the step of the three hao-runtime recipes (hao-runtime's embed_step.py): each arm64-only program of the
// System that the payload lists gets its x86_64 launcher slice in place, the whole System is checked for launchers that
// are bound to nothing, and usr/lib/hao/install.json, the AOT caches' folder and private/var/db/hao are written. The
// payload is the recipe's row beside its script (inputs/hao_runtime, inputs/hao_runtime_fold, ...).
func (a *assembler) embedRuntime(ctx context.Context, rep *work.Report, it item) error {
	payload := filepath.Join(hookDir(it), "inputs", strings.ReplaceAll(it.recipe, "-", "_"))
	if err := hrt.InstallFiles(ctx, rep, a.mounts["system"], payload); err != nil {
		return err
	}
	done, err := hrt.Embed(ctx, rep, a.mounts["system"], payload)
	if done.Line != "" {
		a.cmd.say(done.Line)
	}
	return err
}

// guardControlCenter rebuilds Control Center's program on the System from Apple's original after embedRuntime gave it
// its launcher: the arm64e slice with the guards, signed again, and the launcher bound to that slice. It writes the
// program and System/Library/CoreServices/golden-gate-control-center-guards.json.
func (a *assembler) guardControlCenter(ctx context.Context, rep *work.Report, it item) error {
	sys, err := a.root(ctx, "system")
	if err != nil {
		return err
	}
	return a.withPristine(ctx, it, func(pristine *os.Root) error {
		done, err := controlcenter.Install(ctx, rep, sys, pristine, "")
		if done != nil {
			for _, line := range done.Lines {
				a.cmd.say(line)
			}
		}
		return err
	})
}

// listNativeIdentities scans the finished System, after every overlay file, for the programs hao signed again, copies
// their Apple-signed originals below usr/lib/hao/originals and writes usr/lib/hao/native-identities and
// System/Library/CoreServices/golden-gate-native-identities.json. The originals come from the pristine System, then
// from the native donors (TAHOE_NATIVE_ARTIFACT/payload/system).
func (a *assembler) listNativeIdentities(ctx context.Context, rep *work.Report, it item) error {
	sys, err := a.root(ctx, "system")
	if err != nil {
		return err
	}
	if a.config.Donors["native"] == "" {
		return errors.New("native-identities: the kit names no Tahoe native donors")
	}
	native, err := os.OpenRoot(filepath.Join(a.config.Donors["native"], "payload/system"))
	if err != nil {
		return fmt.Errorf("native-identities: %w", err)
	}
	defer native.Close()
	return a.withPristine(ctx, it, func(pristine *os.Root) error {
		done, err := identity.Install(ctx, rep, sys, "", pristine, native)
		if done != nil {
			for _, line := range done.Lines {
				a.cmd.say(line)
			}
		}
		return err
	})
}

// withPristine attaches the build's pristine System (filesystem.dmg), preferring the recipe's own staged
// golden_gate_userspace input when present and otherwise using the kit's single shared a.config.Payload copy.
func (a *assembler) withPristine(ctx context.Context, it item, use func(*os.Root) error) error {
	dmg := filepath.Join(hookDir(it), "inputs/golden_gate_userspace/filesystem.dmg")
	if _, err := os.Stat(dmg); errors.Is(err, os.ErrNotExist) && a.config.Payload != "" {
		dmg = filepath.Join(a.config.Payload, "filesystem.dmg")
	}
	return a.attachReadOnly(ctx, dmg, filepath.Join(a.work, it.recipe+"-pristine"), use)
}

// hookScript starts an oclp-hook recipe's own script as golden-image.py starts it.
func (a *assembler) hookScript(ctx context.Context, it item) error {
	return a.kit(ctx, a.hookEnvironment(it), "sh", "-eu", it.script, a.mounts["system"])
}

// nativePosts are the steps of post recipes, with the System read-only. ENV is what the recipe's script would get.
var nativePosts = map[string]func(a *assembler, ctx context.Context, rep *work.Report, it item, env map[string]string) error{
	"hao-command": func(a *assembler, ctx context.Context, rep *work.Report, _ item, _ map[string]string) error {
		data, err := a.root(ctx, "data")
		if err != nil {
			return err
		}
		return folders.Secure(ctx, rep, data)
	},
	"opencore-mbp92": func(a *assembler, ctx context.Context, _ *work.Report, it item, _ map[string]string) error {
		roots, err := os.ReadFile(filepath.Join(it.folder, "src/early-kexts.txt"))
		if err != nil {
			return err
		}
		return a.changeConfig(ctx, func(sys, esp *os.Root) error { return opencore.EarlyKexts(sys, esp, roots) })
	},
	"opencore-generic": func(a *assembler, ctx context.Context, _ *work.Report, it item, _ map[string]string) error {
		ref, err := os.OpenRoot(filepath.Join(it.folder, "inputs/qemu_reference_efi"))
		if err != nil {
			return err
		}
		defer ref.Close()
		return a.changeConfig(ctx, func(_, esp *os.Root) error {
			line, err := opencore.Generic(esp, ref, filepath.Join(it.folder, "inputs/oclp_source"))
			if line != "" {
				a.cmd.say(line)
			}
			return err
		})
	},
	"opencore-user": func(a *assembler, ctx context.Context, _ *work.Report, _ item, _ map[string]string) error {
		return a.changeConfig(ctx, func(_, esp *os.Root) error {
			line, err := opencore.MergeBack(esp)
			if line != "" {
				a.cmd.say(line)
			}
			return err
		})
	},
	"golden-gate-live-text-service": func(a *assembler, ctx context.Context, _ *work.Report, _ item, _ map[string]string) error {
		return a.changeConfig(ctx, opencore.LiveText)
	},
	"hao-opencore": (*assembler).bindRepairs,
}

// linkCollections links the two kernel collections around the Darwin 27 kernel and installs them.
func (a *assembler) linkCollections(ctx context.Context, _ *work.Report, it item) error {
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
	h, err := os.OpenRoot(hookDir(it))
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

// changeConfig makes one change of the OpenCore configuration and has macOS read the result.
func (a *assembler) changeConfig(ctx context.Context, change func(sys, esp *os.Root) error) error {
	sys, err := a.root(ctx, "system")
	if err != nil {
		return err
	}
	esp, err := a.root(ctx, "esp")
	if err != nil {
		return err
	}
	if err := change(sys, esp); err != nil {
		return err
	}
	return a.cmd.run(ctx, "plutil", "-lint", filepath.Join(a.mounts["esp"], opencore.Config))
}

// bindRepairs is hao-opencore's step: the kernel repairs bound to the collection that was just linked, IntelCommpage and
// HaoExec on the EFI partition, the configuration, and its checks.
func (a *assembler) bindRepairs(ctx context.Context, _ *work.Report, it item, env map[string]string) error {
	sys, err := a.root(ctx, "system")
	if err != nil {
		return err
	}
	esp, err := a.root(ctx, "esp")
	if err != nil {
		return err
	}
	target, err := stepTarget(env)
	if err != nil {
		return err
	}
	return opencore.Step{System: sys, ESP: esp, SystemPath: a.mounts["system"], ESPPath: a.mounts["esp"], RecipePath: it.folder,
		Output: env["PATCH_OUTPUT_DIR"], Target: target.Data, Run: a.cmd.run, Say: a.cmd.say}.Apply(ctx)
}

// stepTools are the programs a cryptex step starts: macOS's own tools from their places, and the kit's programs with
// the environment ENV, which is what the recipe's own script would get.
func (a *assembler) stepTools(env map[string]string) cryptex.Tools {
	return cryptex.Tools{
		Apple: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if places[filepath.Base(name)] == name { // the runner knows macOS's tools by their names
				name = filepath.Base(name)
			}
			return a.cmd.call(ctx, Call{Argv: append([]string{name}, args...), Capture: true})
		},
		Say: a.cmd.say,
	}
}

// stepTarget is the Mac the image is made for, as the recipes' scripts get it in their environment.
func stepTarget(env map[string]string) (cachefix.Target, error) {
	target := cachefix.Target{Model: env["HAO_TARGET_MODEL"]}
	if name := env["HAO_TARGET_DATA"]; name != "" {
		if st, err := os.Stat(name); err == nil && st.Mode().IsRegular() {
			data, err := os.ReadFile(name)
			if err != nil {
				return target, err
			}
			target.Data = data
		}
	}
	return target, nil
}

// cacheRecipe is the recipe whose turn the cryptex step waits for when the set has it: the rebuild reads the System
// files of every recipe before it.
const cacheRecipe = "golden-gate-shared-cache-install"

// cryptexStep is the one step that builds the OS and App cryptexes, from golden-gate-userspace's staged folder and,
// when the set has the cache recipe, that recipe's, whose C++ worker rebuilds the shared cache.
func (a *assembler) cryptexStep(ctx context.Context, it item) (*cryptex.Step, error) {
	env := a.hookEnvironment(it)
	target, err := stepTarget(env)
	if err != nil {
		return nil, err
	}
	for _, key := range []string{"preboot", "data"} {
		if err := a.refreshMount(ctx, key); err != nil {
			return nil, err
		}
	}
	pre, err := a.root(ctx, "preboot")
	if err != nil {
		return nil, err
	}
	step := &cryptex.Step{Tools: a.stepTools(env), System: a.mounts["system"], Preboot: a.mounts["preboot"], PrebootRoot: pre,
		PrebootDevice: env["PBU"], Data: a.mounts["data"], DataDevice: env["DATU"], Group: a.group, DriverKit: env["TAHOE_DRIVERKIT_ARTIFACT"],
		Families: a.config.CacheFamily, Target: target,
		CheckPrivate: func(ctx context.Context, path string) (string, error) {
			return detect.OthersCanChange(ctx, engine.System{}, path, 0)
		}}
	for _, h := range a.config.Hooks {
		switch h.Name {
		case "golden-gate-userspace":
			step.Recipe = hookPath(h)
		case cacheRecipe:
			step.Cache = hookPath(h)
		}
	}
	if a.build != nil && a.build.BaseCacheDir != "" && a.target != nil && a.target.Kind() == "image" && step.Cache != "" {
		if dig, derr := a.cryptexKitInputsDigest(step.Recipe, step.Cache, step.DriverKit); derr == nil && dig != "" {
			step.SealedCacheDir = filepath.Join(a.build.BaseCacheDir, "cryptex-v1")
			step.KitInputsDigest = dig
		}
	}
	return step, nil
}

// applyUserspaceFiles applies golden-gate-userspace's System-volume Group 1 installs (display_state_shim,
// corewifi_compat) and edits (CoreWiFiTahoe.dylib, WindowServer, hybridsearchd, launchd.plist) before
// buildCryptexes seals the OS and App cryptexes.
func (a *assembler) applyUserspaceFiles(ctx context.Context, it item) error {
	p := a.schema3Patch(it.recipe)
	if p == nil {
		return nil
	}
	direct := *p
	direct.Late = nil
	direct.Install = nil
	artifacts := map[string]string{}
	inputsDir := filepath.Join(hookDir(it), "inputs")
	for _, ins := range p.Install {
		if row, ok := strings.CutPrefix(ins.From, "artifact:"); ok {
			row, _, _ = strings.Cut(row, "/")
			direct.Install = append(direct.Install, ins)
			if row != "" {
				artifacts[row] = filepath.Join(inputsDir, row)
			}
		}
	}
	direct.Edit = nil
	for _, ed := range p.Edit {
		isDSC := false
		for _, op := range ed.Ops {
			if op.Op == "dsc.replace" {
				isDSC = true
				break
			}
		}
		if !isDSC {
			direct.Edit = append(direct.Edit, ed)
		}
	}
	if len(direct.Install) == 0 && len(direct.Edit) == 0 && len(direct.Mkdir) == 0 && len(direct.Remove) == 0 {
		return nil
	}
	return a.withPristine(ctx, it, func(pristine *os.Root) error {
		donors := map[string]string{
			"apple": pristine.Name(),
		}
		if a.config.Donors["native"] != "" {
			donors["tahoe"] = filepath.Join(a.config.Donors["native"], "payload/system")
		}
		src := &schema3.KitSource{
			Artifacts: artifacts,
			Donors:    donors,
		}
		var dataRoot *os.Root
		if r, err := a.root(ctx, "data"); err == nil {
			dataRoot = r
		}
		stock := a.schema3Stock(delta.PartSystem)
		if stock != nil && a.deltas != nil {
			a.deltas.AttachStock(stock)
		}
		opts := &schema3.ApplyOptions{
			Privileged: os.Geteuid() == 0,
			DataRoot:   dataRoot,
		}
		rep, err := schema3.ApplyToRootWithOptions(ctx, &direct, a.mounts["system"], src, a.deltas, stock, opts)
		if err != nil {
			return err
		}
		if err := a.writeDeltas(); err != nil {
			return err
		}
		a.cmd.say(fmt.Sprintf("schema3: %s: %d installed, %d edited", direct.ID, len(rep.Installed), len(rep.Edited)))
		return nil
	})
}

// buildCryptexes is golden-gate-userspace's turn: the step's first part, and the images at once when the set has no
// cache recipe to wait for.
func (a *assembler) buildCryptexes(ctx context.Context, rep *work.Report, it item) error {
	if err := a.applyUserspaceFiles(ctx, it); err != nil {
		return err
	}
	step, err := a.cryptexStep(ctx, it)
	if err != nil {
		return err
	}
	if err := step.Prepare(ctx); err != nil || step.Cache != "" {
		return err
	}
	return step.Apply(ctx, rep)
}

// rebuildCache is the cache recipe's turn: both images, the OS one with the cache rebuilt from the target's files.
func (a *assembler) rebuildCache(ctx context.Context, rep *work.Report, it item) error {
	step, err := a.cryptexStep(ctx, it)
	if err != nil {
		return err
	}
	return step.Apply(ctx, rep)
}
