package assemble

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/kit/files"
)

// Layer is one layer of the image: a step of the build with a fixed place.
type Layer struct {
	Name string // golden-image.py's name; build.json and the rules for resuming use it
	Says string // its name for a person
	Why  string
}

// Layers is the fixed order of every image, the same for both targets. The base layers are the same for every set; the
// recipes and posts are the set's, in its order.
var Layers = []Layer{
	{"layout", "Disk layout", "the target (new raw image, or an eligible whole disk): GPT, one APFS container, its System volume"},
	{"golden-system", "macOS 27 System", "the macOS 27 System itself, copied from the build's filesystem.dmg while it is the only volume"},
	{"group-volumes", "Volumes", "Data grouped with System, then Preboot, Recovery and VM volumes; the ESP mounted"},
	{"golden-finalize", "Intel drivers and kernel", "Data template and firmlinks (27's own); Tahoe Extensions + KDK Intel kexts, because 27 " +
		"has no Intel drivers; the Darwin 27 x86_64 kernel file, which the hardware overlay checks; Tahoe native roots " +
		"(x86_64 code 27 lacks)"},
	{"boot-and-esp", "Start-up files and OpenCore", "Tahoe's Intel Preboot and Recovery files, because 27 has none; the generated OpenCore ESP"},
	{"hardware", "Graphics, Wi-Fi, audio", "OCLP's legacy hardware overlay (HD 4000 Metal/OpenGL, wireless, audio) over all of the above"},
	{"recipes", "Fixes", "the set's oclp-hook recipes in set order: darwin27-kernel, golden-gate-userspace, then fixes"},
	{"cache-build", "Shared cache, built", "build and verify the shared cache from prepared target inputs; resumable"},
	{"cache-install", "Shared cache, installed", "install the verified cache and finish the remaining recipes; not resumable"},
	{"snapshot", "Start-up snapshot", "Preboot update, bless and the System snapshot"},
	{"posts", "Settings after the snapshot", "the set's post recipes in set order, System read-only (OpenCore config, dev access)"},
	{"efi-bundle", "OpenCore, exported", "the final ESP exported with a manifest for installation after restore"},
}

// layerFunc does one layer.
type layerFunc func(a *assembler, ctx context.Context, rep *work.Report) error

// layerFuncs is each layer's work, put here by the file that has it.
var layerFuncs = map[string]layerFunc{}

// stepCheckKit is the step before the first layer: the kit is what was staged.
const stepCheckKit work.StepID = "check-kit"

// RunnerOnly are what only the runner decides (the target, the stores the recipes reuse): they reach a recipe from the
// configuration and never from the environment this program was started in.
var RunnerOnly = []string{"GOLDEN_CRYPTEX_CACHE", "HAO_CACHE_FAMILY_STORE", "HAO_CACHE_PHASE", "HAO_TARGET_MODEL", "HAO_TARGET_DATA"}

// Build is one run of the assembler.
type Build struct {
	Config *Config
	Runner Runner
	// CheckKit says, before the first write, that every file of the kit equals the list made when it was staged, and that
	// no other account can change it. Rendered kits default to their recorded list. An independently
	// supplied configuration must provide its verifier or explicitly use Unchecked.
	CheckKit func(ctx context.Context, rep *work.Report) error
	// Prior is the failed run to go on from; AfterSnapshot says it failed after its snapshot.
	Prior         *Prior
	AfterSnapshot bool
	// Environ is the environment this program was started in ("K=V"); nil: os.Environ().
	Environ []string
	// Source is the sha256 of this program, for the record; empty: the running program is read.
	Source string
	// Group makes the Data volume in a group with System; nil: diskutil's own -groupWith.
	Group Grouper

	now     func() time.Time
	pause   func(context.Context, time.Duration) error
	machine string
	enter   func(mount, device string) (*os.Root, error)
	layers  map[string]layerFunc
}

// Unchecked is a CheckKit for a kit nobody listed, with the reason, which goes into the log.
func Unchecked(why string) func(context.Context, *work.Report) error {
	return func(_ context.Context, rep *work.Report) error {
		rep.Log(work.Warn, "the kit's files were not compared with a list: "+why)
		return nil
	}
}

// GroupRequest is what a Grouper gets: the container, its System volume, and the Data volume to make.
type GroupRequest struct {
	Container string // disk5
	System    string // disk5s2
	Name      string // "macOS - Data"
}

// Grouper adds the Data volume NAME to the container, unmounted and in one volume group with System. The assembler
// checks the container before and after it; a Grouper only makes the change. It gets a function that runs one of macOS's
// tools, recorded.
type Grouper func(ctx context.Context, tool func(ctx context.Context, argv ...string) error, q GroupRequest) error

