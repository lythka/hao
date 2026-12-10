package install

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/assemble"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/bundle"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/kit/files"
)

// ResumableLayers matches pipeline/stages/golden-image.py RESUMABLE and tools/hao/src/builder.py RESUMABLE.
var ResumableLayers = []string{"boot-and-esp", "hardware", "cache-build", "posts"}

// Options configures a `hao install` run.
type Options struct {
	Top          string
	Kit          string
	Assembly     string
	Profile      string
	Model        string
	Disk         string
	Confirm      string
	Resume       string
	FromBundle   string
	Work         string
	Local        string
	VolGroup     string
	FL           string
	SSDInstall   string
	Sources      []string
	DryRun       bool
	Unproven     bool
	NoRestart    bool
	BuildOnDrive bool

	Host       engine.Host
	Runner     assemble.Runner
	Env        map[string]string
	EUID       func() int
	Now        func() time.Time
	OwnerCheck func(string) (int, error)
	PickDisk   func(drives []engine.Drive, need int64) (string, error)
	AskConfirm func(statement, question, word string) (bool, error)
	WaitKey    func(seconds int) bool
	OnLog      func(level work.Level, text string)
	Report     *work.Report
}

func (o Options) host() engine.Host {
	if o.Host != nil {
		return o.Host
	}
	return engine.System{}
}

func (o Options) runner() assemble.Runner {
	if o.Runner != nil {
		return o.Runner
	}
	return assemble.System{}
}

func (o Options) euid() int {
	if o.EUID != nil {
		return o.EUID()
	}
	return os.Geteuid()
}

func (o Options) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

func (o Options) env() map[string]string {
	if o.Env != nil {
		return o.Env
	}
	m := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	return m
}

func (o Options) stickDir() string {
	if s := o.env()["HAO_STICK"]; s != "" {
		return s
	}
	if o.Kit != "" {
		p := filepath.Dir(o.Kit)
		if existsLstat(filepath.Join(p, "stick.json")) || existsLstat(filepath.Join(p, "manifest.json")) {
			return p
		}
	}
	return ""
}

func (o Options) log(level work.Level, text string) {
	if o.Report != nil {
		o.Report.Log(level, text)
	}
	if o.OnLog != nil {
		o.OnLog(level, text)
	}
}

// PlanResult describes the exact plan a Go install would execute on a kit without modifying disks.
type PlanResult struct {
	Resolved    *Resolved
	Disk        string
	KitDir      string
	BuildSteps  []work.Step
	Layers      []string
	FromBundle  string
	BuildDrive  bool
	ResumeStep  string
	FinishKinds []string
}

// ComputePlan resolves the profile, assembly, and assembler step plan for a kit without erasing or writing anything.
func ComputePlan(ctx context.Context, o Options) (*PlanResult, error) {
	if err := checkConfirmEarly(o.Confirm, "ERASE", "RESUME"); err != nil {
		return nil, err
	}
	res, err := Resolve(ctx, o.host(), ResolveOptions{
		Top:      o.Top,
		Assembly: o.Assembly,
		Profile:  o.Profile,
		Model:    o.Model,
		Unproven: o.Unproven,
		Command:  "install",
	})
	if err != nil {
		return nil, err
	}
	out := &PlanResult{
		Resolved:   res,
		Disk:       engine.Normalize(o.Disk),
		KitDir:     o.Kit,
		FromBundle: o.FromBundle,
		BuildDrive: o.BuildOnDrive,
	}
	if o.Kit != "" {
		kit, err := assemble.ReadKit(o.Kit)
		if err != nil {
			return nil, err
		}
		local := o.Local
		if local == "" {
			local = filepath.Join(os.TempDir(), "hao-plan-local")
		}
		rend := assemble.Rendering{Local: local, NoCryptexCache: true}
		if !o.BuildOnDrive && o.FromBundle == "" {
			disk := out.Disk
			if disk == "" {
				disk = "disk0"
			}
			rend.Disk = disk
			rend.ConfirmDisk = disk
			rend.Policy = engine.Internal
		}
		cfg, err := kit.Render(rend)
		if err != nil {
			return nil, err
		}
		b := &assemble.Build{Config: cfg, Runner: o.runner(), VolGroup: "/usr/local/hao/bin/volgroup"}
		p, err := b.Plan()
		if err != nil {
			return nil, err
		}
		out.BuildSteps = p.Steps
		for _, st := range p.Steps {
			out.Layers = append(out.Layers, string(st.ID))
		}
	}
	return out, nil
}

