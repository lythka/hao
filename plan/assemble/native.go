package assemble

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/work"
	diskimg "github.com/lythka/hao/disk/image"
	"github.com/lythka/hao/plan/detect"
	"github.com/lythka/hao/plan/schema3"
	"github.com/lythka/hao/plan/sys"
)

// cacheRecipe is the recipe whose turn the cryptex step waits for when the set has it: the rebuild reads the System
// files of every recipe before it.
const cacheRecipe = "golden-gate-shared-cache-install"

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

func (a *assembler) hasNativeHook(recipe string) bool {
	return producer.Default().HasHook(recipe)
}

func (a *assembler) hasNativePost(recipe string) bool {
	return producer.Default().HasPost(recipe)
}

func isKernelLinkHook(recipe string) bool {
	op, ok := producer.Default().HookOp(recipe)
	return ok && op == producer.OpKernelLink
}

func isUserspaceHook(recipe string) bool {
	op, ok := producer.Default().HookOp(recipe)
	return ok && op == producer.OpCryptexSeal && recipe != cacheRecipe
}

func (a *assembler) runNativeHook(ctx context.Context, rep *work.Report, it item) error {
	if op, ok := producer.Default().HookOp(it.recipe); ok {
		if p, found := producer.Default().Get(op); found && p.Spec().Pure {
			return a.runPureOp(ctx, rep, op, p.Spec(), it, nil)
		}
	}
	if isUserspaceHook(it.recipe) {
		if err := a.applyUserspaceFiles(ctx, it); err != nil {
			return err
		}
	}
	hc, err := a.buildHookContext(ctx, "", it, nil)
	if err != nil {
		return err
	}
	res, err := producer.Default().RunHook(ctx, it.recipe, producer.Request{
		Report:   rep,
		Say:      a.cmd.say,
		Settings: hc,
	})
	for _, line := range res.Lines {
		a.cmd.say(line)
	}
	if err != nil {
		return err
	}
	return a.recordProducerDelta(ctx, res.Delta, it.recipe)
}

func (a *assembler) runNativePost(ctx context.Context, rep *work.Report, it item, env map[string]string) error {
	if op, ok := producer.Default().PostOp(it.recipe); ok {
		if p, found := producer.Default().Get(op); found && p.Spec().Pure {
			return a.runPureOp(ctx, rep, op, p.Spec(), it, env)
		}
	}
	hc, err := a.buildHookContext(ctx, "", it, env)
	if err != nil {
		return err
	}
	res, err := producer.Default().RunPost(ctx, it.recipe, producer.Request{
		Report:   rep,
		Say:      a.cmd.say,
		Settings: hc,
	})
	for _, line := range res.Lines {
		a.cmd.say(line)
	}
	if err != nil {
		return err
	}
	return a.recordProducerDelta(ctx, res.Delta, it.recipe)
}

func (a *assembler) runOp(ctx context.Context, rep *work.Report, op string, it item, env map[string]string) error {
	if p, found := producer.Default().Get(op); found && p.Spec().Pure {
		return a.runPureOp(ctx, rep, op, p.Spec(), it, env)
	}
	hc, err := a.buildHookContext(ctx, op, it, env)
	if err != nil {
		return err
	}
	res, err := producer.Default().Run(ctx, op, producer.Request{
		Report:   rep,
		Say:      a.cmd.say,
		Settings: hc,
	})
	for _, line := range res.Lines {
		a.cmd.say(line)
	}
	if err != nil {
		return err
	}
	return a.recordProducerDelta(ctx, res.Delta, it.recipe)
}

