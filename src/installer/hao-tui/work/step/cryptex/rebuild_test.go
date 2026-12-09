package cryptex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/cryptex/cachefix"
)

const (
	repoTop     = "../../../../../.."
	sourceUUID  = "11111111-1111-1111-1111-111111111111"
	familyUUID  = "22222222-2222-2222-2222-222222222222"
	rootFile    = "usr/lib/libroot.dylib"
	keptFile    = "usr/lib/libkept.dylib"
	versionText = `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>ProductBuildVersion</key><string>26B131</string></dict></plist>`
)

// cacheFile is a small x86_64 cache file of its own (no Apple bytes): the header's tables, IMAGES at one address with an
// empty Mach-O header, the UUID FILL sixteen times, and a signature with 4 KiB pages.
func cacheFile(t *testing.T, fill byte, images ...string) []byte {
	t.Helper()
	const base, limit = 0x7ff800000000, 4 * 4096
	data := make([]byte, limit)
	copy(data, "dyld_v1  x86_64")
	littleEndian.PutUint32(data[16:], 0x200)
	littleEndian.PutUint32(data[20:], 1)
	littleEndian.PutUint32(data[0x138:], 0x240)
	littleEndian.PutUint32(data[0x13c:], 1)
	for _, at := range []int{0x200, 0x240} {
		littleEndian.PutUint64(data[at:], base)
		littleEndian.PutUint64(data[at+8:], limit)
	}
	copy(data[0x58:], bytes.Repeat([]byte{fill}, 16))
	littleEndian.PutUint32(data[0x1c0:], 0x400)
	littleEndian.PutUint32(data[0x1c4:], uint32(len(images)))
	names := 0x1000
	for i, path := range images {
		littleEndian.PutUint64(data[0x400+32*i:], base+0x2000)
		littleEndian.PutUint32(data[0x400+32*i+24:], uint32(names))
		copy(data[names:], path)
		names += len(path) + 1
	}
	littleEndian.PutUint32(data[0x2000:], 0xfeedfacf)
	littleEndian.PutUint32(data[0x2004:], 0x1000007)
	ident := "com.apple.dyld.cache.x86_64.release\x00"
	cd := make([]byte, 88+len(ident)+64)
	for i, v := range []uint32{0xFADE0C02, uint32(len(cd)), 0x20400, 0x2, uint32(len(cd)), 88, 2, 0, limit} {
		bigEndian.PutUint32(cd[4*i:], v)
	}
	cd[36], cd[37], cd[39] = 32, 2, 14
	copy(cd[88:], ident)
	sig := make([]byte, 20+len(cd))
	bigEndian.PutUint32(sig, 0xFADE0CC0)
	bigEndian.PutUint32(sig[4:], uint32(len(sig)))
	bigEndian.PutUint32(sig[8:], 1)
	bigEndian.PutUint32(sig[16:], 20)
	copy(sig[20:], cd)
	littleEndian.PutUint64(data[0x28:], limit)
	littleEndian.PutUint64(data[0x30:], uint64(len(sig)))
	path := filepath.Join(t.TempDir(), "cache")
	if err := os.WriteFile(path, append(data, sig...), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := cachefix.Resign(path, true); err != nil {
		t.Fatal(err)
	}
	return []byte(read(t, path))
}

type rebuildCase struct {
	r        *Rebuild
	w        *world
	current  string
	work     string // the workspace on Data
	family   map[string]string
	source   []byte
	main     []byte
	builds   int
	storeDir string
}

// rebuildFixture makes a target after the userspace step, the recipe's staged folder and the step for PHASE.
func rebuildFixture(t *testing.T, w *world, phase string) *rebuildCase {
	t.Helper()
	base := t.TempDir()
	c := &rebuildCase{w: w, source: cacheFile(t, 0x11, "/usr/lib/libsystem.dylib"), main: cacheFile(t, 0x22, "/"+rootFile, "/"+keptFile, "/usr/lib/dyld")}
	system, preboot, data, recipe, temp := filepath.Join(base, "system"), filepath.Join(base, "preboot"), filepath.Join(base, "data"), filepath.Join(base, "recipe"), filepath.Join(base, "temp")
	c.current = filepath.Join(preboot, group, "cryptex1/current")
	c.work = filepath.Join(data, "private/var/db/hao/cache-install", group)
	spec := fmt.Sprintf(`{"format": 1, "build": "26B131", "source_cache_uuid": %q, "cache_uuid": %q, "features": "fold-in", "space_bytes": 38000000000,
 "rows": {"builder": "builder_row", "catalog": "catalog_row"}, "files": {%q: %q}}`, sourceUUID, familyUUID, cachefix.Stem, sum(c.main))
	inventory := fmt.Sprintf(`{"format": 1, "build": "26B131", "install_space_bytes": 1000, "files": [
 {"view": "system", "path": "/%s", "sha256": %q, "size": 4}, {"view": "os", "path": "/usr/bin/tool", "sha256": %q, "size": 4}]}`, rootFile, sum([]byte("root")), sum([]byte("tool")))
	for path, body := range map[string]string{
		filepath.Join(system, versionPlist):                       versionText,
		filepath.Join(system, rootFile):                           "root",
		filepath.Join(system, keptFile):                           "kept",
		filepath.Join(system, "usr/lib/dyld"):                     "dyld",
		filepath.Join(c.current, "os.clone.dmg"):                  "the earlier clone",
		filepath.Join(recipe, "build/cache/config.json"):          spec,
		filepath.Join(recipe, "build/cache/inputs.json"):          inventory,
		filepath.Join(recipe, "build/cache/builder_row.pin"):      "# the builder\n" + sum([]byte("builder")) + " store/builder.tar.gz\n",
		filepath.Join(recipe, "build/cache/catalog_row.pin"):      sum([]byte("catalog")) + " store/catalog.bin\n",
		filepath.Join(recipe, "inputs/builder_row"):               "builder",
		filepath.Join(recipe, "inputs/catalog_row"):               "catalog",
		filepath.Join(recipe, "build/fold/providers.txt"):         "# reviewed\nR " + rootFile + "\nC usr/lib/libcompanion.dylib\nN usr/lib/libkept*\n",
		filepath.Join(r(recipe), "prespecialization-26B131.json"): `{"cache_uuid": "X", "files": {}}`,
		filepath.Join(r(recipe), "model-gates.json"):              `{"images": []}`,
		filepath.Join(data, "private/var/db/hao/.keep"):           "",
	} {
		put(t, path, body)
	}
	if err := os.MkdirAll(temp, 0o755); err != nil {
		t.Fatal(err)
	}
	w.image(filepath.Join(c.current, "os.dmg"), map[string]string{dyldDir + "/" + cachefix.Stem: string(c.source), "usr/bin/tool": "tool"})
	w.image(filepath.Join(c.current, "app.dmg"), map[string]string{"Applications/Safari.app/x": "safari"})
	c.family = map[string]string{
		cachefix.Stem: string(c.main),
		"build.json": fmt.Sprintf(`{"system": "/views/system", "revision": 57, "git_commit": null, "git_dirty": null, "build": "26B131",
 "inputs": [{"path": "/views/os/System/Library/dyld/%s", "sha256": %q}, {"path": "/views/os/System/DriverKit/System/Library/dyld/%s", "sha256": "00"}]}`, cachefix.Stem, sum(c.source), cachefix.Stem),
		"provider-provenance.json": fmt.Sprintf(`{"schema": 1, "provider_sources": {"libroot": {"origin": "system", "path": "/views/system/%s", "install_path": "/%s", "sha256": %q}}}`, rootFile, rootFile, sum([]byte("root"))),
		"retired-roots.txt":        "# folded in\n/" + rootFile + "\n",
	}
	root, err := os.OpenRoot(preboot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	c.r = &Rebuild{Tools: w.tools(), Phase: phase, System: system, Preboot: preboot, PrebootRoot: root, PrebootDevice: "preboot-uuid", Data: data,
		DataDevice: "data-uuid", SystemDevice: "system-uuid", Group: group, Recipe: recipe, Temp: temp,
		now: func() time.Time { return time.Unix(1_800_000_000, 0) }, euid: func() int { return 0 }, machine: "arm64",
		private: func(context.Context, string) (string, error) { return "", nil },
		free:    func(string) (int64, error) { return 1 << 50, nil },
		Start: func(_ context.Context, argv ...string) error {
			n := len(w.log)
			w.log = append(w.log, "start the rebuild in "+filepath.Base(filepath.Dir(argv[len(argv)-1])))
			if n == w.fail {
				return errors.New("the rebuild failed for the test")
			}
			c.builds++
			workspace := argv[len(argv)-1]
			put(t, filepath.Join(workspace, "build.log"), "built")
			put(t, filepath.Join(workspace, "producer/make"), "left by the builder")
			for name, body := range c.family {
				put(t, filepath.Join(workspace, "family", name), body)
			}
			return nil
		}}
	return c
}

// r is the folder the recipe stages golden-gate-userspace's data in.
func r(recipe string) string { return filepath.Join(recipe, "build/fold/build/userspace") }

func (c *rebuildCase) phase(t *testing.T, phase string) error {
	t.Helper()
	c.r.Phase = phase
	return c.r.Apply(context.Background(), nil)
}

func TestRebuildBuildsThenInstalls(t *testing.T) {
	w := newWorld(t)
	c := rebuildFixture(t, w, "build")
	if err := c.phase(t, "build"); err != nil {
		t.Fatal(err, "\n", strings.Join(w.log, "\n"))
	}
	// the build phase: a verified family and its checkpoint on Data, the builder's leftovers gone, nothing else changed
	prepared := read(t, filepath.Join(c.work, "prepared.json"))
	if c.builds != 1 || !strings.Contains(prepared, `"binding": {`) || !strings.Contains(prepared, `"retired-roots.txt": "`+sum([]byte(c.family["retired-roots.txt"]))) ||
		exists(filepath.Join(c.work, "producer")) || exists(filepath.Join(c.work, "scratch")) || read(t, filepath.Join(c.work, "build.log")) != "built" {
		t.Fatal(prepared)
	}
	if st, _ := os.Stat(c.work); st.Mode().Perm() != 0o700 {
		t.Error("the workspace is not private:", st.Mode())
	}
	if read(t, filepath.Join(c.r.System, rootFile)) != "root" || !bytes.Equal([]byte(read(t, filepath.Join(w.volume(filepath.Join(c.current, "os.dmg")), dyldDir, cachefix.Stem))), c.source) {
		t.Fatal("the build phase changed the System or Preboot")
	}
	// again: the family is reused through its checkpoint, not built
	if err := c.phase(t, "build"); err != nil || c.builds != 1 {
		t.Fatal(c.builds, err)
	}
	if err := c.phase(t, "install"); err != nil {
		t.Fatal(err, "\n", strings.Join(w.log, "\n"))
	}
	if c.builds != 1 {
		t.Error("the install phase built the family again")
	}
	volume := w.volume(filepath.Join(c.current, "os.dmg"))
	if !bytes.Equal([]byte(read(t, filepath.Join(volume, dyldDir, cachefix.Stem))), c.main) || read(t, filepath.Join(volume, "usr/bin/tool")) != "tool" {
		t.Error("the OS cryptex does not hold the rebuilt family beside its own files")
	}
	if read(t, filepath.Join(c.current, "os.clone.dmg")) != read(t, filepath.Join(c.current, "os.dmg")) || !w.sealed[filepath.Join(c.current, "os.dmg")] && !w.sealed[filepath.Join(c.current, foldWork)] {
		t.Error("the new image is not sealed with its clone beside it")
	}
	if exists(filepath.Join(c.r.System, rootFile)) || read(t, filepath.Join(c.r.System, keptFile)) != "kept" {
		t.Error("the provider the cache now holds is still on the System, or another file went")
	}
	record := read(t, filepath.Join(c.r.System, foldRecord))
	v, err := pyjson.Decode([]byte(record))
	if err != nil {
		t.Fatal(err)
	}
	o := v.(*pyjson.Object)
	if got := strings.Join(o.Keys(), " "); got != "artifact generator_revision generator_commit generator_dirty providers input removed installed model_gates resigned_4k swift_references_x86_64 images image_size seal left_on_disk_not_loaded seconds" {
		t.Error("record keys:", got)
	}
	for key, want := range map[string]string{"artifact": `"family"`, "generator_revision": "57", "generator_commit": "null", "input": `"as-built"`,
		"removed": `["dyld_shared_cache_x86_64"]`, "installed": `["dyld_shared_cache_x86_64"]`, "model_gates": "{}", "resigned_4k": "[]", "images": "3",
		"left_on_disk_not_loaded": `["/usr/lib/libkept.dylib"]`, "providers": `{"usr/lib/libroot.dylib": "` + sum([]byte("root")) + `"}`} {
		if got := string(pyjson.Dumps(o.Get(key), -1, false)); got != want {
			t.Errorf("record %s: %s", key, got)
		}
	}
	manifest := read(t, filepath.Join(c.r.Data, "private/var/db/hao/manifests/shared-cache-family.json"))
	if !strings.Contains(manifest, `"System/Volumes/Preboot/Cryptexes/OS/System/Library/dyld/dyld_shared_cache_x86_64": {`) || !strings.Contains(manifest, sum(c.main)) {
		t.Error(manifest)
	}
	if exists(c.work) {
		t.Error("the workspace was not removed after the install")
	}
	if entries, _ := os.ReadDir(c.r.Temp); len(entries) != 0 || len(w.attached) != 0 {
		t.Error("mount folders or attached images were left", entries, w.attached)
	}
}

// A stop at any command of either phase: the earlier OS cryptex stays until the new one is sealed and the gate was
// asked, a provider leaves the System only after the new image is in place, and what was begun is removed.
func TestRebuildStops(t *testing.T) {
	w := newWorld(t)
	c := rebuildFixture(t, w, "build")
	if err := c.phase(t, "build"); err != nil {
		t.Fatal(err)
	}
	build := len(w.log)
	if err := c.phase(t, "install"); err != nil {
		t.Fatal(err)
	}
	commands := w.log
	for i, line := range commands {
		if strings.HasPrefix(line, "say ") {
			continue
		}
		w := newWorld(t)
		c := rebuildFixture(t, w, "build")
		var err error
		if i < build {
			w.fail = i
			err = c.phase(t, "build")
		} else {
			if err := c.phase(t, "build"); err != nil {
				t.Fatal(err)
			}
			w.fail = i
			err = c.phase(t, "install")
		}
		var stop *work.Stop
		if !errors.As(err, &stop) || stop.Left == "" || len(stop.Do) == 0 {
			t.Fatalf("command %d (%s): the failure is no stop with a state: %v", i, line, err)
		}
		detach := strings.HasPrefix(line, "hdiutil detach")
		if entries, _ := os.ReadDir(c.r.Temp); (len(entries) != 0 || len(w.attached) != 0) && !detach {
			t.Errorf("command %d (%s): mount folders or attached images were left: %v %v", i, line, entries, w.attached)
		}
		cache := read(t, filepath.Join(w.volume(filepath.Join(c.current, "os.dmg")), dyldDir, cachefix.Stem))
		placed := bytes.Equal([]byte(cache), c.main)
		if !placed && !bytes.Equal([]byte(cache), c.source) {
			t.Fatalf("command %d (%s): Preboot's OS image is neither the earlier nor the new one", i, line)
		}
		if !exists(filepath.Join(c.r.System, rootFile)) && !placed {
			t.Errorf("command %d (%s): a provider left the System before the new cache was in place", i, line)
		}
		if !placed {
			if read(t, filepath.Join(c.current, "os.clone.dmg")) != "the earlier clone" || exists(filepath.Join(c.r.System, foldRecord)) {
				t.Errorf("command %d (%s): the earlier image's clone or the System was changed", i, line)
			}
			for _, name := range []string{foldWork, ".golden-gate-shared-cache-os.built.dmg", ".hao-install-clone.dmg"} {
				if exists(filepath.Join(c.current, name)) && !detach {
					t.Errorf("command %d (%s): %s was left on Preboot", i, line, name)
				}
			}
			if i >= build && !exists(filepath.Join(c.work, "prepared.json")) {
				t.Errorf("command %d (%s): the verified family's checkpoint is gone", i, line)
			}
		}
		if i < build && c.builds == 0 && exists(filepath.Join(c.work, "prepared.json")) {
			t.Errorf("command %d (%s): a checkpoint without a family", i, line)
		}
	}
	t.Logf("%d commands of the build phase and %d of the install phase, each failed once", build, len(commands)-build)
}

func TestRebuildRefusals(t *testing.T) {
	stopped := func(err error, code int, text string) bool {
		var h *Halt
		return errors.As(err, &h) && h.Code == code && strings.Contains(h.Text, text)
	}
	check := func(name string, code int, text, phase string, change func(c *rebuildCase)) {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			c := rebuildFixture(t, w, phase)
			if phase == "install" {
				if err := c.phase(t, "build"); err != nil {
					t.Fatal(err)
				}
			}
			c.r.Phase = phase
			change(c)
			err := c.r.Apply(context.Background(), nil)
			if !stopped(err, code, text) {
				t.Fatalf("%v", err)
			}
			if exists(filepath.Join(c.r.System, foldRecord)) || !exists(filepath.Join(c.r.System, rootFile)) {
				t.Error("the System was changed")
			}
		})
	}
	rewrite := func(c *rebuildCase, rel, old, new string) {
		path := filepath.Join(c.r.Recipe, rel)
		os.WriteFile(path, []byte(strings.Replace(read(t, path), old, new, 1)), 0o644)
	}
	check("not root", 5, "runs as root", "build", func(c *rebuildCase) { c.r.euid = func() int { return 501 } })
	check("no phase", 2, "build or install phase", "build", func(c *rebuildCase) { c.r.Phase = "" })
	check("another group", 5, "invalid target volume group", "build", func(c *rebuildCase) { c.r.Group = ".." })
	check("a workspace others can change", 5, "cache workspace is not private: /x can be written by others", "build", func(c *rebuildCase) {
		c.r.private = func(context.Context, string) (string, error) { return "/x can be written by others", nil }
	})
	check("an inventory of another build", 4, "belongs to another build", "build", func(c *rebuildCase) { rewrite(c, "build/cache/inputs.json", `"build": "26B131"`, `"build": "26A428"`) })
	check("a source file that differs", 4, "cache source differs from the verified build: /"+rootFile, "build", func(c *rebuildCase) {
		os.WriteFile(filepath.Join(c.r.System, rootFile), []byte("r00t"), 0o644)
	})
	check("a source path that leaves the view", 4, "invalid cache source inventory", "build", func(c *rebuildCase) { rewrite(c, "build/cache/inputs.json", `"/usr/bin/tool"`, `"/usr/../x"`) })
	check("another System build", 5, "needs macOS build 26B131, found 26A428", "build", func(c *rebuildCase) {
		os.WriteFile(filepath.Join(c.r.System, versionPlist), []byte(strings.Replace(versionText, "26B131", "26A428", 1)), 0o644)
	})
	check("another source cache", 4, "source cache UUID differs", "build", func(c *rebuildCase) {
		rewrite(c, "build/cache/config.json", sourceUUID, "33333333-3333-3333-3333-333333333333")
	})
	check("a builder that is not the pinned one", 4, "cache rebuild asset hash differs: builder", "build", func(c *rebuildCase) {
		os.WriteFile(filepath.Join(c.r.Recipe, "inputs/builder_row"), []byte("another"), 0o644)
	})
	check("no space for the build", 3, "not enough space to rebuild the cache", "build", func(c *rebuildCase) {
		c.r.free = func(string) (int64, error) { return 1 << 30, nil }
	})
	check("a family that is not the pinned one", 4, "rebuilt cache SHA256 differs", "build", func(c *rebuildCase) { c.family[cachefix.Stem] += "x" })
	check("install without a build", 5, "no verified build checkpoint", "install", func(c *rebuildCase) { os.Remove(filepath.Join(c.work, "prepared.json")) })
	check("a checkpoint of another install", 4, "another install or configuration", "install", func(c *rebuildCase) { c.r.DataDevice = "another-data" })
	check("a saved family that changed", 4, "rebuilt cache SHA256 differs", "install", func(c *rebuildCase) {
		os.WriteFile(filepath.Join(c.work, "family", cachefix.Stem), append(c.main, 0), 0o644)
	})
	check("a saved record that changed", 4, "saved cache metadata changed: build.json", "install", func(c *rebuildCase) {
		os.WriteFile(filepath.Join(c.work, "family/build.json"), []byte("{}"), 0o644)
	})
	check("no space for the install", 3, "needs 40 GB free", "install", func(c *rebuildCase) { c.r.free = func(string) (int64, error) { return 10, nil } })

	// the fold's own refusals, in the recipe's words; each leaves Preboot's image and the System as they were
	fold := func(name, text string, change func(c *rebuildCase)) {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			c := rebuildFixture(t, w, "build")
			change(c)
			if err := c.phase(t, "build"); err != nil {
				t.Fatal(err)
			}
			err := c.phase(t, "install")
			var refused *cachefix.Refused
			if !errors.As(err, &refused) || !strings.Contains(refused.Text, text) {
				t.Fatalf("%v", err)
			}
			if !exists(filepath.Join(c.r.System, rootFile)) || !bytes.Equal([]byte(read(t, filepath.Join(w.volume(filepath.Join(c.current, "os.dmg")), dyldDir, cachefix.Stem))), c.source) ||
				exists(filepath.Join(c.current, foldWork)) || len(w.attached) != 0 {
				t.Error("something was changed or left behind")
			}
		})
	}
	fold("a root nobody reviewed", "retired roots differ from src/providers.txt (not reviewed: ['usr/lib/libother.dylib']; required but not folded in: none)", func(c *rebuildCase) {
		c.family["retired-roots.txt"] += "usr/lib/libother.dylib\n"
	})
	fold("a required provider that is not folded in", "required but not folded in: ['usr/lib/libroot.dylib']", func(c *rebuildCase) { c.family["retired-roots.txt"] = "" })
	fold("a provider with other bytes", "1 provider(s) differ from the artifact (rebuild it from this image): usr/lib/libroot.dylib: ", func(c *rebuildCase) {
		c.family["provider-provenance.json"] = strings.Replace(c.family["provider-provenance.json"], sum([]byte("root")), sum([]byte("other")), 1)
	})
	fold("a family made from another cache", "the artifact was made from another cache (differs: ['dyld_shared_cache_x86_64']; dyld_shared_cache_x86_64 matches with no combination of no later edits taken out)", func(c *rebuildCase) {
		c.family["build.json"] = strings.Replace(c.family["build.json"], sum(c.source), sum([]byte("another cache")), 1)
	})
	fold("a cache image that would still load from the disk", "1 cache image(s) still on disk, dyld would load them: ['/usr/lib/libkept.dylib']", func(c *rebuildCase) {
		os.WriteFile(filepath.Join(c.r.Recipe, "build/fold/providers.txt"), []byte("R "+rootFile+"\n"), 0o644)
	})
}

