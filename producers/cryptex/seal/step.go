package cryptex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/lythka/hao/producers/cryptex/rebuild/client"
	"github.com/lythka/hao/producers/cryptex/seal/cachefix"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/pyjson"
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/core/worker"
)

// Step builds the OS and App cryptexes once and puts them on Preboot. The OS cryptex is Golden Gate's SystemOS,
// RosettaOS's Intel-only files, Tahoe's x86_64 DriverKit cache, hao's launchers and the x86_64 shared cache: RosettaOS's
// family with the cache repairs, or, with the cache recipe, the family rebuilt from that repaired one and the target's
// own System files, whose provider files then leave the System.
//
// Prepare is golden-gate-userspace's turn; Apply is the cache recipe's turn, which comes after every recipe whose files
// the rebuild reads, or directly follows Prepare for a set without the cache recipe. The recipes' own install.py,
// cryptex.py, rebuild.py and fold.py stay the reference for what is in the image and for every refusal.
type Step struct {
	Tools
	System        string   // the mounted System volume
	Preboot       string   // the mounted Preboot volume
	PrebootRoot   *os.Root // the same, entered
	PrebootDevice string
	Data          string // the mounted Data volume: the step's workspace is there
	DataDevice    string
	Group         string // the volume group's folder on Preboot
	Recipe        string // golden-gate-userspace's staged folder
	Cache         string // golden-gate-shared-cache-install's staged folder; empty for RosettaOS's repaired cache
	Families      string // a developer build's store of built families; empty for none
	DriverKit       string // the Tahoe DriverKit donor folder
	Target          cachefix.Target
	Temp            string // where the mount points are made; empty for the system's
	Threads         int    // worker threads for native cache rebuild; 0 chooses automatically
	SealedCacheDir  string            // optional content-addressed cache of verified, sealed OS + App cryptex images
	KitInputsDigest string            // optional digest of kit-files.jsonl cryptex/cache/driverkit entries
	ProducerStamps  map[string]string // build-time stamps of contributing Go producers (required for cache reuse)

	now     func() time.Time
	euid    func() int
	machine string
	// CheckPrivate says in words who else could change a folder; empty when nobody can.
	CheckPrivate func(ctx context.Context, path string) (string, error)
	free    func(path string) (int64, error)
	// repairs stands in for repair in a test that has no cache family to repair
	repairs func(ctx context.Context, dyld, arm64e string, counts *pyjson.Object) error
	// rebuilds stands in for the cache-rebuild worker in a test: REQ as the worker gets it, the family into OUT
	rebuilds func(ctx context.Context, req cacherebuild.NativeRequest, out string) error
	// EmbedLaunchers injects runtime launcher embedding (supplied by wiring).
	EmbedLaunchers func(ctx context.Context, payloadDir, cryptexName, mountDir string) (embedded, already int, err error)
	// InstallDriverKit injects Tahoe driverkit-cache installation (supplied by wiring).
	InstallDriverKit func(ctx context.Context, rep *work.Report, artifactDir string, targetRoot *os.Root) error
	// PlanCarrier injects code identity carrier planning (supplied by wiring).
	PlanCarrier func(cache, row *os.Root) (*producer.IdentityCarrierResult, error)
	// RunRebuild optionally overrides external helper dispatch for cache-rebuild.
	RunRebuild func(ctx context.Context, rep *work.Report, w worker.Worker, req any, outDir string) (*worker.Result, error)
}

// What only root may do to a file of the image; a test that is not root stands in for them.
var setOwner, setFlags = syscall.Chown, syscall.Chflags

// give gives the new file at PATH the owner and flags of REF and MODE. A file written here is not compressed.
func give(path string, ref *syscall.Stat_t, mode uint32) error {
	const compressed = 0x20
	return errors.Join(setOwner(path, int(ref.Uid), int(ref.Gid)), syscall.Chmod(path, mode), setFlags(path, int(ref.Flags&^compressed)))
}

const (
	dyldDir      = "System/Library/dyld"
	driverKitDir = "System/DriverKit/System/Library/dyld"
	coreWiFi     = "System/Library/PrivateFrameworks/CoreWiFi.framework/Versions/A/CoreWiFiTahoe.dylib"
	versionPlist = "System/Library/CoreServices/SystemVersion.plist"
	recordPath   = "System/Library/CoreServices/golden-gate-userspace.json"
	osWorkName   = ".golden-gate-os.dmg"
	appWorkName  = ".golden-gate-app.dmg"
	startAgain   = "Read the build's log for the tool that failed, then build again: the step starts from the beginning."
)

// scratch is what the step makes in its workspace; the rebuild's log is kept beside it.
var scratch = []string{"os", "family", "producer", "build", "scratch", "catalog.bin", "result.json"}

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

