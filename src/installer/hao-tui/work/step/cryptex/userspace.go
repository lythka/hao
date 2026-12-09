package cryptex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/cryptex/cachefix"
)

// Userspace is golden-gate-userspace's step: the combined OS cryptex (Golden Gate's SystemOS, RosettaOS's x86_64 cache,
// Tahoe's x86_64 DriverKit cache, the cache repairs, the code identity carrier) and the App cryptex, each with hao's
// launchers for its arm64-only programs, sealed and put on Preboot, and the step's record on the System. It is the
// recipe's install.py with cryptex.py and cryptex_cache.py, which stay the reference.
type Userspace struct {
	Tools
	System        string   // the mounted System volume
	Preboot       string   // the mounted Preboot volume
	PrebootRoot   *os.Root // the same, entered
	PrebootDevice string   // its device, for the owners
	Group         string   // the volume group's folder on Preboot
	Recipe        string   // the recipe's staged folder: its data, the programs still started, build/ and inputs/
	DriverKit     string   // the Tahoe DriverKit donor folder
	DonorTool     string   // the donor tool that installs it
	Store         string   // the share's store of sealed image pairs; empty for none
	Target        cachefix.Target
	Temp          string // where the workspace is made; empty for the system's

	now func() time.Time
	// repairs stands in for repair in a test that has no cache family to repair
	repairs func(ctx context.Context, dyld string, counts *pyjson.Object) error
}

const (
	dyldDir      = "System/Library/dyld"
	driverKitDir = "System/DriverKit/System/Library/dyld"
	coreWiFi     = "System/Library/PrivateFrameworks/CoreWiFi.framework/Versions/A/CoreWiFiTahoe.dylib"
	versionPlist = "System/Library/CoreServices/SystemVersion.plist"
	recordPath   = "System/Library/CoreServices/golden-gate-userspace.json"
	osWorkName   = ".golden-gate-os.dmg"
	appWorkName  = ".golden-gate-app.dmg"
)

// views are the images and folders a step has mounted or made, undone in reverse.
type views struct {
	undo []func() error
}

func (v *views) add(f func() error) { v.undo = append(v.undo, f) }

func (v *views) close() error {
	var err error
	for i := len(v.undo) - 1; i >= 0; i-- {
		err = errors.Join(err, v.undo[i]())
	}
	v.undo = nil
	return err
}

// view attaches IMAGE at a new folder NAME of WORKSPACE. The folder is removed when the image is detached, never
// when a detach failed: a mount point that still shows a volume is not walked or deleted.
func (t *Tools) view(ctx context.Context, v *views, image, workspace, name string, writable bool) (string, error) {
	dir := filepath.Join(workspace, name)
	detach, err := t.attach(ctx, image, dir, writable)
	if err != nil {
		return "", err
	}
	v.add(func() error {
		if err := detach(); err != nil {
			return err
		}
		return os.Remove(dir)
	})
	return dir, nil
}