// defaultGroup is set by the file that has diskutil's way of grouping.
var defaultGroup Grouper

// item is one recipe step of a layer: a recipe's overlay, its target step, or a post.
type item struct {
	step   string // "overlay NAME", "recipe NAME", "recipe NAME build", "post NAME"
	recipe string
	kind   string // overlay, recipe, post
	script string
	folder string
	phase  string // of the cache rebuild: build, install
}

// assembler is a run in progress.
type assembler struct {
	checkKit func(context.Context, *work.Report) error
	build    *Build
	config   *Config
	run      *work.Run
	cmd      *commands
	target   Target
	work     string

	mounts      map[string]string
	devices     map[string]string
	deviceOrder []string
	uuids       map[string]string
	roots       map[string]*os.Root
	mounted     []string
	container   string
	group       string
	environment map[string]string

	steps          []*object
	owners         map[string]*object
	ownersOrder    []string
	manifests      *object
	overlays       map[string]*object // the overlay plan's steps by recipe; nil without a plan
	finish         []string
	after          bool            // going on after the snapshot
	kept           map[string]bool // post steps a failed run completed: not run again
	snapshotRecord any
	resumed        *object
	started        string
	items          map[string][]item
	cachePhase     string // the cache rebuild's phase that ran last: the recipes after it run in its environment
}

var volumeKeys = []string{"system", "data", "preboot", "recovery", "esp"}

func (b *Build) defaults() {
	if b.now == nil {
		b.now = time.Now
	}
	if b.pause == nil {
		b.pause = sleep
	}
	if b.machine == "" {
		b.machine = map[string]string{"amd64": "x86_64"}[runtime.GOARCH]
		if b.machine == "" {
			b.machine = runtime.GOARCH
		}
	}
	if b.enter == nil {
		b.enter = enterVolume
	}
	if b.layers == nil {
		b.layers = layerFuncs
	}
	if b.Group == nil {
		b.Group = defaultGroup
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-time.After(d):
		return nil
	}
}

// prepare checks everything that can be checked before anything is touched, and returns the run and the layer it starts at.
func (b *Build) prepare() (*assembler, int, error) {
	b.defaults()
	if b.Config == nil || b.Runner == nil {
		return nil, 0, errors.New("a fault in hao: a build without a configuration or a runner")
	}
	check := b.CheckKit
	if check == nil && b.Config.kitDir != "" {
		check = files.CheckKit(b.Config.kitDir, true)
	}
	if check == nil {
		return nil, 0, errors.New("a fault in hao: nobody said how the kit's files are checked")
	}
	if b.AfterSnapshot && b.Prior == nil {
		return nil, 0, errors.New("going on after the snapshot needs the failed run")
	}
	config, start := b.Config, 0
	if b.Prior != nil {
		var err error
		if start, err = ResumePoint(config, b.Prior, b.AfterSnapshot); err != nil {
			return nil, 0, err
		}
		if config.Image != "" { // the failed run's image is the one to go on with
			config = config.with("image", b.Prior.raw.obj("configuration").str("image"))
		}
	}
	target, err := targetFor(config)
	if err != nil {
		return nil, 0, err
	}
	a := &assembler{checkKit: check, build: b, config: config, target: target, work: config.Work, mounts: map[string]string{}, devices: map[string]string{},
		uuids: map[string]string{}, roots: map[string]*os.Root{}, owners: map[string]*object{}, manifests: newObject(), kept: map[string]bool{},
		after: b.AfterSnapshot}
	for _, k := range volumeKeys {
		a.mounts[k] = filepath.Join(config.Work, "mnt", k)
	}
	if a.finish, err = finishKinds(config); err != nil {
		return nil, 0, err
	}
	if len(a.finish) > 0 && target.Kind() != "image" {
		return nil, 0, errors.New("finish steps are for an image file: an assembly onto a disk finishes there")
	}
	// What the runner decides comes only from the configuration, never from the environment this program was started in.
	environ := b.Environ
	if environ == nil {
		environ = os.Environ()
	}
	a.environment = map[string]string{}
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok && !slices.Contains(RunnerOnly, k) {
			a.environment[k] = v
		}
	}
	for k, v := range config.Environment {
		a.environment[k] = v
	}
	a.environment["OCLP_PYTHON"] = config.Python
	if config.Overlays != nil {
		if a.overlays, err = readOverlayPlan(config.Overlays.Plan); err != nil {
			return nil, 0, err
		}
	}
	if a.items, err = a.recipeItems(); err != nil {
		return nil, 0, err
	}
	if b.AfterSnapshot {
		wanted := map[string]bool{}
		for _, it := range a.items["posts"] {
			wanted[it.step] = true
		}
		for _, row := range b.Prior.steps() {
			if wanted[row.str("name")] && complete(row) {
				a.kept[row.str("name")] = true
			}
		}
	}
	return a, start, nil
}