// runPureOp executes a Pure: true producer strictly through read-only artifact.Views and a
// private StageDir, then hands its returned Delta to disk/image.ApplyDelta (exclusive disk
// ownership of mounted volume mutations).
func (a *assembler) runPureOp(ctx context.Context, rep *work.Report, op string, sp producer.Spec, it item, env map[string]string) error {
	stageBase := a.work
	if stageBase == "" {
		stageBase = os.TempDir()
	}
	stageDir, err := os.MkdirTemp(stageBase, "stage-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageDir)

	views := map[string]artifact.View{}
	var closers []func() error
	defer func() {
		for _, fn := range closers {
			_ = fn()
		}
	}()
	needPristine := false
	for _, name := range sp.Reads {
		switch name {
		case "system", "esp", "data", "preboot", "recovery":
			mnt := a.mounts[name]
			if mnt == "" {
				return fmt.Errorf("pure producer %s: required mount %q is missing", op, name)
			}
			v, verr := diskimg.OpenReadOnlyView(name, mnt)
			if verr != nil {
				return fmt.Errorf("pure producer %s: open view %q: %w", op, name, verr)
			}
			views[name] = v
			closers = append(closers, v.Close)
		case "recipe":
			dir := hookDir(it)
			if dir == "" {
				return fmt.Errorf("pure producer %s: recipe folder is missing", op)
			}
			v, verr := diskimg.OpenReadOnlyView("recipe", dir)
			if verr != nil {
				return fmt.Errorf("pure producer %s: open recipe view: %w", op, verr)
			}
			views["recipe"] = v
			closers = append(closers, v.Close)
		case "native_donor":
			if a.config.Donors["native"] == "" {
				return fmt.Errorf("pure producer %s: kit names no Tahoe native donors", op)
			}
			v, verr := diskimg.OpenReadOnlyView("native_donor", filepath.Join(a.config.Donors["native"], "payload/system"))
			if verr != nil {
				return fmt.Errorf("pure producer %s: open native_donor view: %w", op, verr)
			}
			views["native_donor"] = v
			closers = append(closers, v.Close)
		case "pristine":
			needPristine = true
		}
	}

	execAndApply := func(pctx context.Context) error {
		var settings any
		switch op {
		case producer.OpKernelLink:
			settings = producer.KernelLinkSettings{Group: a.group}
		case producer.OpRuntimeEmbed:
			settings = producer.RuntimeEmbedSettings{Recipe: it.recipe}
		}
		res, rerr := producer.Default().Run(pctx, op, producer.Request{
			Views:    views,
			StageDir: stageDir,
			Report:   rep,
			Say:      a.cmd.say,
			Settings: settings,
		})
		for _, line := range res.Lines {
			a.cmd.say(line)
		}
		if rerr != nil {
			return rerr
		}
		if kp, ok := res.Output.(*producer.KernelLinkPlan); ok {
			if err := a.refreshMount(pctx, "preboot"); err != nil {
				return err
			}
			sysRoot, err := a.root(pctx, "system")
			if err != nil {
				return err
			}
			preRoot, err := a.root(pctx, "preboot")
			if err != nil {
				return err
			}
			if stock, serr := a.schema3Stock(delta.PartSystem); serr == nil && stock != nil && a.deltas != nil {
				a.deltas.AttachStock(stock)
			}
			runTool := func(tctx context.Context, tool string, args ...string) error {
				if filepath.IsAbs(tool) {
					return a.kit(tctx, a.environment, append([]string{tool}, args...)...)
				}
				return a.cmd.run(tctx, append([]string{tool}, args...)...)
			}
			if err := diskimg.ApplyKernelLinkPlan(pctx, stageDir, sysRoot, preRoot, kp, runTool, a.deltas, it.recipe); err != nil {
				return err
			}
			return a.writeDeltas()
		}
		if rp, ok := res.Output.(*producer.RuntimeEmbedPlan); ok {
			if stock, serr := a.schema3Stock(delta.PartSystem); serr == nil && stock != nil && a.deltas != nil {
				a.deltas.AttachStock(stock)
			}
			applyErr := diskimg.ApplyRuntimeEmbedPlan(pctx, stageDir, a.mounts["system"], rp, a.deltas, it.recipe)
			if werr := a.writeDeltas(); werr != nil && applyErr == nil {
				return werr
			}
			return applyErr
		}
		if res.Delta != nil && len(res.Delta.Entries) > 0 {
			volKey := volumeKeyForPart(res.Delta.Part)
			mountPath := a.mounts[volKey]
			if mountPath == "" {
				return fmt.Errorf("pure producer %s: no mount for delta part %q", op, res.Delta.Part)
			}
			if stock, serr := a.schema3Stock(res.Delta.Part); serr == nil && stock != nil && a.deltas != nil {
				a.deltas.AttachStock(stock)
			}
			if err := diskimg.ApplyDelta(pctx, stageDir, mountPath, res.Delta, a.deltas, it.recipe); err != nil {
				return err
			}
			if err := a.writeDeltas(); err != nil {
				return err
			}
			if res.Delta.Part == delta.PartEFI {
				cfgPath := filepath.Join(mountPath, producer.OpenCoreConfigRel)
				if _, serr := os.Stat(cfgPath); serr == nil {
					if err := a.cmd.run(pctx, "plutil", "-lint", cfgPath); err != nil {
						return err
					}
				}
				if err := diskimg.CleanAppleDouble(pctx, mountPath); err != nil {
					return err
				}
			}
		}
		if br, ok := res.Output.(producer.OpenCoreBindRepairsResult); ok {
			if outDir := env["PATCH_OUTPUT_DIR"]; outDir != "" {
				for name, body := range br.Records {
					if err := os.WriteFile(filepath.Join(outDir, name), body, 0o644); err != nil {
						return err
					}
				}
			}
			_, targetData, err := readTargetInfo(env)
			if err != nil {
				return err
			}
			espView, err := diskimg.OpenReadOnlyView("esp", a.mounts["esp"])
			if err != nil {
				return err
			}
			defer espView.Close()
			reasonsView, err := diskimg.OpenReadOnlyView("reasons", filepath.Join(hookDir(it), "src"))
			if err != nil {
				return err
			}
			defer reasonsView.Close()
			if _, err := producer.Default().Run(pctx, producer.OpOpenCoreAudit, producer.Request{
				Views:    map[string]artifact.View{"esp": espView, "reasons": reasonsView},
				Settings: producer.OpenCoreAuditSettings{TargetData: targetData},
			}); err != nil {
				return err
			}
		}
		return nil
	}

	if needPristine {
		return a.withPristine(ctx, it, func(pristine *os.Root) error {
			views["pristine"] = artifact.WrapRoot("pristine", pristine)
			return execAndApply(ctx)
		})
	}
	return execAndApply(ctx)
}

func volumeKeyForPart(part delta.Part) string {
	switch part {
	case delta.PartEFI:
		return "esp"
	case delta.PartData:
		return "data"
	case delta.PartPreboot:
		return "preboot"
	case delta.PartRecovery:
		return "recovery"
	case delta.PartSystem, delta.PartKernel, delta.PartCryptex:
		return "system"
	default:
		return ""
	}
}

// recordProducerDelta records every path explicitly declared in a producer's returned Result.Delta
// into the assemble delta ledger by inspecting the actual on-disk file/symlink at the target mount.
// Undeclared filesystem mutations remain absent from the ledger and are still caught by verifyStageCheckpoint.
func (a *assembler) recordProducerDelta(ctx context.Context, d *delta.Delta, recipe string) error {
	if d == nil || len(d.Entries) == 0 || a.deltas == nil {
		return nil
	}
	volKey := volumeKeyForPart(d.Part)
	mountPath := a.mounts[volKey]
	if mountPath == "" {
		return nil
	}
	if stock, err := a.schema3Stock(d.Part); err == nil && stock != nil {
		a.deltas.AttachStock(stock)
	}
	for _, e := range d.Entries {
		rel := strings.TrimPrefix(filepath.ToSlash(e.Path), "/")
		if rel == "" || rel == "." {
			continue
		}
		patchName := e.Patch
		if patchName == "" {
			patchName = recipe
		}
		reason := e.Reason
		if reason == "" {
			reason = "native producer " + patchName
		}
		status := e.Status
		if status == "" {
			status = delta.StatusTested
		}
		if e.Verb == delta.VerbRemoved {
			if err := a.deltas.RecordRemove(d.Part, rel, patchName, reason, status); err != nil {
				return err
			}
			continue
		}
		full := filepath.Join(mountPath, filepath.FromSlash(rel))
		st, err := os.Lstat(full)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("record producer delta %s (%s): %w", patchName, rel, err)
		}
		if st.IsDir() {
			continue
		}
		rec := delta.Entry{
			Path:   rel,
			Patch:  patchName,
			Status: status,
			Reason: reason,
			Ops:    e.Ops,
			Origin: e.Origin,
		}
		if st.Mode()&os.ModeSymlink != 0 {
			target, rerr := os.Readlink(full)
			if rerr != nil {
				return fmt.Errorf("record producer delta %s (%s): %w", patchName, rel, rerr)
			}
			rec.Kind = delta.KindSymlink
			rec.Target = target
		} else {
			sum, herr := work.HashFile(ctx, nil, full, nil)
			if herr != nil {
				return fmt.Errorf("record producer delta %s (%s): %w", patchName, rel, herr)
			}
			rec.Kind = delta.KindFile
			rec.SHA256 = sum
			rec.Size = st.Size()
			rec.Mode = delta.PermissionMode(st.Mode())
		}
		if err := a.deltas.RecordInstall(d.Part, rec); err != nil {
			return err
		}
	}
	return a.writeDeltas()
}