// Apply does the step.
func (u *Userspace) Apply(ctx context.Context, rep *work.Report) (err error) {
	left := "Nothing on the target was changed."
	defer func() {
		if err != nil {
			var stop *work.Stop
			if !errors.As(err, &stop) {
				err = &work.Stop{What: "the OS and App cryptexes were not installed", Why: err.Error(), Left: left, Err: err,
					Do: []string{"Read the build's log for the tool that failed, then build again: the step starts from the beginning."}}
			}
		}
	}()
	if u.now == nil {
		u.now = time.Now
	}
	if u.Group == "" || strings.ContainsAny(u.Group, "/") || u.Group == "." || u.Group == ".." {
		return errors.New("invalid target volume group")
	}
	payload := filepath.Join(u.Recipe, "inputs/golden_gate_userspace")
	text, err := os.ReadFile(filepath.Join(payload, "userspace.json"))
	if err != nil {
		return err
	}
	decoded, err := pyjson.Decode(text)
	metadata, ok := decoded.(*pyjson.Object)
	if err != nil || !ok {
		return fmt.Errorf("%s is no JSON object", filepath.Join(payload, "userspace.json"))
	}
	var data cachefix.Prespecialization
	if err := readJSON(filepath.Join(u.Recipe, "prespecialization-26B131.json"), &data); err != nil {
		return err
	}
	current := filepath.Join(u.Preboot, u.Group, "cryptex1/current")
	if st, err := os.Stat(current); err != nil || !st.IsDir() {
		return fmt.Errorf("%s: Preboot has no cryptex folder for this volume group", current)
	}
	var store *Store
	if u.Store != "" {
		lines, err := u.builderLines(ctx, u.Target)
		if err != nil {
			return err
		}
		if store, err = OpenStore(u.Store, lines); err != nil {
			return err
		}
		store.say, store.now = u.say, u.now
	}
	// The workspace holds mount points only. It is never cleaned recursively: after a failed unmount that would walk
	// a volume that is still mounted.
	workspace, err := os.MkdirTemp(u.Temp, "golden-gate-")
	if err != nil {
		return err
	}
	var v views
	v.add(func() error { return os.Remove(workspace) })
	defer func() { err = errors.Join(err, v.close()) }()
	goldenOS, err := u.view(ctx, &v, filepath.Join(payload, "os.dmg"), workspace, "golden-os", false)
	if err != nil {
		return err
	}
	rosetta, err := u.view(ctx, &v, filepath.Join(payload, "rosetta.dmg"), workspace, "rosetta", false)
	if err != nil {
		return err
	}
	// copies keep owners only with ownership on; an earlier step or the builder's history is not relied on
	if _, err := u.apple()(ctx, diskutil, "enableOwnership", u.PrebootDevice); err != nil {
		return err
	}
	corewifi := "not installed: the overlays installed no CoreWiFiTahoe.dylib (27.x cached CoreWiFi kept)"
	if st, err := os.Stat(filepath.Join(u.System, coreWiFi)); err == nil && st.Mode().IsRegular() {
		corewifi = "Tahoe CoreWiFi (native donor) as CoreWiFiTahoe.dylib, under the compat library"
	}
	// The cache edits keep Swift prespecialized metadata on only for the overridden images they were made for.
	gate, err := cachefix.GatePrespecialization(u.System, filepath.Join(rosetta, dyldDir), &data)
	if err != nil {
		var refused *cachefix.Refused
		if errors.As(err, &refused) {
			return &work.Stop{What: "the System overrides shared-cache libraries the Swift metadata edits were not made for",
				Why: refused.Text, Left: left, Err: err, Do: []string{"Make the edits again for this set of files, as the message says."}}
		}
		return err
	}
	blocked, err := pyjson.Decode(gate.Blocked)
	if err != nil {
		return fmt.Errorf("prespecialization data: blocked: %w", err)
	}
	prespecialized := pyjson.New().Set("overridden", gate.Overridden).Set("descriptor_slots_dropped", gate.Dropped).
		Set("blocked", blocked).Set("ignored_without_swift", gate.Without).Set("gone_null_slots", gate.Gone)

	left = "Preboot holds the cryptex images it had; the unfinished new ones were removed. The System has no record of this step."
	counts, err := u.images(ctx, rep, store, payload, goldenOS, rosetta, workspace, current)
	if err != nil {
		if errors.Is(err, errPlaced) {
			left = "Preboot may hold the new OS image beside the App image or the clone of the earlier build: the images there are not one set. The System has no record of this step."
		}
		return err
	}
	left = "The new cryptex images are on Preboot. The System's copies of SystemVersion.plist on Preboot or the step's record may be missing."
	version := filepath.Join(u.System, versionPlist)
	for _, rel := range []string{versionPlist, "boot/" + versionPlist, "cryptex1/current/SystemVersion.plist"} {
		target := filepath.Join(u.Preboot, u.Group, rel)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := u.remove(ctx, target); err != nil {
			return err
		}
		if _, err := u.apple()(ctx, "/usr/bin/ditto", version, target); err != nil {
			return err
		}
	}
	metadata.Set("installation_order", "golden-first").
		Set("disabled_jobs", pyjson.New().Set("com.apple.hybridsearchd", []any{"System/Library/LaunchAgents/com.apple.hybridsearchd.plist", "System/Library/xpc/launchd.plist"})).
		Set("corewifi", corewifi).Set("prespecialization", prespecialized).Set("cryptex", counts).
		Set("boot_metadata", "Tahoe Intel bootloader, collection layout and cryptex tickets retained").
		Set("validation", "Built only; full Golden Gate boot and desktop untested")
	record := filepath.Join(u.System, recordPath)
	if err := os.Mkdir(filepath.Dir(record), 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := os.WriteFile(record, append(pyjson.Dumps(metadata, 2, false), '\n'), 0o644); err != nil {
		return err
	}
	if err := os.Chmod(record, 0o644); err != nil {
		return err
	}
	u.say("Installed userspace: %s", strings.TrimSpace(string(pyjson.Dumps(metadata.Get("build"), -1, false))))
	return nil
}

// errPlaced marks a failure after the first new image took its place on Preboot.
var errPlaced = errors.New("the new images were being put in place")

// images makes or reuses the two images, allocates them fully and puts them in place; it returns the cryptex record.
// Until both are complete and checked, Preboot's own images are not touched, and a stop removes what was begun.
func (u *Userspace) images(ctx context.Context, rep *work.Report, store *Store, payload, goldenOS, rosetta, workspace, current string) (counts *pyjson.Object, err error) {
	osWork, appWork := filepath.Join(current, osWorkName), filepath.Join(current, appWorkName)
	discard := func() error {
		end, cancel := context.WithTimeout(context.WithoutCancel(ctx), detachLimit)
		defer cancel()
		return errors.Join(u.remove(end, osWork), u.remove(end, appWork), u.remove(end, builtPath(osWork)))
	}
	// what an earlier run that stopped half way left: the names are this step's own
	if err := discard(); err != nil {
		return nil, err
	}
	placed := false
	defer func() {
		if err != nil && !placed {
			err = errors.Join(err, discard())
		}
	}()
	var app *pyjson.Object
	if store != nil {
		if counts, app, err = store.Restore(ctx, rep, osWork, appWork, payload); err != nil {
			return nil, err
		}
	}
	if counts == nil {
		started := u.now()
		if counts, err = u.buildOS(ctx, rep, osWork, goldenOS, rosetta, workspace); err != nil {
			return nil, err
		}
		if app, err = u.buildApp(ctx, rep, payload, appWork, workspace); err != nil {
			return nil, err
		}
		u.say("cryptex images built in %.1f s", u.now().Sub(started).Seconds())
		if store != nil {
			if err = store.Keep(ctx, rep, osWork, appWork, counts, app); err != nil {
				return nil, err
			}
		}
	}
	// the boot's APFS graft cannot map a hole: both images go to Preboot fully allocated, built or reused
	allocated := pyjson.New()
	for _, image := range [][2]string{{"os.dmg", osWork}, {"app.dmg", appWork}} {
		filled, err := Allocate(ctx, rep, image[1])
		if err != nil {
			return nil, err
		}
		allocated.Set(image[0], filled)
	}
	counts.Set("allocated_bytes", allocated)
	u.say("Combined cryptex: %s", pyjson.Dumps(counts, -1, false))
	if placed, err = install(ctx, u.PrebootRoot, u.Group, "userspace", u.apple()); err != nil {
		if placed {
			err = errors.Join(errPlaced, err)
		}
		return nil, err
	}
	counts.Set("rosetta_cache_alias", "Cryptexes/Rosetta/System/Library/dyld -> ../../../OS/System/Library/dyld")
	counts.Set("app", app)
	return counts, nil
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, v)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// buildOS builds the combined OS cryptex as the new raw image WORK, sealed, and returns its record.
func (u *Userspace) buildOS(ctx context.Context, rep *work.Report, work, goldenOS, rosetta, workspace string) (*pyjson.Object, error) {
	run := u.apple()
	first, err := logicalSize(ctx, goldenOS)
	if err != nil {
		return nil, err
	}
	second, err := logicalSize(ctx, rosetta)
	if err != nil {
		return nil, err
	}
	// a new raw image at the files' logical size; a live container is never resized
	if err := newImage(ctx, work, u.sized(first+second+2<<30), goldenOS, run); err != nil {
		return nil, err
	}
	meta, err := metaOf(goldenOS)
	if err != nil {
		return nil, err
	}
	counts := pyjson.New().Set("added_subtrees", int64(0)).Set("universal_files", int64(0))
	var v views
	mount, err := u.view(ctx, &v, work, workspace, "combined-os", true)
	if err == nil {
		err = u.fillOS(ctx, rep, mount, goldenOS, rosetta, meta, counts)
	}
	if err = errors.Join(err, v.close()); err != nil {
		return nil, err
	}
	sizes, err := u.compact(ctx, work, workspace, meta)
	if err != nil {
		return nil, err
	}
	counts.Set("image_size", pyjson.New().Set("built", sizes.Built).Set("used", sizes.Used).Set("size", sizes.Size))
	line, err := seal(ctx, work, run)
	if err != nil {
		return nil, err
	}
	counts.Set("seal", line).Set("container", "Fresh raw APFS container; Golden Gate SystemOS and RosettaOS files; sealed")
	return counts, nil
}

// fillOS puts the OS cryptex's files into the new volume at MOUNT.
func (u *Userspace) fillOS(ctx context.Context, rep *work.Report, mount, goldenOS, rosetta string, meta rootMeta, counts *pyjson.Object) error {
	run := u.apple()
	if err := copyTree(ctx, goldenOS, mount, run); err != nil {
		return err
	}
	hao := filepath.Join(u.Recipe, "inputs/hao_runtime")
	// hao's launchers for the arm64-only programs of SystemOS (Safari's and WebKit's XPC services), before sealing
	stubs, err := u.embedStubs(ctx, u.Recipe, hao, "OS", mount)
	if err != nil {
		return err
	}
	counts.Set("hao_stubs", stubs)
	m, err := u.mergeRosetta(ctx, rosetta, mount)
	if err != nil {
		return err
	}
	counts.Set("added_subtrees", m.added).Set("universal_files", m.universal)
	// 27.x ships DriverKit only for arm64e: the Tahoe x86_64 DriverKit cache family is added from its donor folder
	said, err := u.Kit(ctx, u.Python, "-I", u.DonorTool, "install-driverkit", "--artifact", u.DriverKit, "--cryptex", mount)
	if err != nil {
		return err
	}
	for line := range strings.Lines(string(said)) {
		u.say("%s", strings.TrimRight(line, "\n"))
	}
	driverkit := []any{}
	if entries, err := os.ReadDir(filepath.Join(mount, driverKitDir)); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), cachefix.Stem) {
				driverkit = append(driverkit, e.Name())
			}
		}
	}
	counts.Set("driverkit_x86_64", driverkit)
	dyld := filepath.Join(mount, dyldDir)
	repairs := u.repairs
	if repairs == nil {
		repairs = func(ctx context.Context, dyld string, counts *pyjson.Object) error {
			return u.repair(ctx, dyld, "", counts)
		}
	}
	if err := repairs(ctx, dyld, counts); err != nil {
		return err
	}
	if err := meta.apply(mount); err != nil {
		return err
	}
	architectures := []any{}
	for _, name := range []string{"arm64e", "x86_64"} {
		if st, err := os.Stat(filepath.Join(dyld, "dyld_shared_cache_"+name)); err == nil && st.Mode().IsRegular() {
			architectures = append(architectures, name)
		}
	}
	counts.Set("cache_architectures", architectures)
	return nil
}