// Run executes `hao install` with exact refusal rules and exit codes (0, 1, 2, 3, 4, 5).
func Run(ctx context.Context, o Options) error {
	// 1. Early --confirm check before slow stick verification (exit 2).
	if err := checkConfirmEarly(o.Confirm, "ERASE", "RESUME"); err != nil {
		return err
	}

	env := o.env()
	// 2. Verify USB installer integrity BEFORE any disk or planning code runs (exit 4).
	var stickChecked StickCheck
	if o.Kit != "" && !o.DryRun {
		var err error
		stickChecked, err = CheckStick(ctx, o.Report, env["HAO_STICK"], o.Kit, o.Top, o.Now)
		if err != nil {
			return err
		}
	}

	// An image server's image needs no hao files here: in a Recovery the app may be all there is.
	if IsServerImage(o.FromBundle) && !isHaoTree(o.Top) {
		return InstallFromServer(ctx, o, o.FromBundle, nil, slices.Clone(o.Sources))
	}

	// 3. Resolve Mac profile, proof gate (exit 5), assembly, and recipes.
	res, err := Resolve(ctx, o.host(), ResolveOptions{
		Top:      o.Top,
		Assembly: o.Assembly,
		Profile:  o.Profile,
		Model:    o.Model,
		Unproven: o.Unproven,
		Command:  "install",
	})
	if err != nil {
		return err
	}

	// Build protected sources list: never erase the drive holding the kit or stick.
	sources := slices.Clone(o.Sources)
	if o.Kit != "" {
		if abs, aerr := resolvePath(o.Kit); aerr == nil {
			sources = append(sources, abs)
		} else {
			sources = append(sources, o.Kit)
		}
	}
	if stickChecked.StickDir != "" {
		sources = append(sources, stickChecked.StickDir)
	}

	// 4. Dispatch --from-bundle.
	if IsServerImage(o.FromBundle) {
		return InstallFromServer(ctx, o, o.FromBundle, res.Profile, sources)
	}
	if o.FromBundle != "" {
		bundleAbs, err := resolvePath(o.FromBundle)
		if err != nil {
			bundleAbs = o.FromBundle
		}
		return InstallBundle(ctx, o, bundleAbs, res.Profile, sources)
	}

	// 5. Dispatch --build-on-drive.
	if o.BuildOnDrive {
		return runBuildOnDrive(ctx, o, res, stickChecked, sources)
	}

	// 6. Direct install onto internal disk.
	disk := engine.Normalize(o.Disk)
	if disk == "" {
		ds, derr := engine.Drives(ctx, o.host(), engine.Internal, res.SizeBytes, sources...)
		if derr != nil {
			return stopErr(ExitDisk, "internal disks could not be listed", derr.Error(), "nothing was written")
		}
		hasOK := false
		for _, d := range ds {
			if d.Refusal == "" {
				hasOK = true
				break
			}
		}
		if !hasOK {
			return stopErr(ExitDisk, "no internal disk macOS 27 can be installed on",
				fmt.Sprintf("it needs an internal disk of at least %.1f GB", float64(res.SizeBytes)/1e9),
				"nothing was written")
		}
		if o.PickDisk == nil {
			return stopErr(ExitDisk, "no disk named", "", "nothing was written", "name the whole disk: /dev/diskN (diskutil list internal)")
		}
		picked, perr := o.PickDisk(ds, res.SizeBytes)
		if perr != nil {
			return stopErr(ExitFailed, "no disk chosen", perr.Error(), "nothing was written")
		}
		disk = engine.Normalize(picked)
	}

	if why := engine.Refusal(ctx, o.host(), disk, engine.Internal, res.SizeBytes, sources...); why != "" {
		return stopErr(ExitDisk, fmt.Sprintf("/dev/%s may not be erased: %s", disk, why),
			"hao erases only a disk it can tell is the one you mean", "nothing was written to any disk")
	}
	ident, err := engine.IdentityOf(ctx, o.host(), disk)
	if err != nil {
		return stopErr(ExitDisk, fmt.Sprintf("/dev/%s identity could not be read", disk), err.Error(), "nothing was written")
	}

	// Check --resume if given.
	var prior *assemble.Prior
	var resumeStep string
	if o.Resume != "" {
		workDir, err := findResumeWork(o.Resume)
		if err != nil {
			return err
		}
		resumeStep = failedStepInBuildJSON(workDir)
		if !slices.Contains(ResumableLayers, resumeStep) {
			return stopErr(ExitFailed,
				fmt.Sprintf("the install in %s cannot be continued: it stopped at %q", o.Resume, resumeStep),
				"only some steps can run again over what a stopped install left", "nothing was written",
				"run it without --resume: it starts from an empty disk")
		}
		prior, err = assemble.ReadPrior(workDir)
		if err != nil {
			return stopErr(ExitFailed, fmt.Sprintf("the install in %s could not be read", o.Resume), err.Error(), "nothing was written")
		}
	}

	if o.DryRun {
		o.log(work.Info, fmt.Sprintf("dry run: /dev/%s (%s) passed every check; %d recipes planned; nothing was written",
			disk, ident.Media, len(res.PlanSteps)))
		return nil
	}
	if o.Kit == "" {
		return stopErr(ExitFailed, "no kit named", "install assembles the kit the USB installer carries",
			"nothing was written", "name it: hao install /dev/diskN --kit /Volumes/HAO/kit")
	}

	// 7. Reduced-security statement + typed confirmation (ERASE or RESUME).
	stmt, err := SecurityStatement(o.Top)
	if err != nil {
		return err
	}
	label := fmt.Sprintf("%s  %s %.1f GB", disk, ident.Media, float64(ident.Size)/1e9)
	word := "ERASE"
	question := fmt.Sprintf("Install macOS 27 on %s? Everything on it will be erased.", label)
	if prior != nil {
		word = "RESUME"
		question = fmt.Sprintf("Continue the install on %s? The steps it completed are kept.", label)
	}
	if err := confirmAction(o, stmt, question, word); err != nil {
		return err
	}

	// 8. Check Recovery environment (root + SIP unrestricted FS + AMFI relaxed) -> exit 5.
	if err := CheckInstallEnvironment(ctx, o.host(), o.euid(), true); err != nil {
		return err
	}

	// 9. Determine work/local directories and enable ownership on USB drive if needed.
	workDir, localDir := resolveWorkLocal(o)
	if err := os.MkdirAll(filepath.Dir(localDir), 0o755); err != nil {
		return stopErr(ExitFailed, "work folder could not be created", err.Error(), "nothing was erased")
	}
	if _, err := EnsureOwnership(ctx, o.host(), localDir, o.euid(), o.OwnerCheck); err != nil {
		return err
	}
	if prior == nil {
		if err := ensureFreshLocal(localDir); err != nil {
			return err
		}
	}

	// 10. Locate volgroup binary (required unless resuming after group-volumes).
	exe, _ := os.Executable()
	volgroup := FindVolGroup(o.VolGroup, o.Kit, exe, o.euid(), env)
	if volgroup == "" && prior == nil {
		return stopErr(ExitFailed, "this installer has no volgroup helper",
			"grouping macOS 27 System and Data volumes requires the volgroup binary", "nothing was erased",
			"stage volgroup into kit/assembly-source/volgroup or pass --volgroup PATH")
	}

	// 11. Final disk recheck right before assembling/erasing.
	if why := engine.Recheck(ctx, o.host(), disk, ident, engine.Internal, res.SizeBytes, sources...); why != "" {
		return stopErr(ExitDisk, fmt.Sprintf("/dev/%s was not erased: %s", disk, why),
			"", "nothing was written to any disk", "check the disks (diskutil list) and run the command again")
	}

	// 12. Run Go assembler (work/assemble) onto internal disk.
	kit, err := assemble.ReadKit(o.Kit)
	if err != nil {
		return stopErr(ExitIntegrity, "kit could not be read", err.Error(), "nothing was erased")
	}
	checkKit := kitCheckFunc(o.Kit, stickChecked.Checked)
	made, err := runStage(ctx, o, assemble.Staging{
		Kit:      kit,
		Local:    localDir,
		Runner:   o.runner(),
		CheckKit: checkKit,
	})
	if err != nil {
		return err
	}
	cfg, err := kit.Render(assemble.Rendering{
		Local:          made.Dir,
		Disk:           disk,
		ConfirmDisk:    disk,
		Policy:         engine.Internal,
		Identity:       &ident,
		NoCryptexCache: true,
	})
	if err != nil {
		return err
	}
	if err := cfg.WriteConfig(filepath.Join(made.Dir, "config.json")); err != nil {
		return err
	}
	buildCheck := checkKit
	if buildCheck == nil {
		buildCheck = made.CheckKit
	}
	b := &assemble.Build{
		Config:   cfg,
		Runner:   o.runner(),
		Prior:    prior,
		Environ:  made.Environ,
		VolGroup: volgroup,
		CheckKit: buildCheck,
	}
	if err := runBuild(ctx, o, b); err != nil {
		step := failedStepInBuildJSON(filepath.Join(made.Dir, "work"))
		opts := []string{"Start the installer again to retry from an empty disk."}
		if slices.Contains(ResumableLayers, step) {
			opts = append(opts, fmt.Sprintf("Or continue this attempt with --resume %s.", workDir))
		}
		return &ExitError{
			Code: CodeOf(err),
			What: "installation could not finish",
			Why:  "The destination disk is incomplete and cannot start macOS yet.",
			Do:   opts,
			Err:  err,
		}
	}

	// 13. Finish (install record + bless startup disk).
	rec := BuildInstallRecord(o.Top, o.stickDir(), o.Kit, disk, res, o.now())
	finish, err := BuildFinishManifest(o.Top, res, rec, nil)
	if err != nil {
		return err
	}
	fl := FindFL(o.FL, o.Kit, exe, o.euid(), env)
	fin := &assemble.Finisher{Runner: o.runner(), Disk: disk, FL: fl}
	blessed, err := runFinish(ctx, o, fin, finish)
	if err != nil {
		return err
	}

	// 14. Restart countdown unless --no-restart or bless failed.
	return finishAndRestart(ctx, o, disk, !o.NoRestart && blessed && finish.Restart)
}

