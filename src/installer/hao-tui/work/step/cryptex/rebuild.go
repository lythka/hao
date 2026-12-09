package cryptex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/detect"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/cryptex/cachefix"
)

// Rebuild is golden-gate-shared-cache-install's step, in its two phases (the recipe's rebuild.py, which stays the
// reference). "build" makes the rebuilt shared-cache family in a private workspace on the target's Data volume, from
// the target's own files, or takes it from a verified earlier build; it changes nothing of the System or Preboot.
// "install" folds the verified family into the OS cryptex, removes the provider files the cache now holds from the
// System, and writes the records.
type Rebuild struct {
	Tools
	// Start runs a program of the kit whose output goes to the log as it comes: the rebuild itself.
	Start         func(ctx context.Context, argv ...string) error
	Phase         string   // build or install
	System        string   // the mounted System volume
	Preboot       string   // the mounted Preboot volume
	PrebootRoot   *os.Root // the same, entered
	PrebootDevice string
	Data          string // the mounted Data volume
	DataDevice    string
	SystemDevice  string
	Group         string
	Recipe        string // the recipe's staged folder: build/cache, build/fold, inputs/
	FamilyStore   string // the builder's store of verified families; empty for none
	Target        cachefix.Target
	Temp          string

	now     func() time.Time
	euid    func() int
	machine string
	// private says in words who else could change a folder; empty when nobody can.
	private func(ctx context.Context, path string) (string, error)
	free    func(path string) (int64, error)
}

// userspace is the folder with golden-gate-userspace's data files, as the recipe stages them.
func (r *Rebuild) userspace() string { return filepath.Join(r.Recipe, "build/fold/build/userspace") }

func (r *Rebuild) item(format string, a ...any) { r.say("Shared cache: "+format, a...) }