// repair plans every repair of the x86_64 family in DYLD on the family as it is, then makes them file by file, signs
// each file with 4 KiB pages and checks every Swift metadata reference of the result. ARM64E is the folder of the
// arm64e family the Swift repairs read; empty for DYLD itself.
func (u *Userspace) repair(ctx context.Context, dyld, arm64e string, counts *pyjson.Object) error {
	var locators cachefix.Locators
	var gates cachefix.Gates
	var data cachefix.Prespecialization
	for name, v := range map[string]any{"compat-locators.json": &locators, "model-gates.json": &gates, "prespecialization-26B131.json": &data} {
		if err := readJSON(filepath.Join(u.Recipe, name), v); err != nil {
			return err
		}
	}
	all := &cachefix.Plan{}
	x, err := cachefix.OpenX86(dyld)
	if err != nil {
		return err
	}
	defer x.Close()
	planners := []struct {
		key  string
		plan func() (*cachefix.Plan, error)
	}{
		{"legacy_trackpad_v3", func() (*cachefix.Plan, error) { return x.Trackpad(locators) }},
		{"endpoint_security_selectors", func() (*cachefix.Plan, error) { return x.EndpointSecurity(locators) }},
		{"core_routine_console_uid", func() (*cachefix.Plan, error) { return x.CoreRoutine(locators) }},
		{"mps_matrix_initializer", func() (*cachefix.Plan, error) {
			return u.toolPlan(ctx, dyld, filepath.Join(u.Recipe, "build/metal-fixes/metal-fixes"), "mps-plan", "--cache", dyld)
		}},
		{"audio_no_console_notification", func() (*cachefix.Plan, error) {
			return u.toolPlan(ctx, dyld, filepath.Join(u.Recipe, "build/audiomxd-fix/audiomxd-fix"), "plan", "--cache", dyld)
		}},
		// Sidecar, AirPlay to Mac and Continuity Camera: this Mac's entry in their unsupported-model lists is renamed
		{"model_gates", func() (*cachefix.Plan, error) { return x.ModelGates(gates, u.Target) }},
		// Apple's x86_64 cache leaves some Swift conformance type references unadjusted; the arm64e cache names the types
		{"swift_conformance_types", func() (*cachefix.Plan, error) { return cachefix.PlanSwift(dyld, arm64e) }},
	}
	for _, p := range planners {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		plan, err := p.plan()
		if err != nil {
			return fmt.Errorf("%s: %w", p.key, err)
		}
		counts.Set(p.key, reasons(plan))
		all.Merge(plan)
	}
	carrier, record, err := u.carrierPlan(ctx, u.Recipe, dyld, filepath.Join(u.Recipe, "inputs/codeid_carrier"))
	if err != nil {
		return err
	}
	counts.Set("code_identity_carrier", record)
	all.Merge(carrier)
	// Swift prespecialized metadata stays on although files override cache images
	prespecialized, err := cachefix.PlanPrespecialization(dyld, &data)
	if err != nil {
		return err
	}
	overrides := pyjson.New()
	for _, name := range prespecialized.Names() {
		overrides.Set(name, int64(len(prespecialized.Edits(name))))
	}
	counts.Set("prespecialization_overrides", overrides)
	all.Merge(prespecialized)
	x.Close()

	entries, err := os.ReadDir(dyld)
	if err != nil {
		return err
	}
	resigned := []any{}
	for _, e := range entries { // in the order of their names
		name := e.Name()
		if ext := filepath.Ext(name); !strings.HasPrefix(name, cachefix.Stem) || ext == ".map" || ext == ".atlas" || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		if err := context.Cause(ctx); err != nil {
			return err
		}
		path := filepath.Join(dyld, name)
		var st syscall.Stat_t
		if err := syscall.Stat(path, &st); err != nil {
			return err
		}
		if _, err := u.apple()(ctx, chflags, unlocked, path); err != nil {
			return err
		}
		if all.Has(name) {
			if err := cachefix.Apply(path, all.Edits(name)); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		wrote, err := cachefix.Resign(path, all.Has(name))
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if wrote {
			resigned = append(resigned, name)
		}
		if err := syscall.Chflags(path, int(st.Flags)); err != nil {
			return err
		}
	}
	for _, name := range all.Names() {
		if !slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.Name() == name }) {
			return fmt.Errorf("a repair was planned for %s, which the cache family does not have", name)
		}
	}
	counts.Set("resigned_4k", resigned)
	images, totals, issues, err := cachefix.VerifySwift(dyld, "x86_64")
	if err != nil {
		return err
	}
	if len(issues) > 0 {
		return fmt.Errorf("x86_64 cache: %d bad Swift metadata references, first: %s", len(issues), issues[0])
	}
	counts.Set("swift_references_x86_64", pyjson.New().Set("images", int64(images)).Set("types", totals.Types).
		Set("proto", totals.Proto).Set("protos", totals.Protos).Set("bad", int64(0)))
	return nil
}