func runBuildOnDrive(ctx context.Context, o Options, res *Resolved, stickChecked StickCheck, sources []string) error {
	if o.Kit == "" {
		return stopErr(ExitFailed, "no kit named", "the build uses the kit on the drive",
			"nothing was written", "name it: hao install --build-on-drive --kit /Volumes/HAO/kit")
	}
	euid := o.euid()
	env := o.env()
	tool := FindSSDInstall(o.SSDInstall, o.stickDir(), euid, env)
	if tool == "" {
		return stopErr(ExitFailed, "this installer has no disk writer",
			"macOS 27 is written to the disk by ssdinstall, which this drive does not carry",
			"nothing was written", "make the drive again with create-installer --with-image")
	}
	kitAbs, err := resolvePath(o.Kit)
	if err != nil {
		kitAbs = o.Kit
	}
	driveDir := filepath.Dir(kitAbs)
	needBytes := buildDriveNeedBytes(res.SizeBytes, res.CacheRebuild)
	freeBytes := freeSpaceBytes(driveDir)
	if freeBytes > 0 && freeBytes < needBytes && o.Resume == "" {
		return stopErr(ExitDisk,
			fmt.Sprintf("this drive has %.0f GB free; building macOS 27 on it needs %.0f GB", float64(freeBytes)/1e9, float64(needBytes)/1e9),
			"", "nothing was written")
	}
	if o.DryRun {
		o.log(work.Info, "dry run: build-on-drive checks passed; nothing was written")
		return nil
	}
	if err := CheckInstallEnvironment(ctx, o.host(), euid, false); err != nil {
		return err
	}

	workDir, localDir := resolveWorkLocal(o)
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return err
	}
	if _, err := EnsureOwnership(ctx, o.host(), localDir, euid, o.OwnerCheck); err != nil {
		return err
	}
	if err := ensureFreshLocal(localDir); err != nil {
		return err
	}

	exe, _ := os.Executable()
	volgroup := FindVolGroup(o.VolGroup, o.Kit, exe, euid, env)
	if volgroup == "" {
		return stopErr(ExitFailed, "this installer has no volgroup helper",
			"assembling macOS 27 requires the volgroup binary", "nothing was written to any disk")
	}
	kit, err := assemble.ReadKit(o.Kit)
	if err != nil {
		return err
	}
	checkKit := kitCheckFunc(o.Kit, stickChecked.Checked)
	made, err := runStage(ctx, o, assemble.Staging{Kit: kit, Local: localDir, Runner: o.runner(), CheckKit: checkKit})
	if err != nil {
		return err
	}
	cfg, err := kit.Render(assemble.Rendering{Local: made.Dir, NoCryptexCache: true})
	if err != nil {
		return err
	}
	if err := cfg.WriteConfig(filepath.Join(made.Dir, "config.json")); err != nil {
		return err
	}
	buildCheck := checkKit
	if buildCheck == nil {
		buildCheck = made.CheckKit
	}
	b := &assemble.Build{Config: cfg, Runner: o.runner(), Environ: made.Environ, VolGroup: volgroup, CheckKit: buildCheck}
	if err := runBuild(ctx, o, b); err != nil {
		return err
	}

	imagePath := filepath.Join(made.Dir, "target.img")
	bundleDir := filepath.Join(workDir, "bundle")
	rec := BuildInstallRecord(o.Top, o.stickDir(), o.Kit, "", res, o.now())
	buildFinish := ReadBuildFinish(filepath.Join(made.Dir, "work", "build.json"))
	finish, err := BuildFinishManifest(o.Top, res, rec, buildFinish)
	if err != nil {
		return err
	}
	finishBytes, err := EncodeFinish(finish)
	if err != nil {
		return err
	}
	modelLabel := res.Profile.Model
	if res.GenericStandIn {
		modelLabel = genericFor
	}
	if err := bundle.Write(ctx, o.Report, imagePath, bundleDir, bundle.Options{
		Name:       fmt.Sprintf("macOS 27 %s for %s", res.GoldenBuild, modelLabel),
		Model:      res.Profile.Model,
		MacOSBuild: res.GoldenBuild,
		Finish:     finishBytes,
	}); err != nil {
		return stopErr(ExitFailed, "packaging macOS 27 failed", err.Error(), "nothing was written to any disk")
	}
	if err := bundle.Check(ctx, o.Report, bundleDir); err != nil {
		return stopErr(ExitIntegrity, "the packaged macOS 27 did not check", err.Error(), "nothing was written to any disk")
	}
	_ = os.Remove(imagePath)
	return InstallBundle(ctx, o, bundleDir, res.Profile, sources)
}