// Plan is the build's steps for the app: the kit's check, then every layer and, inside its layer, every recipe.
func (b *Build) Plan() (work.Plan, error) {
	a, _, err := b.prepare()
	if err != nil {
		return work.Plan{}, err
	}
	p := work.Plan{Title: "Building macOS 27"}
	p.Steps = append(p.Steps, work.Step{ID: stepCheckKit, Name: "Installation files", Doing: "Checking the installation files"})
	for _, l := range Layers {
		p.Steps = append(p.Steps, work.Step{ID: work.StepID(l.Name), Name: l.Says, About: l.Why})
		for _, it := range a.items[l.Name] {
			p.Steps = append(p.Steps, work.Step{ID: work.StepID(it.step), Name: it.recipe, Doing: it.step})
		}
	}
	return p, nil
}

// Run does the build as a job's work: work.Begin(ctx, plan, build.Run). Whatever happens, it ends with everything
// unmounted that could be unmounted, an image detached, and the record written.
func (b *Build) Run(run *work.Run) (err error) {
	a, start, err := b.prepare()
	if err != nil {
		return refused(err)
	}
	a.run = run
	ctx := run.Context()
	old := unix.Umask(0o022)
	defer unix.Umask(old)
	if err := os.MkdirAll(filepath.Dir(a.work), 0o755); err != nil {
		return refused(err)
	}
	if err := os.Mkdir(a.work, 0o755); err != nil { // a work folder that is there belongs to another run
		return refused(err)
	}
	a.cmd = &commands{runner: b.Runner, work: a.work, now: b.now, say: func(s string) { run.Log(work.Info, s) }}
	a.started = b.now().UTC().Format("2006-01-02T15:04:05.000000+00:00")
	if b.Source == "" {
		b.Source = ownSHA256()
	}
	if b.Prior != nil {
		why := resumable[Layers[start].Name]
		if b.AfterSnapshot {
			why = afterSnapshotWhy
		}
		a.resumed = newObject().set("work", b.Prior.Work).set("step", Layers[start].Name).set("why", why)
	}
	failure := a.layers(ctx, start)
	// Putting things back goes on when the job was stopped, and ends by itself.
	cleanup := a.close(context.WithoutCancel(ctx))
	status, text := "assembled", ""
	if failure != nil {
		status, text = "failed", failure.Error()
	}
	if len(cleanup) > 0 {
		status = "failed"
		if failure == nil {
			failure = errors.New(strings.Join(cleanup, "; "))
		}
	}
	if werr := writeRecord(a.work, a.record(status, text, cleanup)); werr != nil && failure == nil {
		failure = werr
	}
	if failure == nil {
		return nil
	}
	return a.stopped(failure, cleanup)
}

func refused(err error) error {
	return &work.Stop{What: "macOS 27 was not built", Why: err.Error(), Left: "nothing was erased or written", Err: err}
}

// stopped is a failed build in a person's words.
func (a *assembler) stopped(err error, cleanup []string) error {
	var stop *work.Stop
	if errors.As(err, &stop) {
		return err
	}
	left := "everything is unmounted; the record is " + filepath.Join(a.work, "build.json")
	if len(cleanup) > 0 {
		left = "some volumes are still mounted (" + strings.Join(cleanup, "; ") + "); the record is " + filepath.Join(a.work, "build.json")
	}
	what := "macOS 27 was not built"
	if n := len(a.steps); n > 0 && !complete(a.steps[n-1]) {
		what = "building macOS 27 stopped in the step " + a.steps[n-1].str("name")
	}
	do := []string{"Start again from an empty disk."}
	if _, rerr := ResumePoint(a.config, &Prior{Work: a.work, raw: a.record("failed", err.Error(), cleanup)}, false); rerr == nil {
		do = []string{"Start again: hao goes on at this step."}
	}
	return &work.Stop{What: what, Why: err.Error(), Left: left, Do: do, Err: err}
}