// buildApp makes the App cryptex (Safari and its agents) as WORK: Apple's image as it is when the hao payload has no
// launchers for it; otherwise a new raw image with the same files and the launchers, sealed.
func (u *Userspace) buildApp(ctx context.Context, rep *work.Report, payload, work, workspace string) (*pyjson.Object, error) {
	hao := filepath.Join(u.Recipe, "inputs/hao_runtime")
	n, err := u.stubEntries(ctx, u.Recipe, hao, "App")
	if err != nil {
		return nil, err
	}
	if n == 0 {
		if err := copyPlain(ctx, rep, filepath.Join(payload, "app.dmg"), work); err != nil {
			return nil, err
		}
		return pyjson.New().Set("image", appleApp).Set("hao_stubs", pyjson.New().Set("embedded", int64(0)).Set("already", int64(0))), nil
	}
	run := u.apple()
	var v views
	var stubs *pyjson.Object
	source, err := u.view(ctx, &v, filepath.Join(payload, "app.dmg"), workspace, "golden-app", false)
	if err == nil {
		err = func() error {
			size, err := logicalSize(ctx, source)
			if err != nil {
				return err
			}
			if err := newImage(ctx, work, u.sized(size+256<<20), source, run); err != nil {
				return err
			}
			meta, err := metaOf(source)
			if err != nil {
				return err
			}
			mount, err := u.view(ctx, &v, work, workspace, "combined-app", true)
			if err != nil {
				return err
			}
			if err := copyTree(ctx, source, mount, run); err != nil {
				return err
			}
			if stubs, err = u.embedStubs(ctx, u.Recipe, hao, "App", mount); err != nil {
				return err
			}
			return meta.apply(mount)
		}()
	}
	if err = errors.Join(err, v.close()); err != nil {
		return nil, err
	}
	line, err := seal(ctx, work, run)
	if err != nil {
		return nil, err
	}
	return pyjson.New().Set("image", "Fresh raw APFS container; AppOS files with hao stubs; sealed").Set("hao_stubs", stubs).Set("seal", line), nil
}