func checkConfirmEarly(given string, allowed ...string) error {
	if given == "" {
		return nil
	}
	if !slices.Contains(allowed, given) {
		var opts []string
		for _, w := range allowed {
			opts = append(opts, "--confirm "+w)
		}
		return stopErr(ExitUsage, fmt.Sprintf("--confirm %s is not an answer this command takes", given),
			"", "nothing was written", "give "+strings.Join(opts, " or "))
	}
	return nil
}

func confirmAction(o Options, statement, question, word string) error {
	if o.Confirm != "" {
		if o.Confirm != word {
			return stopErr(ExitUsage, fmt.Sprintf("--confirm %s does not match %s", o.Confirm, word), "", "nothing was written")
		}
		o.log(work.Info, statement)
		return nil
	}
	if o.AskConfirm == nil {
		return stopErr(ExitFailed, "not confirmed", "no interactive confirmation available", "nothing was written",
			"pass --confirm "+word)
	}
	ok, err := o.AskConfirm(statement, question, word)
	if err != nil || !ok {
		return stopErr(ExitFailed, "not confirmed", "", "nothing was written")
	}
	return nil
}

func findResumeWork(path string) (string, error) {
	for _, cand := range []string{filepath.Join(path, "local", "work"), path} {
		if isRegularFile(filepath.Join(cand, "build.json")) {
			abs, err := resolvePath(cand)
			if err == nil {
				return abs, nil
			}
			return cand, nil
		}
	}
	return "", stopErr(ExitFailed, fmt.Sprintf("%s is not the folder of a stopped install", path),
		"", "nothing was written", "name the folder the failure panel or its log gives, or start without --resume")
}