// mountFolder makes the folder the step's mount points are in. It holds mount points only and is never cleaned
// recursively: after a failed unmount that would walk a volume that is still mounted.
func (s *Step) mountFolder(v *views) (string, error) {
	dir, err := os.MkdirTemp(s.Temp, "golden-gate-")
	if err == nil {
		v.add(func() error { return os.Remove(dir) })
	}
	return dir, err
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

func freeBytes(path string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

// stopped is ERR as a stop that says what state the target is in and what to do.
func stopped(err error, left, do string) error {
	var stop *work.Stop
	if err == nil || errors.As(err, &stop) {
		return err
	}
	var h *Halt
	if errors.As(err, &h) && h.Code == 3 {
		do = "Free space on the target's disk, then build again."
	}
	return &work.Stop{What: "the OS and App cryptexes were not installed", Why: err.Error(), Left: left, Err: err, Do: []string{do}}
}

// current is Preboot's folder of cryptex images for the volume group.
func (s *Step) current() (string, error) {
	if s.Group == "" || strings.Contains(s.Group, "/") || s.Group == "." || s.Group == ".." {
		return "", halt(5, "invalid target volume group")
	}
	current := filepath.Join(s.Preboot, s.Group, "cryptex1/current")
	if st, err := os.Stat(current); err != nil || !st.IsDir() {
		return "", fmt.Errorf("%s: Preboot has no cryptex folder for this volume group", current)
	}
	return current, nil
}

// PrepareToStage runs the pure Prepare phase against read-only System, Rosetta, and Recipe roots,
// staging golden-gate-userspace.json strictly into stageDir and returning the Preboot
// SystemVersion.plist targets for disk/image to copy.
func PrepareToStage(ctx context.Context, sysDir, rosettaDir, recipeDir, group, stageDir string) (*producer.CryptexPreparePlan, error) {
	if group == "" || strings.Contains(group, "/") || group == "." || group == ".." {
		return nil, halt(5, "invalid target volume group")
	}
	metadata, err := readObject(filepath.Join(recipeDir, "inputs/golden_gate_userspace/userspace.json"))
	if err != nil {
		return nil, err
	}
	data, err := loadPrespecialization(recipeDir)
	if err != nil {
		return nil, err
	}
	corewifi := "not installed: the overlays installed no CoreWiFiTahoe.dylib (27.x cached CoreWiFi kept)"
	if regular(filepath.Join(sysDir, coreWiFi)) {
		corewifi = "Tahoe CoreWiFi (native donor) as CoreWiFiTahoe.dylib, under the compat library"
	}
	gate, err := cachefix.GatePrespecialization(sysDir, filepath.Join(rosettaDir, dyldDir), &data)
	if err != nil {
		var refused *cachefix.Refused
		if errors.As(err, &refused) {
			return nil, &work.Stop{What: "the System overrides shared-cache libraries the Swift metadata edits were not made for",
				Why: refused.Text, Left: "Nothing on the target was changed.", Err: err, Do: []string{"Make the edits again for this set of files, as the message says."}}
		}
		return nil, err
	}
	blocked, err := pyjson.Decode(gate.Blocked)
	if err != nil {
		return nil, fmt.Errorf("prespecialization data: blocked: %w", err)
	}
	metadata.Set("installation_order", "golden-first").
		Set("disabled_jobs", pyjson.New().Set("com.apple.hybridsearchd", []any{"System/Library/LaunchAgents/com.apple.hybridsearchd.plist", "System/Library/xpc/launchd.plist"})).
		Set("corewifi", corewifi).
		Set("prespecialization", pyjson.New().Set("overridden", gate.Overridden).Set("descriptor_slots_dropped", gate.Dropped).
			Set("blocked", blocked).Set("ignored_without_swift", gate.Without).Set("gone_null_slots", gate.Gone)).
		Set("boot_metadata", "Tahoe Intel bootloader, collection layout and cryptex tickets retained").
		Set("validation", "Built only; full Golden Gate boot and desktop untested")
	dst := filepath.Join(stageDir, filepath.FromSlash(recordPath))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return nil, err
	}
	if err := writeNew(dst, append(pyjson.Dumps(metadata, 2, false), '\n'), 0o644); err != nil {
		return nil, err
	}
	return &producer.CryptexPreparePlan{
		Group: group,
		PrebootVersionTargets: []string{
			filepath.ToSlash(filepath.Join(group, versionPlist)),
			filepath.ToSlash(filepath.Join(group, "boot", versionPlist)),
			filepath.ToSlash(filepath.Join(group, "cryptex1/current/SystemVersion.plist")),
		},
	}, nil
}

// Prepare is what the step does at golden-gate-userspace's own turn, on the System as it is then: the check that the
// System overrides only the cache libraries the Swift metadata edits were made for, the copies of SystemVersion.plist
// on Preboot, and the step's record without the cryptex, which Apply completes.
func (s *Step) Prepare(ctx context.Context) (err error) {
	left := "Nothing on the target was changed."
	defer func() { err = stopped(err, left, startAgain) }()
	if _, err := s.current(); err != nil {
		return err
	}
	metadata, err := readObject(filepath.Join(s.Recipe, "inputs/golden_gate_userspace/userspace.json"))
	if err != nil {
		return err
	}
	data, err := loadPrespecialization(s.Recipe)
	if err != nil {
		return err
	}
	var v views
	defer func() { err = errors.Join(err, v.close()) }()
	mounts, err := s.mountFolder(&v)
	if err != nil {
		return err
	}
	rosetta, err := s.view(ctx, &v, filepath.Join(s.Recipe, "inputs/golden_gate_userspace/rosetta.dmg"), mounts, "rosetta", false)
	if err != nil {
		return err
	}
	// copies keep owners only with ownership on; an earlier step or the builder's history is not relied on
	if err := s.enableOwnership(ctx, s.PrebootDevice); err != nil {
		return err
	}
	corewifi := "not installed: the overlays installed no CoreWiFiTahoe.dylib (27.x cached CoreWiFi kept)"
	if regular(filepath.Join(s.System, coreWiFi)) {
		corewifi = "Tahoe CoreWiFi (native donor) as CoreWiFiTahoe.dylib, under the compat library"
	}
	// The cache edits keep Swift prespecialized metadata on only for the overridden images they were made for.
	gate, err := cachefix.GatePrespecialization(s.System, filepath.Join(rosetta, dyldDir), &data)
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
	left = "Preboot's cryptex images were not changed. The copies of SystemVersion.plist on Preboot or the step's record may be missing."
	for _, rel := range []string{versionPlist, "boot/" + versionPlist, "cryptex1/current/SystemVersion.plist"} {
		target := filepath.Join(s.Preboot, s.Group, rel)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := s.remove(ctx, target); err != nil {
			return err
		}
		if _, err := s.apple()(ctx, "/usr/bin/ditto", filepath.Join(s.System, versionPlist), target); err != nil {
			return err
		}
	}
	metadata.Set("installation_order", "golden-first").
		Set("disabled_jobs", pyjson.New().Set("com.apple.hybridsearchd", []any{"System/Library/LaunchAgents/com.apple.hybridsearchd.plist", "System/Library/xpc/launchd.plist"})).
		Set("corewifi", corewifi).
		Set("prespecialization", pyjson.New().Set("overridden", gate.Overridden).Set("descriptor_slots_dropped", gate.Dropped).
			Set("blocked", blocked).Set("ignored_without_swift", gate.Without).Set("gone_null_slots", gate.Gone)).
		Set("boot_metadata", "Tahoe Intel bootloader, collection layout and cryptex tickets retained").
		Set("validation", "Built only; full Golden Gate boot and desktop untested")
	return s.writeRecord(recordPath, metadata)
}

// writeRecord writes one of the step's records on the System.
func (s *Step) writeRecord(rel string, record *pyjson.Object) error {
	path := filepath.Join(s.System, rel)
	if err := os.Mkdir(filepath.Dir(path), 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return writeNew(path, append(pyjson.Dumps(record, 2, false), '\n'), 0o644)
}

// family is the x86_64 cache family that goes into the image: where it is, its files, and for a rebuilt one the
// sha256 each must have and what the fold needs of it.
type family struct {
	dir     string
	names   []string
	pins    map[string]string
	rebuilt *artifact
	images  []string       // the rebuilt family's image paths
	record  *pyjson.Object // the fold's record
}

// Apply builds both images and puts them in place. Until the new images are sealed and checked, the target has
// nothing of this step but its workspace on Data, and a stop empties that.
func (s *Step) Apply(ctx context.Context, rep *work.Report) (err error) {
	left, do := "Nothing on the target was changed.", startAgain
	defer func() { err = stopped(err, left, do) }()
	if s.now == nil {
		s.now = time.Now
	}
	if s.free == nil {
		s.free = freeBytes
	}
	if s.CheckPrivate == nil {
		return errors.New("cache workspace privacy check is not configured")
	}
	started := s.now()
	current, err := s.current()
	if err != nil {
		return err
	}
	metadata, err := readObject(filepath.Join(s.System, recordPath))
	if err != nil {
		return fmt.Errorf("the record of this step's first part: %w", err)
	}
	var cache *rebuild
	if s.Cache != "" {
		if cache, err = s.readRebuild(); err != nil {
			return err
		}
	}
	run := s.apple()
	for _, device := range []string{s.PrebootDevice, s.DataDevice} {
		if err := s.enableOwnership(ctx, device); err != nil {
			return err
		}
	}
	workspace := filepath.Join(s.Data, "private/var/db/hao/cache-install", s.Group)
	if unsafe, err := s.CheckPrivate(ctx, workspace); err != nil {
		return err
	} else if unsafe != "" {
		return halt(5, "cache workspace is not private: %s", unsafe)
	}
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		return err
	}
	// what an unfinished run left is discarded; the log of the failure before is kept
	if _, err := os.Lstat(filepath.Join(workspace, "build.log")); err == nil {
		if err := os.Rename(filepath.Join(workspace, "build.log"), filepath.Join(workspace, "previous-build.log")); err != nil {
			return err
		}
	}
	if err := discard(workspace, scratch...); err != nil {
		return err
	}
	osWork, appWork := filepath.Join(current, osWorkName), filepath.Join(current, appWorkName)
	unfinished := func() error {
		end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
		defer cancel()
		return errors.Join(s.remove(end, osWork), s.remove(end, appWork), discard(workspace, scratch...))
	}
	if err := unfinished(); err != nil {
		return err
	}
	placed := false
	defer func() {
		if err != nil && !placed {
			err = errors.Join(err, unfinished())
		}
	}()
	left = "The System and Preboot were not changed: Preboot holds the cryptex images it had, and what was begun was removed. The workspace on the target's Data volume keeps only the rebuild's log."

	// 1. Apple's images, read only
	var v views
	defer func() { err = errors.Join(err, v.close()) }()
	mounts, err := s.mountFolder(&v)
	if err != nil {
		return err
	}

	var (
		counts    *pyjson.Object
		app       any
		f         *family
		manifest  []byte
		sums      map[string]string
		sealedKey string
		cacheHit  bool
	)
	if s.SealedCacheDir != "" && s.KitInputsDigest != "" && cache != nil && s.rebuilds == nil {
		if sysAudited, aerr := auditSystemView(ctx, cache.inventory, s.System); aerr == nil {
			sealedKey = s.sealedCacheKey(cache, sysAudited)
			if sealedKey != "" {
				if restored, hit, _ := s.tryRestoreSealedCache(ctx, rep, cache, sealedKey, sysAudited, osWork, appWork, mounts); hit {
					counts, app, f, manifest = restored.counts, restored.app, restored.f, restored.manifest
					cacheHit = true
				} else {
					s.say("sealed-cryptex cache MISS (%s): building and sealing OS + App cryptexes", sealedKey[:12])
				}
			}
		}
	}

	if !cacheHit {
		payload := filepath.Join(s.Recipe, "inputs/golden_gate_userspace")
		var golden [3]string
		for i, name := range []string{"os", "rosetta", "app"} {
			if golden[i], err = s.view(ctx, &v, filepath.Join(payload, name+".dmg"), mounts, "golden-"+name, false); err != nil {
				return err
			}
		}
		goldenOS, rosetta, goldenApp := golden[0], golden[1], golden[2]

		// 2. the repaired x86_64 family and, for the rebuild, the OS programs with their launchers
		counts = pyjson.New()
		source := filepath.Join(workspace, "os")
		if err := s.source(ctx, rep, goldenOS, rosetta, source, cache != nil, counts); err != nil {
			return err
		}
		// without a rebuild the repaired files go into the image; the two lists beside them stay RosettaOS's own
		f = &family{dir: filepath.Join(source, dyldDir)}
		if f.names, err = cacheFiles(f.dir); err != nil {
			return err
		}
		f.names = slices.DeleteFunc(f.names, func(name string) bool { return !repaired(name) })

		// 3 & 4a. Rebuild the x86_64 cache family and build the App cryptex concurrently on real hosts
		// (disjoint outputs: workspace/family vs .golden-gate-app.dmg; both read goldenApp read-only).
		if cache != nil && s.rebuilds == nil {
			g, gctx := errgroup.WithContext(ctx)
			g.Go(func() error {
				var rerr error
				f, rerr = s.rebuild(gctx, rep, cache, source, goldenApp, workspace)
				return rerr
			})
			g.Go(func() error {
				var aerr error
				app, aerr = s.buildApp(gctx, rep, payload, goldenApp, appWork, mounts)
				return aerr
			})
			if err := g.Wait(); err != nil {
				return err
			}
		} else {
			if cache != nil {
				if f, err = s.rebuild(ctx, rep, cache, source, goldenApp, workspace); err != nil {
					return err
				}
			}
			app, err = s.buildApp(ctx, rep, payload, goldenApp, appWork, mounts)
			if err != nil {
				return err
			}
		}
		sums, err = s.buildOS(ctx, rep, osWork, goldenOS, rosetta, mounts, f, counts)
		if err != nil {
			return err
		}
		if cache != nil {
			// the one check of the sealed image: the family is the release's, file by file, with its installed metadata
			if manifest, err = s.sealedFamily(ctx, osWork, mounts, cache.text); err != nil {
				return err
			}
		}
		if sealedKey != "" {
			s.saveSealedCache(ctx, sealedKey, osWork, appWork, counts, app, f)
		}
	}
	s.say("Combined cryptex: %s", pyjson.Dumps(counts, -1, false))

	// 5. in place
	if placed, err = install(ctx, s.PrebootRoot, s.Group, run); err != nil {
		if placed {
			left, do = "Preboot may hold the new OS image beside the App image or the clone of the earlier build: the images there are not one set.", fromTheStart
		}
		return err
	}
	left, do = "The new cryptex images are on Preboot. The step's records may be missing, and with a rebuilt cache some provider files may be gone from the System.", fromTheStart
	counts.Set("rosetta_cache_alias", "Cryptexes/Rosetta/System/Library/dyld -> ../../../OS/System/Library/dyld").Set("app", app)
	record := pyjson.New()
	for _, k := range metadata.Keys() {
		if k == "boot_metadata" {
			record.Set("cryptex", counts)
		}
		record.Set(k, metadata.Get(k))
	}
	if err := s.writeRecord(recordPath, record); err != nil {
		return err
	}
	if cache != nil {
		f.record.Set("image_size", counts.Get("image_size")).Set("seal", counts.Get("seal"))
		if err := s.retire(ctx, cache, f, manifest, started); err != nil {
			return err
		}
		if cache.store != nil && f.dir == filepath.Join(workspace, "family") {
			cache.store.offer(ctx, rep, f.dir, sums)
		}
	}
	if err := os.RemoveAll(workspace); err != nil {
		return err
	}
	s.say("Installed userspace: %s", strings.TrimSpace(string(pyjson.Dumps(metadata.Get("build"), -1, false))))
	return nil
}

const fromTheStart = "Make the install again from the start: this step cannot be taken up where it stopped."

// source makes the folder SOURCE with what the rebuild reads as its OS view and nothing else: a private copy of
// RosettaOS's x86_64 family with every cache repair, at its path, and, when PROGRAMS, the OS cryptex's programs that
// get a launcher, with the launcher, and the bundle files it is bound to. Without a rebuild the repaired family is the
// one that goes into the image.
func (s *Step) source(ctx context.Context, rep *work.Report, goldenOS, rosetta, source string, programs bool, counts *pyjson.Object) error {
	dyld := filepath.Join(source, dyldDir)
	if err := os.MkdirAll(dyld, 0o700); err != nil {
		return err
	}
	names, err := cacheFiles(filepath.Join(rosetta, dyldDir))
	if err != nil {
		return err
	}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(min(runtime.GOMAXPROCS(0), 6))
	for _, name := range names {
		g.Go(func() error {
			_, _, err := copyFile(gctx, rep, filepath.Join(rosetta, dyldDir, name), filepath.Join(dyld, name))
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	repairs := s.repairs
	if repairs == nil {
		repairs = s.repair
	}
	if err := repairs(ctx, dyld, filepath.Join(goldenOS, dyldDir), counts); err != nil || !programs {
		return err
	}
	listed, err := s.cryptexPrograms("OS")
	if err != nil {
		return err
	}
	const prefix = "System/Volumes/Preboot/Cryptexes/OS/"
	take := func(path string) error {
		rel, ok := strings.CutPrefix(path, prefix)
		if !ok || !filepath.IsLocal(rel) || exists(filepath.Join(source, rel)) {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(source, rel)), 0o700); err != nil {
			return err
		}
		_, _, err := copyFile(ctx, rep, filepath.Join(goldenOS, rel), filepath.Join(source, rel))
		return err
	}
	for _, entry := range listed {
		if err := take(entry.Str("path")); err != nil {
			return err
		}
		for _, b := range entry.List("bound") {
			if bound, _ := b.(*pyjson.Object); bound != nil {
				if err := take(bound.Str("file")); err != nil {
					return err
				}
			}
		}
	}
	_, err = s.embed("OS", source)
	return err
}

// cryptexPrograms reads the hao payload's embed/manifest.json and returns the first entry per path for cryptex NAME.
func (s *Step) cryptexPrograms(name string) ([]*pyjson.Object, error) {
	manifestPath := filepath.Join(s.Recipe, "inputs/hao_runtime/embed/manifest.json")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, err
	}
	v, err := pyjson.Decode(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", manifestPath, err)
	}
	m, ok := v.(*pyjson.Object)
	if !ok {
		return nil, fmt.Errorf("embed/manifest.json: malformed (not an object)")
	}
	rawList := m.List("files")
	if rawList == nil {
		rawList = m.List("entries")
	}
	prefix, seen := "System/Volumes/Preboot/Cryptexes/"+name+"/", map[string]bool{}
	var out []*pyjson.Object
	for _, item := range rawList {
		e, ok := item.(*pyjson.Object)
		if !ok {
			return nil, fmt.Errorf("embed/manifest.json: malformed entry")
		}
		p := e.Str("path")
		if p == "" {
			return nil, fmt.Errorf("embed/manifest.json: entry missing path")
		}
		if strings.HasPrefix(p, prefix) && !seen[p] {
			seen[p] = true
			out = append(out, e)
		}
	}
	return out, nil
}

// embed gives the programs of cryptex NAME, mounted at MOUNT, their launchers, and returns the record.
func (s *Step) embed(name, mount string) (*pyjson.Object, error) {
	payloadDir := filepath.Join(s.Recipe, "inputs/hao_runtime")
	if s.EmbedLaunchers == nil {
		return nil, fmt.Errorf("cryptex/seal: EmbedLaunchers callback is required")
	}
	n, already, err := s.EmbedLaunchers(context.Background(), payloadDir, name, mount)
	if err != nil {
		return nil, err
	}
	if n > 0 {
		s.say("%s cryptex: embedded %d hao stubs (%d already)", name, n, already)
	}
	return pyjson.New().Set("embedded", int64(n)).Set("already", int64(already)), nil
}

// repaired says the repairs edit or sign the cache file NAME: every file of the family but its two lists.
func repaired(name string) bool {
	ext := filepath.Ext(name)
	return ext != ".map" && ext != ".atlas"
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// buildOS makes the OS cryptex as the new raw image WORK at its final size, fills it once and seals it. It returns
// the sha256 of the family's files as they were written.
func (s *Step) buildOS(ctx context.Context, rep *work.Report, work, goldenOS, rosetta, mounts string, f *family, counts *pyjson.Object) (map[string]string, error) {
	// What the files will take: the blocks Apple's volumes store them in (most are compressed, and the copy keeps
	// that), and the family's size. The files of RosettaOS's own family that the step replaces are not copied.
	// Walk the three independent source trees concurrently.
	roots := []string{goldenOS, rosetta, s.DriverKit}
	rootSizes := make([]int64, len(roots))
	sizeGroup, sizeCtx := errgroup.WithContext(ctx)
	for i, root := range roots {
		sizeGroup.Go(func() error {
			n, err := treeSize(sizeCtx, root, true)
			if err != nil {
				return err
			}
			rootSizes[i] = n
			return nil
		})
	}
	if err := sizeGroup.Wait(); err != nil {
		return nil, err
	}
	need := int64(0)
	for _, n := range rootSizes {
		need += n
	}
	replaced, err := cacheFiles(filepath.Join(rosetta, dyldDir))
	if err != nil {
		return nil, err
	}
	for _, name := range replaced {
		if slices.Contains(f.names, name) {
			n, err := treeSize(ctx, filepath.Join(rosetta, dyldDir, name), true)
			if err != nil {
				return nil, err
			}
			need -= n
		}
	}
	for _, name := range append(slices.Clone(f.names), sidecar) {
		if st, err := os.Stat(filepath.Join(f.dir, name)); err == nil {
			need += st.Size()
		} else if name != sidecar {
			return nil, err
		}
	}
	size := fittedSize(need)
	// a new raw image; a live container is never resized
	if err := s.createCryptex(ctx, work, s.sized(size), goldenOS); err != nil {
		return nil, err
	}
	meta, err := metaOf(goldenOS)
	if err != nil {
		return nil, err
	}
	var v views
	var sums map[string]string
	var used int64
	mount, err := s.view(ctx, &v, work, mounts, "combined-os", true)
	if err == nil {
		if sums, err = s.fillOS(ctx, rep, mount, goldenOS, rosetta, f, counts); err == nil {
			if err = meta.apply(mount); err == nil {
				used, err = usedBytes(mount)
			}
		}
	}
	if err = errors.Join(err, v.close()); err != nil {
		return nil, err
	}
	counts.Set("image_size", pyjson.New().Set("used", used).Set("size", size))
	line, err := s.sealImage(ctx, work)
	if err != nil {
		return nil, err
	}
	counts.Set("seal", line).Set("container", "Fresh raw APFS container; Golden Gate SystemOS and RosettaOS files; sealed")
	return sums, nil
}

// fillOS puts the OS cryptex's files into the new volume at MOUNT, each once.
func (s *Step) fillOS(ctx context.Context, rep *work.Report, mount, goldenOS, rosetta string, f *family, counts *pyjson.Object) (map[string]string, error) {
	run := s.apple()
	if err := copyTree(ctx, goldenOS, mount, run); err != nil {
		return nil, err
	}
	// hao's launchers (SystemOS Safari/WebKit XPC services) and Tahoe DriverKit cache write disjoint subtrees.
	var stubs *pyjson.Object
	pg, pgctx := errgroup.WithContext(ctx)
	pg.Go(func() error {
		var err error
		stubs, err = s.embed("OS", mount)
		return err
	})
	pg.Go(func() error {
		return s.installDriverKit(pgctx, rep, s.DriverKit, mount)
	})
	if err := pg.Wait(); err != nil {
		return nil, err
	}
	m, err := s.mergeRosetta(ctx, rosetta, mount, f.names, s.rebuilds == nil)
	if err != nil {
		return nil, err
	}
	counts.Set("hao_stubs", stubs).Set("added_subtrees", m.added).Set("universal_files", m.universal)
	driverkit := []any{}
	if entries, err := os.ReadDir(filepath.Join(mount, driverKitDir)); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), cachefix.Stem) {
				driverkit = append(driverkit, e.Name())
			}
		}
	}
	counts.Set("driverkit_x86_64", driverkit)
	// The family: each file written once and hashed on the way, with the owner, mode and flags RosettaOS's main cache
	// file has; the guest metadata beside it is never executable.
	dyld := filepath.Join(mount, dyldDir)
	var ref syscall.Stat_t
	if err := syscall.Stat(filepath.Join(rosetta, dyldDir, cachefix.Stem), &ref); err != nil {
		return nil, err
	}
	type putItem struct {
		name string
		mode uint32
	}
	items := make([]putItem, 0, len(f.names)+1)
	for _, name := range f.names {
		items = append(items, putItem{name: name, mode: uint32(ref.Mode) & 0o7777})
	}
	if regular(filepath.Join(f.dir, sidecar)) {
		items = append(items, putItem{name: sidecar, mode: uint32(ref.Mode) & 0o644})
	}
	gotSums := make([]string, len(items))
	g, gctx := errgroup.WithContext(ctx)
	// Cap raw-image writers to 2 to avoid APFS extent fragmentation that slows apfs_prepare_cryptex sealing.
	g.SetLimit(min(runtime.GOMAXPROCS(0), 2))
	for i, it := range items {
		g.Go(func() error {
			target := filepath.Join(dyld, it.name)
			sum, _, err := copyFile(gctx, rep, filepath.Join(f.dir, it.name), target)
			if err != nil {
				return err
			}
			if want, pinned := f.pins[it.name]; pinned && sum != want {
				return halt(4, "rebuilt cache SHA256 differs: %s", it.name)
			}
			gotSums[i] = sum
			return give(target, &ref, it.mode)
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	sums := make(map[string]string, len(items))
	installed := make([]any, len(items))
	for i, it := range items {
		sums[it.name] = gotSums[i]
		installed[i] = it.name
	}
	if f.record != nil {
		f.record.Set("installed", installed)
	}
	architectures := []any{}
	for _, name := range []string{"arm64e", "x86_64"} {
		if regular(filepath.Join(dyld, "dyld_shared_cache_"+name)) {
			architectures = append(architectures, name)
		}
	}
	counts.Set("cache_architectures", architectures)
	return sums, nil
}

// installDriverKit installs the x86_64 DriverKit cache family of the Tahoe donor folder ARTIFACT into the OS cryptex
// mounted at MOUNT (tahoe-donors/make install-driverkit).
func (s *Step) installDriverKit(ctx context.Context, rep *work.Report, artifact, mount string) error {
	dir := filepath.Join(mount, driverKitDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if s.InstallDriverKit == nil {
		return fmt.Errorf("cryptex/seal: InstallDriverKit callback is required")
	}
	return s.InstallDriverKit(ctx, rep, artifact, root)
}

// sealedFamily reads the family back from the sealed image WORK and returns the list of its installed files.
func (s *Step) sealedFamily(ctx context.Context, work, mounts string, spec []byte) (manifest []byte, err error) {
	var v views
	defer func() { err = errors.Join(err, v.close()) }()
	mount, err := s.view(ctx, &v, work, mounts, "sealed-os", false)
	if err != nil {
		return nil, err
	}
	dir, err := os.OpenRoot(filepath.Join(mount, dyldDir))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return CacheManifest(ctx, dir, spec)
}

// repair plans every repair of the x86_64 family in DYLD, a private copy, on the family as it is, then makes them
// file by file, signs each file with 4 KiB pages and checks every Swift metadata reference of the result. ARM64E is
// the folder of the arm64e family the Swift repairs read.
func (s *Step) repair(ctx context.Context, dyld, arm64e string, counts *pyjson.Object) error {
	var locators cachefix.Locators
	var gates cachefix.Gates
	for name, v := range map[string]any{"compat-locators.json": &locators, "model-gates.json": &gates} {
		if err := readJSON(filepath.Join(s.Recipe, name), v); err != nil {
			return err
		}
	}
	data, err := loadPrespecialization(s.Recipe)
	if err != nil {
		return err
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
		{"mps_matrix_initializer", x.MPSMatrix},
		{"audio_no_console_notification", x.AudioNoConsole},
		// Sidecar, AirPlay to Mac and Continuity Camera: this Mac's entry in their unsupported-model lists is renamed
		{"model_gates", func() (*cachefix.Plan, error) { return x.ModelGates(gates, s.Target) }},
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
	carrier, record, err := s.carrierPlan(dyld, filepath.Join(s.Recipe, "inputs/codeid_carrier"))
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

	names, err := cacheFiles(dyld)
	if err != nil {
		return err
	}
	var targets []string
	for _, name := range names {
		if repaired(name) {
			targets = append(targets, name)
		}
	}
	wroteFlags := make([]bool, len(targets))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(min(runtime.GOMAXPROCS(0), 8))
	for i, name := range targets {
		g.Go(func() error {
			if err := context.Cause(gctx); err != nil {
				return err
			}
			path := filepath.Join(dyld, name)
			if all.Has(name) {
				if err := cachefix.Apply(path, all.Edits(name)); err != nil {
					return fmt.Errorf("%s: %w", name, err)
				}
			}
			wrote, err := cachefix.Resign(path, all.Has(name))
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			wroteFlags[i] = wrote
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	resigned := []any{}
	for i, name := range targets {
		if wroteFlags[i] {
			resigned = append(resigned, name)
		}
	}
	for _, name := range all.Names() {
		if !slices.Contains(names, name) {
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
	counts.Set("swift_references_x86_64", swiftRecord(images, totals))
	return nil
}

func swiftRecord(images int, totals cachefix.Totals) *pyjson.Object {
	return pyjson.New().Set("images", int64(images)).Set("types", totals.Types).Set("proto", totals.Proto).Set("protos", totals.Protos).Set("bad", int64(0))
}

// buildApp makes the App cryptex (Safari and its agents) as WORK: Apple's image as it is when the hao payload has no
// launchers for it; otherwise a new raw image with the files of SOURCE, Apple's image mounted, and the launchers,
// sealed.
func (s *Step) buildApp(ctx context.Context, rep *work.Report, payload, source, work, mounts string) (*pyjson.Object, error) {
	programs, err := s.cryptexPrograms("App")
	if err != nil {
		return nil, err
	}
	if len(programs) == 0 {
		if _, _, err := copyFile(ctx, rep, filepath.Join(payload, "app.dmg"), work); err != nil {
			return nil, err
		}
		return pyjson.New().Set("image", appleApp).Set("hao_stubs", pyjson.New().Set("embedded", int64(0)).Set("already", int64(0))), nil
	}
	run := s.apple()
	size, err := treeSize(ctx, source, false)
	if err != nil {
		return nil, err
	}
	if err := s.createCryptex(ctx, work, s.sized(size+256<<20), source); err != nil {
		return nil, err
	}
	meta, err := metaOf(source)
	if err != nil {
		return nil, err
	}
	var v views
	var stubs *pyjson.Object
	mount, err := s.view(ctx, &v, work, mounts, "combined-app", true)
	if err == nil {
		if err = copyTree(ctx, source, mount, run); err == nil {
			if stubs, err = s.embed("App", mount); err == nil {
				err = meta.apply(mount)
			}
		}
	}
	if err = errors.Join(err, v.close()); err != nil {
		return nil, err
	}
	line, err := s.sealImage(ctx, work)
	if err != nil {
		return nil, err
	}
	return pyjson.New().Set("image", "Fresh raw APFS container; AppOS files with hao stubs; sealed").Set("hao_stubs", stubs).Set("seal", line), nil
}

func (s *Step) arch() string {
	if s.machine != "" {
		return s.machine
	}
	return map[string]string{"amd64": "x86_64", "arm64": "arm64"}[runtime.GOARCH]
}

// loadPrespecialization loads the staged prespecialization mapping by canonical role filename
// ("prespecialization.json"), falling back to a unique legacy "prespecialization-*.json" file
// so build numbers are never hardcoded in producer code.
func loadPrespecialization(recipeDir string) (cachefix.Prespecialization, error) {
	var data cachefix.Prespecialization
	canonical := filepath.Join(recipeDir, "prespecialization.json")
	if _, err := os.Stat(canonical); err == nil {
		return data, readJSON(canonical, &data)
	}
	matches, err := filepath.Glob(filepath.Join(recipeDir, "prespecialization-*.json"))
	if err != nil {
		return data, err
	}
	switch len(matches) {
	case 0:
		return data, fmt.Errorf("no prespecialization.json found in %s", recipeDir)
	case 1:
		return data, readJSON(matches[0], &data)
	default:
		return data, fmt.Errorf("ambiguous prespecialization mappings in %s: %v", recipeDir, matches)
	}
}