// layers runs the kit's check and the layers from START. A resumed run first takes the failed run's disk.
func (a *assembler) layers(ctx context.Context, start int) error {
	b := a.build
	if err := a.run.Step(stepCheckKit, a.checkKit); err != nil {
		return err
	}
	if b.Prior != nil {
		a.cmd.say(fmt.Sprintf("RESUME at %s: the steps before it completed in %s", Layers[start].Name, b.Prior.Work))
		before := map[string]bool{}
		for _, l := range Layers[:start] {
			before[l.Name] = true
		}
		var kept []any
		for _, row := range b.Prior.steps() {
			if before[row.str("name")] {
				a.reuse(row)
			}
		}
		if a.after {
			for _, row := range b.Prior.steps() {
				if a.kept[row.str("name")] {
					a.reuse(row)
					kept = append(kept, row.str("name"))
				}
			}
			if kept == nil {
				kept = []any{}
			}
			a.resumed.set("after_snapshot", true).set("kept", kept)
		}
		// every planned step of the layers that are not run again has an end
		for _, l := range Layers[:start] {
			for _, id := range append([]string{l.Name}, itemSteps(a.items[l.Name])...) {
				if err := a.run.Step(work.StepID(id), func(_ context.Context, rep *work.Report) error { rep.Keep(); return nil }); err != nil {
					return err
				}
			}
		}
		if err := a.adopt(ctx, b.Prior, a.after); err != nil {
			return err
		}
		if a.after {
			how, err := a.checkSnapshot(ctx, b.Prior)
			if err != nil {
				return err
			}
			a.resumed.set("snapshot", how)
		}
	}
	for _, l := range Layers[start:] {
		fn := b.layers[l.Name]
		if fn == nil {
			return fmt.Errorf("a fault in hao: the layer %s is not in this program", l.Name)
		}
		if err := a.step(ctx, l.Name, func(ctx context.Context, rep *work.Report) error { return fn(a, ctx, rep) }); err != nil {
			return err
		}
	}
	return nil
}

func itemSteps(items []item) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.step
	}
	return out
}

func (a *assembler) reuse(row *object) {
	r := clone(row).(*object)
	a.steps = append(a.steps, r.set("reused", true))
}

// step runs FN as the step NAME: a row in the record, and a step of the job. The record is written after it, so a run
// that loses power can be continued where that is safe.
func (a *assembler) step(ctx context.Context, name string, fn func(context.Context, *work.Report) error) error {
	began := a.build.now()
	row := newObject().set("name", name).set("started", float64(began.UnixNano())/1e9)
	a.steps = append(a.steps, row)
	if (name == "cache-build" || name == "cache-install") && a.config.CacheHook != "" {
		// before a step that takes an hour and can be continued: what it needs to be found again is on the disk
		if err := a.checkpoint("assembly interrupted at durable cache checkpoint"); err != nil {
			return err
		}
	}
	if err := a.run.Step(work.StepID(name), fn); err != nil {
		return err
	}
	row.set("seconds", a.build.now().Sub(began).Seconds()).set("complete", true)
	return a.checkpoint("assembly interrupted after step " + name)
}

