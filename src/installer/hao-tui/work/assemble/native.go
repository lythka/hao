package assemble

import (
	"context"
	"os"
	"path/filepath"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/cryptex"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/cryptex/cachefix"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/folders"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/kernel"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/opencore"
)

// The target steps this program does itself, by recipe. A recipe that is not here runs its own script.

// nativeHooks are the steps of oclp-hook recipes, with the System writable.
var nativeHooks = map[string]func(a *assembler, ctx context.Context, rep *work.Report, it item) error{
	"darwin27-kernel":                   (*assembler).linkCollections,
	"golden-gate-userspace":             (*assembler).buildCryptexes,
	"hao-runtime-fold-catalog":          (*assembler).embedRuntime,
	"golden-gate-control-center-guards": (*assembler).guardControlCenter,
	cacheRecipe:                         (*assembler).rebuildCache,
	"golden-gate-native-identities":     (*assembler).listNativeIdentities,
}

// The next three steps decide which re-signed programs macOS treats as Apple's. Each is still its recipe's own script,
// started here unchanged with the mounted System as its one argument and the hooks' environment; what it reads and
// writes is what its patch.json declares. The Go version of a step takes the place of the one call in its function.

// embedRuntime gives each arm64-only program of the System that the payload lists its x86_64 launcher slice in place,
// checks the whole System for launchers that are bound to nothing, and writes usr/lib/hao/install.json, the AOT caches'
// folder and private/var/db/hao. It reads the row hao_runtime_fold_catalog beside its script (inputs/), and writes that
// row's embed/manifest.json.
func (a *assembler) embedRuntime(ctx context.Context, _ *work.Report, it item) error {
	return a.hookScript(ctx, it)
}

// guardControlCenter rebuilds Control Center's program on the System from Apple's original (the row
// golden_gate_userspace beside its script) after embedRuntime gave it its launcher: the arm64e slice with the guards,
// signed again, and the launcher bound to that slice. It writes the program and
// System/Library/CoreServices/golden-gate-control-center-guards.json.
func (a *assembler) guardControlCenter(ctx context.Context, _ *work.Report, it item) error {
	return a.hookScript(ctx, it)
}

// listNativeIdentities scans the finished System, after every overlay file, for the programs hao signed again, copies
// their Apple-signed originals below usr/lib/hao/originals and writes usr/lib/hao/native-identities and
// System/Library/CoreServices/golden-gate-native-identities.json. It reads Apple's originals from the row
// golden_gate_userspace beside its script and from the native donor folder (TAHOE_NATIVE_ARTIFACT).
func (a *assembler) listNativeIdentities(ctx context.Context, _ *work.Report, it item) error {
	return a.hookScript(ctx, it)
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
// HaoExec on the EFI partition, the configuration, and its checks. The kit's Python runs the three scripts that step
// still starts, with the environment the recipe's own script would have.
func (a *assembler) bindRepairs(ctx context.Context, _ *work.Report, it item, env map[string]string) error {
	sys, err := a.root(ctx, "system")
	if err != nil {
		return err
	}
	esp, err := a.root(ctx, "esp")
	if err != nil {
		return err
	}
	var target []byte
	if name := env["HAO_TARGET_DATA"]; name != "" {
		if st, statErr := os.Stat(name); statErr == nil && st.Mode().IsRegular() {
			if target, err = os.ReadFile(name); err != nil {
				return err
			}
		}
	}
	python := env["OCLP_PYTHON"]
	if python == "" {
		python = "/private/var/ssdshare/py/bin/python3.12" // apply.sh's own default, for a kit without one
	}
	run := func(ctx context.Context, stdin []byte, argv ...string) error {
		c := Call{Argv: argv, In: stdin}
		if filepath.IsAbs(argv[0]) {
			c.Env = env
		}
		_, err := a.cmd.call(ctx, c)
		return err
	}
	return opencore.Step{System: sys, ESP: esp, SystemPath: a.mounts["system"], ESPPath: a.mounts["esp"], RecipePath: it.folder,
		Output: env["PATCH_OUTPUT_DIR"], Target: target, Kit: opencore.Kit{Python: python, Run: run}, Say: a.cmd.say}.Apply(ctx)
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
		Kit: func(ctx context.Context, argv ...string) ([]byte, error) {
			return a.cmd.call(ctx, Call{Argv: argv, Env: env, Capture: true})
		},
		Python: env["OCLP_PYTHON"],
		Say:    a.cmd.say,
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
// when the set has the cache recipe, that recipe's. The kit's Python still runs the recipe programs named in
// work/step/cryptex/python.go and the rebuild itself.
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
		DonorTool: env["TAHOE_DONOR_TOOL"], Families: a.config.CacheFamily, Target: target,
		Start: func(ctx context.Context, argv ...string) error { return a.kit(ctx, env, argv...) }}
	for _, h := range a.config.Hooks {
		switch h.Name {
		case "golden-gate-userspace":
			step.Recipe = filepath.Dir(h.Script)
		case cacheRecipe:
			step.Cache = filepath.Dir(h.Script)
		}
	}
	return step, nil
}

// buildCryptexes is golden-gate-userspace's turn: the step's first part, and the images at once when the set has no
// cache recipe to wait for.
func (a *assembler) buildCryptexes(ctx context.Context, rep *work.Report, it item) error {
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