func (a *assembler) buildHookContext(ctx context.Context, op string, it item, env map[string]string) (producer.HookContext, error) {
	hc := producer.HookContext{
		Recipe:         it.recipe,
		Folder:         hookDir(it),
		SystemPath:     a.mounts["system"],
		PrebootPath:    a.mounts["preboot"],
		DataPath:       a.mounts["data"],
		Group:          a.group,
		WorkDir:        a.work,
		CacheFamilyDir: a.config.CacheFamily,
		RunTool: func(tctx context.Context, tool string, args ...string) error {
			if filepath.IsAbs(tool) {
				return a.kit(tctx, a.environment, append([]string{tool}, args...)...)
			}
			return a.cmd.run(tctx, append([]string{tool}, args...)...)
		},
		RunApple: func(actx context.Context, name string, args ...string) ([]byte, error) {
			if places[filepath.Base(name)] == name {
				name = filepath.Base(name)
			}
			return a.cmd.call(actx, Call{Argv: append([]string{name}, args...), Capture: true})
		},
		CheckPrivate: func(pctx context.Context, path string) (string, error) {
			return detect.OthersCanChange(pctx, engine.System{}, path, 0)
		},
	}

	if a.mounts["system"] != "" {
		if r, err := a.root(ctx, "system"); err == nil {
			hc.SystemRoot = r
		}
	}

	// Refresh mounts needed by kernel link and cryptex steps.
	if op == producer.OpKernelLink || isKernelLinkHook(it.recipe) {
		if err := a.refreshMount(ctx, "preboot"); err != nil {
			return hc, err
		}
		pre, err := a.root(ctx, "preboot")
		if err != nil {
			return hc, err
		}
		hc.PrebootRoot = pre
	}

	if op == producer.OpCryptexSeal || isUserspaceHook(it.recipe) || it.recipe == cacheRecipe {
		hookEnv := a.hookEnvironment(it)
		targetModel, targetData, err := readTargetInfo(hookEnv)
		if err != nil {
			return hc, err
		}
		for _, key := range []string{"preboot", "data"} {
			if err := a.refreshMount(ctx, key); err != nil {
				return hc, err
			}
		}
		pre, err := a.root(ctx, "preboot")
		if err != nil {
			return hc, err
		}
		hc.PrebootPath = a.mounts["preboot"]
		hc.DataPath = a.mounts["data"]
		hc.PrebootRoot = pre
		hc.PrebootDevice = hookEnv["PBU"]
		hc.DataDevice = hookEnv["DATU"]
		hc.DriverKitDir = hookEnv["TAHOE_DRIVERKIT_ARTIFACT"]
		hc.TargetModel = targetModel
		hc.TargetData = targetData
		for _, h := range a.config.Hooks {
			switch {
			case isUserspaceHook(h.Name):
				hc.UserspaceDir = hookPath(h)
			case h.Name == cacheRecipe:
				hc.CacheRecipeDir = hookPath(h)
			}
		}
		if a.build != nil && a.build.BaseCacheDir != "" && a.target != nil && a.target.Kind() == "image" && hc.CacheRecipeDir != "" {
			if dig, derr := a.cryptexKitInputsDigest(hc.UserspaceDir, hc.CacheRecipeDir, hc.DriverKitDir); derr == nil && dig != "" {
				hc.SealedCacheDir = filepath.Join(a.build.BaseCacheDir, "cryptex-v1")
				hc.KitInputsDigest = dig
			}
		}
	}

	if env != nil {
		targetModel, targetData, err := readTargetInfo(env)
		if err != nil {
			return hc, err
		}
		hc.TargetModel = targetModel
		hc.TargetData = targetData
	}

	return hc, nil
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

func readTargetInfo(env map[string]string) (model string, data []byte, err error) {
	model = env["HAO_TARGET_MODEL"]
	if name := env["HAO_TARGET_DATA"]; name != "" {
		if st, serr := os.Stat(name); serr == nil && st.Mode().IsRegular() {
			data, err = os.ReadFile(name)
			if err != nil {
				return model, nil, err
			}
		}
	}
	return model, data, nil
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
		stock, err := a.schema3Stock(delta.PartSystem)
		if err != nil {
			return err
		}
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