func failedStepInBuildJSON(workDir string) string {
	b, err := os.ReadFile(filepath.Join(workDir, "build.json"))
	if err != nil {
		return ""
	}
	var doc struct {
		Steps []struct {
			Name     string `json:"name"`
			Complete bool   `json:"complete"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return ""
	}
	for _, st := range doc.Steps {
		if !st.Complete {
			return st.Name
		}
	}
	return ""
}

func resolveWorkLocal(o Options) (workDir, localDir string) {
	workDir = o.Work
	if workDir == "" {
		base := "."
		if o.Kit != "" {
			if abs, err := resolvePath(o.Kit); err == nil {
				base = filepath.Dir(abs)
			}
		}
		workDir = filepath.Join(base, "hao-install-"+o.now().Format("20060102-150405"))
	}
	if abs, err := filepath.Abs(workDir); err == nil {
		workDir = abs
	}
	if o.Local != "" {
		localDir = o.Local
	} else {
		localDir = filepath.Join(workDir, "local")
	}
	if abs, err := filepath.Abs(localDir); err == nil {
		localDir = abs
	}
	return workDir, localDir
}

func ensureFreshLocal(localDir string) error {
	st, err := os.Lstat(localDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return stopErr(ExitFailed, "work folder could not be checked", err.Error(), "nothing was written to any disk")
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return stopErr(ExitFailed, fmt.Sprintf("nothing was erased: %s is not a new, empty folder", localDir),
			"", "nothing was written to any disk", "remove it or name another work folder")
	}
	ents, err := os.ReadDir(localDir)
	if err != nil || len(ents) > 0 {
		return stopErr(ExitFailed, fmt.Sprintf("nothing was erased: %s is not a new, empty folder", localDir),
			"", "nothing was written to any disk", "remove it or name another work folder")
	}
	return nil
}

func kitCheckFunc(kitDir string, stickAlreadyVerified bool) func(context.Context, *work.Report) error {
	if stickAlreadyVerified {
		// Entire stick (including kit/) was just SHA-256 verified against manifest.json; still check permissions.
		return func(ctx context.Context, _ *work.Report) error {
			return files.OthersCanChange(ctx, kitDir, false)
		}
	}
	return nil // default files.CheckKit verifies kit-files.jsonl
}

func runStage(ctx context.Context, o Options, st assemble.Staging) (*assemble.Local, error) {
	if o.Report != nil {
		return st.Stage(ctx, o.Report)
	}
	var made *assemble.Local
	var serr error
	plan := work.Plan{Title: "Preparing installation files", Steps: []work.Step{{ID: "stage", Name: "Preparing installation files"}}}
	job := work.Begin(ctx, plan, func(r *work.Run) error {
		return r.Step("stage", func(sctx context.Context, rep *work.Report) error {
			made, serr = st.Stage(context.WithoutCancel(sctx), rep)
			return serr
		})
	})
	for batch := range job.Events() {
		for _, ev := range batch {
			if l, ok := ev.(work.Line); ok {
				o.log(l.Level, l.Text)
			}
		}
	}
	if err := job.Wait(); err != nil {
		return nil, err
	}
	return made, nil
}

func runBuild(ctx context.Context, o Options, b *assemble.Build) error {
	plan, err := b.Plan()
	if err != nil {
		return err
	}
	job := work.Begin(ctx, plan, b.Run)
	for batch := range job.Events() {
		for _, ev := range batch {
			switch e := ev.(type) {
			case work.Start:
				o.log(work.Info, "step "+string(e.Step))
			case work.Line:
				o.log(e.Level, e.Text)
			}
		}
	}
	return job.Wait()
}

func buildDriveNeedBytes(imageBytes int64, rebuild bool) int64 {
	// Matches tools/hao/src/space.py build_drive: raw image + packaged bundle + headroom.
	if imageBytes <= 0 {
		imageBytes = 64 * 1_000_000_000
	}
	need := imageBytes + 60*1_000_000_000
	if rebuild {
		need += 55 * 1_000_000_000
	}
	return need
}

func freeSpaceBytes(dir string) int64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0
	}
	return int64(st.Bavail) * int64(st.Bsize)
}

// isHaoTree reports hao's files at TOP: what Resolve reads.
func isHaoTree(top string) bool {
	return top != "" && isRegularFile(filepath.Join(top, "tools", "hao", "data", "names.json")) &&
		isRegularFile(filepath.Join(top, "pipeline", "order.txt"))
}