func freeBytes(path string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

// Apply does the phase.
func (r *Rebuild) Apply(ctx context.Context, rep *work.Report) (err error) {
	left := "Nothing on the target was changed."
	defer func() {
		if err == nil {
			return
		}
		stop := &work.Stop{What: "the shared cache was not rebuilt", Why: err.Error(), Left: left, Err: err,
			Do: []string{"Build again: a family that was built and verified is kept and used."}}
		if r.Phase == "install" {
			stop.What = "the rebuilt shared cache was not installed"
			if strings.Contains(left, "made again from the start") || strings.Contains(left, "is installed") {
				// the new cryptex took the old one's place: the stage cannot be taken up where it stopped
				stop.Do = []string{"Make the install again from the start: the cache-install stage cannot be resumed."}
			}
		}
		var h *Halt
		if errors.As(err, &h) && h.Code == 3 {
			stop.Do = []string{"Free space on the target's disk, then build again."}
		}
		err = stop
	}()
	if r.now == nil {
		r.now = time.Now
	}
	if r.euid == nil {
		r.euid = os.Geteuid
	}
	if r.machine == "" {
		r.machine = map[string]string{"amd64": "x86_64", "arm64": "arm64"}[runtime.GOARCH]
	}
	if r.private == nil {
		r.private = func(ctx context.Context, path string) (string, error) {
			return detect.OthersCanChange(ctx, engine.System{}, path, 0)
		}
	}
	if r.free == nil {
		r.free = freeBytes
	}
	if r.Phase != "build" && r.Phase != "install" {
		return halt(2, "expected SYSTEM and build or install phase")
	}
	if r.euid() != 0 {
		return halt(5, "the cache install hook runs as root in the installer")
	}
	config := filepath.Join(r.Recipe, "build/cache")
	text, err := os.ReadFile(filepath.Join(config, "config.json"))
	if err != nil {
		return err
	}
	spec, err := ReadSpec(text)
	if err != nil {
		return err
	}
	inventory, err := readObject(filepath.Join(config, "inputs.json"))
	if err != nil {
		return err
	}
	if format, ok := inventory.Int("format"); !ok || format != 1 || inventory.Str("build") != spec.Build {
		return halt(4, "cache source inventory belongs to another build")
	}
	digests := map[string]string{}
	for _, role := range spec.roles() {
		if digests[role], err = pinned(filepath.Join(config, spec.Rows[role]+".pin")); err != nil {
			return err
		}
	}
	var store *FamilyStore
	if r.Phase == "build" && r.FamilyStore != "" {
		if st, err := os.Stat(filepath.Join(r.FamilyStore, "in")); err == nil && st.IsDir() {
			store = &FamilyStore{Folder: r.FamilyStore, Key: FamilyKey(spec.doc, inventory, digests), say: r.say, now: r.now,
				sleep: func(ctx context.Context, d time.Duration) error {
					select {
					case <-ctx.Done():
						return context.Cause(ctx)
					case <-time.After(d):
						return nil
					}
				}}
		}
	}
	for _, device := range []string{r.PrebootDevice, r.DataDevice} {
		if _, err := r.apple()(ctx, diskutil, "enableOwnership", device); err != nil {
			return err
		}
	}
	if r.Group == "" || strings.Contains(r.Group, "/") || r.Group == "." || r.Group == ".." {
		return halt(5, "invalid target volume group")
	}
	current := filepath.Join(r.Preboot, r.Group, "cryptex1/current")
	workspace := filepath.Join(r.Data, "private/var/db/hao/cache-install", r.Group)
	if unsafe, err := r.private(ctx, workspace); err != nil {
		return err
	} else if unsafe != "" {
		return halt(5, "cache workspace is not private: %s", unsafe)
	}
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		return err
	}
	mounts, err := os.MkdirTemp(r.Temp, "cache-views-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.Remove(mounts)) }()
	var family string
	err = func() (err error) {
		var v views
		defer func() { err = errors.Join(err, v.close()) }()
		osRoot, err := r.view(ctx, &v, filepath.Join(current, "os.dmg"), mounts, "os", false)
		if err != nil {
			return err
		}
		app, err := r.view(ctx, &v, filepath.Join(current, "app.dmg"), mounts, "app", false)
		if err != nil {
			return err
		}
		if r.Phase == "install" && !isFile(filepath.Join(workspace, "prepared.json")) {
			return halt(5, "cache install has no verified build checkpoint")
		}
		binding := pyjson.New().Set("group", r.Group).Set("system", r.SystemDevice).Set("data", r.DataDevice)
		family, err = r.prepare(ctx, rep, spec, inventory, digests, osRoot, app, workspace, binding, store, &left)
		return err
	}()
	if err != nil || r.Phase != "install" {
		return err
	}
	// the source cache, a replacement cryptex and its compact copy are there at the same time during the fold
	need, ok := inventory.Int("install_space_bytes")
	if !ok || need <= 0 {
		return halt(4, "invalid cache installation space budget")
	}
	if free, err := r.free(workspace); err != nil {
		return err
	} else if free < need {
		return halt(3, "cache verified, but cryptex installation needs 40 GB free on the target")
	}
	if err := r.install(ctx, rep, family, &left); err != nil {
		return err
	}
	left = "The rebuilt cache is installed and the provider files are gone from the System; the list of the installed family or the removal of the workspace is missing."
	var manifest []byte
	err = func() (err error) {
		var v views
		defer func() { err = errors.Join(err, v.close()) }()
		installed, err := r.view(ctx, &v, filepath.Join(current, "os.dmg"), mounts, "installed-os", false)
		if err != nil {
			return err
		}
		dir, err := os.OpenRoot(filepath.Join(installed, dyldDir))
		if err != nil {
			return err
		}
		defer dir.Close()
		manifest, err = CacheManifest(ctx, dir, text)
		return err
	}()
	if err != nil {
		return err
	}
	manifests := filepath.Join(r.Data, "private/var/db/hao/manifests")
	if err := os.MkdirAll(manifests, 0o755); err != nil {
		return err
	}
	if err := writeRecord(filepath.Join(manifests, "shared-cache-family.json"), manifest); err != nil {
		return err
	}
	return os.RemoveAll(workspace)
}

func isFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// writeRecord puts DATA at PATH through a new file, written through, and writes the folder through as well.
func writeRecord(path string, data []byte) error {
	if err := writeNew(path, data, 0o644); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// auditSources checks every file of the source inventory in the views: its size and sha256, or, where the inventory
// gives one, its code identity (a file the overlays signed on another Mac). It returns the number of files.
func auditSources(ctx context.Context, inventory *pyjson.Object, system, osRoot string) (int, error) {
	roots := map[string]string{}
	for view, path := range map[string]string{"system": system, "os": osRoot} {
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			return 0, err
		}
		roots[view] = real
	}
	seen := map[[2]string]bool{}
	for _, v := range inventory.List("files") {
		row, _ := v.(*pyjson.Object)
		if row == nil {
			return 0, halt(4, "invalid cache source inventory")
		}
		view, logical := row.Str("view"), row.Str("path")
		if roots[view] == "" || !strings.HasPrefix(logical, "/") || slices.Contains(strings.Split(logical, "/"), "..") {
			return 0, halt(4, "invalid cache source inventory")
		}
		if seen[[2]string{view, logical}] {
			return 0, halt(4, "duplicate cache source inventory entry")
		}
		seen[[2]string{view, logical}] = true
		path, err := filepath.EvalSymlinks(filepath.Join(roots[view], strings.TrimLeft(logical, "/")))
		if err != nil {
			return 0, err
		}
		st, err := os.Stat(path)
		if err != nil {
			return 0, err
		}
		if path != roots[view] && !strings.HasPrefix(path, roots[view]+"/") || !st.Mode().IsRegular() {
			return 0, halt(4, "cache source escapes target view: %s", logical)
		}
		size, _ := row.Int("size")
		same := st.Size() == size
		if same {
			sum, err := fileSHA256(ctx, path)
			if err != nil {
				return 0, err
			}
			same = sum == row.Str("sha256")
		}
		if !same {
			// the same code and signature identity is the same cache source; anything else stops
			want := row.Str("code_identity")
			ok := false
			if want != "" {
				data, err := os.ReadFile(path)
				if err != nil {
					return 0, err
				}
				got, err := CodeIdentity(data)
				ok = err == nil && got == want
			}
			if !ok {
				return 0, halt(4, "cache source differs from the verified build: %s", logical)
			}
		}
	}
	if len(seen) == 0 {
		return 0, halt(4, "empty cache source inventory")
	}
	return len(seen), nil
}

// preflight is cachebuild.py preflight for an offline target: root on a Mac that can run the builder, the System's
// build and the source cache's UUID as the release names them, and FREE bytes for the build.
func (r *Rebuild) preflight(spec *Spec, osRoot string, free int64) error {
	if r.machine != "x86_64" && r.machine != "arm64" || r.euid() != 0 {
		return halt(5, "cache build runs as root on the installed Intel Mac")
	}
	build := ""
	if data, err := os.ReadFile(filepath.Join(r.System, versionPlist)); err == nil {
		if root, _, err := patch.ReadPlist(data); err == nil {
			if d, ok := root.(*patch.PlistDict); ok {
				v, _ := d.Get("ProductBuildVersion")
				build, _ = v.(string)
			}
		}
	}
	if build == "" {
		return halt(5, "cannot read the installed System build")
	}
	if build != spec.Build {
		return halt(5, "this cache rebuild needs macOS build %s, found %s", spec.Build, build)
	}
	id, err := cacheIdentity(filepath.Join(osRoot, dyldDir, cachefix.Stem))
	if err != nil {
		return err
	}
	if id != spec.Source {
		return halt(4, "the installed source cache UUID differs from this release")
	}
	if free < spec.Space {
		return &Halt{Text: "not enough space to rebuild the cache", Why: fmt.Sprintf("%d GB free; %d GB required", free/1e9, spec.Space/1e9), Code: 3}
	}
	return nil
}

// discard removes NAMES of the workspace; a link there is refused.
func discard(workspace string, names ...string) error {
	for _, name := range names {
		path := filepath.Join(workspace, name)
		st, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return halt(5, "unexpected link in cache workspace: %s", name)
		}
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	return nil
}

func cleanup(workspace string) error {
	return discard(workspace, "producer", "build", "scratch", "catalog.bin")
}

// checkpoint writes the durable record that the verified FAMILY is this install's: the producer's records pinned by
// hash, every file written through first. Both phases reuse a family only through it.
func checkpoint(ctx context.Context, workspace, family string, spec *Spec, key string, binding *pyjson.Object) error {
	metadata := pyjson.New()
	for _, name := range metadataFiles {
		sum, err := fileSHA256(ctx, filepath.Join(family, name))
		if err != nil {
			return err
		}
		metadata.Set(name, sum)
	}
	// the marker must not outlive buffered family bytes after a loss of power
	names := append(slices.Sorted(mapKeys(spec.Files)), metadataFiles...)
	for _, name := range append(names, ".") {
		f, err := os.Open(filepath.Join(family, name))
		if err != nil {
			return err
		}
		err = f.Sync()
		f.Close()
		if err != nil {
			return err
		}
	}
	record := pyjson.New().Set("key", key).Set("binding", binding).Set("metadata", metadata)
	return writeRecord(filepath.Join(workspace, "prepared.json"), append(pyjson.Dumps(record, 2, true), '\n'))
}

// prepare gives the verified family of this install: the one a checkpoint names, one from the builder's store, or one
// built now. It reads the target and writes only the workspace.
func (r *Rebuild) prepare(ctx context.Context, rep *work.Report, spec *Spec, inventory *pyjson.Object, digests map[string]string,
	osRoot, app, workspace string, binding *pyjson.Object, store *FamilyStore, left *string) (string, error) {
	r.item("Checking the target files against the verified rebuild input inventory")
	if _, err := auditSources(ctx, inventory, r.System, osRoot); err != nil {
		return "", err
	}
	if err := r.preflight(spec, osRoot, spec.Space); err != nil {
		return "", err
	}
	assets := pyjson.New()
	for _, role := range spec.roles() {
		assets.Set(role, digests[role])
	}
	sum := sha256.Sum256(pyjson.Dumps(pyjson.New().Set("spec", spec.doc).Set("inventory", inventory).Set("binding", binding).Set("assets", assets), -1, true))
	key := hex.EncodeToString(sum[:])
	family := filepath.Join(workspace, "family")
	if isFile(filepath.Join(workspace, "prepared.json")) {
		prior, err := readObject(filepath.Join(workspace, "prepared.json"))
		if err != nil {
			return "", err
		}
		if prior.Str("key") != key {
			return "", halt(4, "saved cache belongs to another install or configuration")
		}
		if err := spec.VerifyFamily(ctx, family); err != nil {
			return "", err
		}
		saved := prior.Obj("metadata")
		if saved == nil || !slices.Equal(slices.Sorted(slices.Values(saved.Keys())), slices.Sorted(slices.Values(metadataFiles))) {
			return "", halt(4, "saved cache metadata inventory differs")
		}
		for _, name := range saved.Keys() {
			if got, err := fileSHA256(ctx, filepath.Join(family, name)); err != nil {
				return "", err
			} else if got != saved.Str(name) {
				return "", halt(4, "saved cache metadata changed: %s", name)
			}
		}
		if err := cleanup(workspace); err != nil {
			return "", err
		}
		r.item("Reusing the verified shared cache")
		return family, nil
	}
	*left = "Nothing of the System or Preboot was changed. The workspace on the target's Data volume holds no verified family; what was begun there is removed by the next build."
	for _, role := range spec.roles() {
		path := filepath.Join(r.Recipe, "inputs", spec.Rows[role])
		if !regular(path) {
			return "", halt(4, "cache rebuild asset hash differs: %s", role)
		}
		if got, err := fileSHA256(ctx, path); err != nil {
			return "", err
		} else if got != digests[role] {
			return "", halt(4, "cache rebuild asset hash differs: %s", role)
		}
	}
	// only unfinished products of this private workspace are discarded; the log of the failure before is kept
	if _, err := os.Lstat(filepath.Join(workspace, "build.log")); err == nil {
		if err := os.Rename(filepath.Join(workspace, "build.log"), filepath.Join(workspace, "previous-build.log")); err != nil {
			return "", err
		}
	}
	if err := cleanup(workspace); err != nil {
		return "", err
	}
	if err := discard(workspace, "family", "result.json"); err != nil {
		return "", err
	}
	verify := func(found string) error {
		if err := spec.VerifyFamily(ctx, found); err != nil {
			return err
		}
		var missing []string
		for _, name := range metadataFiles {
			if !isFile(filepath.Join(found, name)) {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			return halt(4, "stored family lacks %s", strings.Join(missing, ", "))
		}
		return nil
	}
	if store != nil {
		r.item("Looking for this verified family in the builder's store")
		hit, err := store.Restore(ctx, rep, family, verify)
		if err != nil {
			return "", err
		}
		if hit {
			if err := checkpoint(ctx, workspace, family, spec, key, binding); err != nil {
				return "", err
			}
			r.item("Reusing the verified shared cache of an earlier build")
			return family, nil
		}
		r.item("No verified family in the store: building it")
	}
	parent := workspace
	for {
		if _, err := os.Stat(parent); err == nil || parent == filepath.Dir(parent) {
			break
		}
		parent = filepath.Dir(parent)
	}
	free, err := r.free(parent)
	if err != nil {
		return "", err
	}
	if err := r.preflight(spec, osRoot, free); err != nil {
		return "", err
	}
	if err := os.Mkdir(filepath.Join(workspace, "scratch"), 0o700); err != nil {
		return "", err
	}
	if err := r.buildFamily(ctx, spec, osRoot, app, workspace); err != nil {
		return "", err
	}
	if err := spec.VerifyFamily(ctx, family); err != nil {
		return "", err
	}
	if err := checkpoint(ctx, workspace, family, spec, key, binding); err != nil {
		return "", err
	}
	*left = "Nothing of the System or Preboot was changed. The verified family is kept in the workspace on the target's Data volume."
	// the families in between are freed before the cryptex is replaced, which needs space in the same container
	if err := cleanup(workspace); err != nil {
		return "", err
	}
	if store != nil {
		store.Offer(ctx, rep, family)
	}
	return family, nil
}

// buildFamily runs the rebuild itself: the pinned builder archive on the target's own files, into WORKSPACE/family.
// It is the release's cachebuild.py build, started with the kit's Python as rebuild.py calls it, with the same views
// and the workspace's scratch folder for temporary files; the builder's own output is WORKSPACE/build.log. The
// rebuild as a worker of its own takes this function's place.
func (r *Rebuild) buildFamily(ctx context.Context, spec *Spec, osRoot, app, workspace string) error {
	if r.Start == nil || r.Python == "" {
		return errors.New("the kit's Python is not known")
	}
	code := `import json, os, sys
from pathlib import Path
config = Path(sys.argv[1])
sys.path.insert(0, str(config))
import cachebuild as cache
from console import Stopped
class Console:
    def item(self, text):
        print('Shared cache: ' + text, flush=True)
spec = cache.configuration({'cache_rebuild': json.loads((config/'config.json').read_text())})
inputs, system, os_root, app, data, workspace = (Path(a) for a in sys.argv[2:8])
assets = {role: inputs/row for role, row in spec['rows'].items()}
os.environ['TMPDIR'] = str(workspace/'scratch')
try:
    cache.build(spec, assets['builder'], assets['catalog'], system, os_root, app, data, workspace, Console(),
                guest_catalogs=[assets[role] for role in cache.guest_roles(spec)])
except (Stopped, OSError, ValueError) as error:
    print('Stopped: ' + str(error), file=sys.stderr)
    sys.exit(error.code if isinstance(error, Stopped) else 1)
`
	return r.Start(ctx, r.Python, "-I", "-c", code, filepath.Join(r.Recipe, "build/cache"), filepath.Join(r.Recipe, "inputs"),
		r.System, osRoot, app, r.Data, workspace)
}