func TestRebuildTakesAFamilyFromTheStore(t *testing.T) {
	w := newWorld(t)
	c := rebuildFixture(t, w, "build")
	store := t.TempDir()
	c.r.FamilyStore = store
	if err := os.MkdirAll(filepath.Join(store, "in"), 0o755); err != nil {
		t.Fatal(err)
	}
	// nothing staged: the family is built and offered back
	if err := c.phase(t, "build"); err != nil || c.builds != 1 {
		t.Fatal(c.builds, err)
	}
	offered, _ := filepath.Glob(filepath.Join(store, "out/*/entry.json"))
	if len(offered) != 1 || !strings.Contains(read(t, filepath.Join(store, "result.json")), `"outcome": "stored"`) {
		t.Fatal(offered, read(t, filepath.Join(store, "result.json")))
	}
	key := filepath.Base(filepath.Dir(offered[0]))
	// the host stages it for the next build, which takes it after the same checks and builds nothing
	if err := os.Rename(filepath.Join(store, "out", key), filepath.Join(store, "in", key)); err != nil {
		t.Fatal(err)
	}
	w2 := newWorld(t)
	c2 := rebuildFixture(t, w2, "build")
	c2.r.FamilyStore = store
	if err := c2.phase(t, "build"); err != nil || c2.builds != 0 || !strings.Contains(read(t, filepath.Join(store, "result.json")), `"outcome": "hit"`) {
		t.Fatal(c2.builds, err, read(t, filepath.Join(store, "result.json")))
	}
	if !exists(filepath.Join(c2.work, "prepared.json")) || read(t, filepath.Join(c2.work, "family/retired-roots.txt")) != c.family["retired-roots.txt"] {
		t.Fatal("the stored family is not this install's verified family")
	}
	// a stored file that changed: discarded with the reason, and the family is built
	os.WriteFile(filepath.Join(store, "in", key, "build.json"), []byte("{}"), 0o644)
	w3 := newWorld(t)
	c3 := rebuildFixture(t, w3, "build")
	c3.r.FamilyStore = store
	if err := c3.phase(t, "build"); err != nil || c3.builds != 1 {
		t.Fatal(c3.builds, err)
	}
	var result struct{ Outcome string }
	json.Unmarshal([]byte(read(t, filepath.Join(store, "result.json"))), &result)
	if result.Outcome != "not stored" && result.Outcome != "stored" { // the last outcome is the offer's: out/KEY is new
		t.Fatal(result)
	}
	// the Python module names the same store entry for the same configuration
	if py, err := exec.LookPath("python3"); err == nil {
		src, _ := filepath.Abs(repoTop + "/patches/golden-gate-shared-cache-install/src")
		out, err := exec.Command(py, "-I", "-B", filepath.Join(src, "family_store.py"), "key", filepath.Join(c.r.Recipe, "build/cache")).CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != key {
			t.Fatalf("the Python module's key %s (%v), this program's %s", out, err, key)
		}
	}
}