// checkpoint writes the record as that of a failed run: if this one never writes another, it is one.
func (a *assembler) checkpoint(why string) error {
	for _, name := range []string{"uuids.env", "set-id.json"} {
		if err := syncPath(filepath.Join(a.work, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	r := a.record("failed", why, nil)
	r.del("commands") // the list is long, and only a whole run's is read
	return writeRecord(a.work, r)
}

// unmountLimit is how long one unmount at the end may take: it is not cancelled, so it has to end.
const unmountLimit = 2 * time.Minute

// close unmounts everything in reverse order and gives the target back. It returns what could not be put back.
func (a *assembler) close(ctx context.Context) []string {
	var errs []string
	for _, r := range a.roots {
		r.Close()
	}
	clear(a.roots)
	for _, key := range slices.Backward(slices.Clone(a.mounted)) {
		if _, err := a.cmd.call(ctx, Call{Argv: []string{"diskutil", "unmount", a.mounts[key]}, Limit: unmountLimit}); err != nil {
			errs = append(errs, err.Error())
			continue
		}
		a.unmounted(key)
	}
	if a.target.whole() != "" && len(a.mounted) == 0 {
		if err := a.target.release(ctx, a.cmd); err != nil {
			errs = append(errs, err.Error())
		}
	}
	return errs
}

func (a *assembler) unmounted(key string) {
	a.mounted = slices.DeleteFunc(a.mounted, func(k string) bool { return k == key })
	if r := a.roots[key]; r != nil {
		r.Close()
		delete(a.roots, key)
	}
}

func (a *assembler) setDevice(key, device string) {
	if _, ok := a.devices[key]; !ok {
		a.deviceOrder = append(a.deviceOrder, key)
	}
	a.devices[key] = device
}

// ownSHA256 is the sha256 of the running program.
func ownSHA256() string {
	path, err := os.Executable()
	if err != nil {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// readOverlayPlan reads the overlay plan: for each recipe, whether its files are installed from the overlays and whether
// its target step runs after them.
func readOverlayPlan(path string) (map[string]*object, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("the overlay plan cannot be read: %w", err)
	}
	v, err := decodeJSON(data)
	top, _ := v.(*object)
	if err != nil || top == nil {
		return nil, errors.New("the overlay plan is not JSON")
	}
	plan := map[string]*object{}
	for _, s := range top.list("steps") {
		if row, ok := s.(*object); ok {
			plan[row.str("name")] = row
		}
	}
	return plan, nil
}

// fromOverlays reports whether the overlay plan installs NAME's files instead of running its hook.
func (a *assembler) fromOverlays(name string) bool {
	return len(a.overlays) > 0 && a.overlays[name].str("mode") == "overlay"
}

// thenStep reports whether NAME's target step runs after its overlay files.
func (a *assembler) thenStep(name string) bool {
	if len(a.overlays) == 0 {
		return false
	}
	switch v := a.overlays[name].get("step").(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case *object:
		return v != nil && len(v.keys) > 0
	case []any:
		return len(v) > 0
	}
	return true
}

// cacheHooks splits the set's hooks at the cache rebuild: the recipes before it, itself, and the rest.
func (a *assembler) cacheHooks() (before []Hook, hook *Hook, rest []Hook, err error) {
	hooks, name := a.config.Hooks, a.config.CacheHook
	if name == "" {
		return hooks, nil, nil, nil
	}
	at := -1
	for i, h := range hooks {
		if h.Name == name {
			if at >= 0 {
				return nil, nil, nil, errors.New("cache rebuild hook must appear exactly once")
			}
			at = i
		}
	}
	if at < 0 {
		return nil, nil, nil, errors.New("cache rebuild hook must appear exactly once")
	}
	if at < 2 || (a.fromOverlays(name) && !a.thenStep(name)) {
		return nil, nil, nil, errors.New("cache rebuild must follow source recipes and run its hook")
	}
	return hooks[:at], &hooks[at], hooks[at+1:], nil
}

// recipeItems are the recipe steps of each layer, in set order: what the plan shows and what the layers run are this one
// list. A recipe nothing would install is refused here, before anything is touched.
func (a *assembler) recipeItems() (map[string][]item, error) {
	items := map[string][]item{}
	for _, h := range a.config.Hooks {
		if h.Script == "" && !a.fromOverlays(h.Name) {
			return nil, fmt.Errorf("set entry has no src/kc-hook.sh and the overlay plan does not install it: %s", h.Name)
		}
		if h.Script == "" && a.thenStep(h.Name) {
			return nil, fmt.Errorf("the overlay plan keeps a target step for %s, which has no src/kc-hook.sh", h.Name)
		}
	}
	before, cache, rest, err := a.cacheHooks()
	if err != nil {
		return nil, err
	}
	hooks := func(layer string, list []Hook) {
		for _, h := range list {
			if a.fromOverlays(h.Name) {
				items[layer] = append(items[layer], item{step: "overlay " + h.Name, recipe: h.Name, kind: "overlay"})
				if !a.thenStep(h.Name) {
					continue
				}
			}
			items[layer] = append(items[layer], item{step: "recipe " + h.Name, recipe: h.Name, kind: "recipe", script: h.Script})
		}
	}
	hooks("recipes", before)
	if cache != nil {
		for _, phase := range []string{"build", "install"} {
			items["cache-"+phase] = []item{{step: "recipe " + cache.Name + " " + phase, recipe: cache.Name, kind: "recipe", script: cache.Script, phase: phase}}
		}
		hooks("cache-install", rest)
	}
	for _, p := range a.config.Posts {
		if a.fromOverlays(p.Name) {
			items["posts"] = append(items["posts"], item{step: "overlay " + p.Name, recipe: p.Name, kind: "overlay"})
			if !a.thenStep(p.Name) {
				continue
			}
		}
		if p.Script == "" {
			return nil, fmt.Errorf("post recipe has no apply.sh and the overlay plan does not install it: %s", p.Name)
		}
		items["posts"] = append(items["posts"], item{step: "post " + p.Name, recipe: p.Name, kind: "post", script: p.Script, folder: p.Folder})
	}
	seen := map[string]bool{}
	for _, list := range items {
		for _, it := range list {
			if seen[it.step] {
				return nil, fmt.Errorf("the set names %s twice", it.recipe)
			}
			seen[it.step] = true
		}
	}
	return items, nil
}
