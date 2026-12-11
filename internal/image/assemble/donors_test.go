package assemble

import (
	"bytes"
	"context"
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/core/producer"
	"github.com/lythka/hao/internal/core/pyjson"
	"github.com/lythka/hao/internal/disk/vol"
)

func fullBuild(t *testing.T) (*Build, *world, *Config) {
	t.Helper()
	c := fixtureConfig(t, t.TempDir())
	makeDonors(t, c)
	b, w := worldBuild(t, c)
	return b, w, c
}

func read(t *testing.T, parts ...string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(parts...))
	must(t, err)
	return string(data)
}

func lstat(t *testing.T, parts ...string) unix.Stat_t {
	t.Helper()
	var st unix.Stat_t
	must(t, unix.Lstat(filepath.Join(parts...), &st))
	return st
}

// What the layers themselves write, in a world of folders: the volumes are left as the build left them.
func TestWhatTheLayersPutOnTheVolumes(t *testing.T) {
	b, w, c := fullBuild(t)
	declared := filepath.Join(filepath.Dir(c.ESP), "declared.json")
	must(t, os.WriteFile(declared, []byte(`{"kernel": {"pack": "os", "files": ["System/Library/Kernels/kernel", "Library/golden-data", "usr/lib/gone"],
		"seed": {"Library/golden-data": "macOS appends to it"}}}`), 0o644))
	*c = *c.with("declared", declared)
	b.Config, w.config = c, c
	must(t, began(t, b))
	mnt := filepath.Join(c.Work, "mnt")
	// Tahoe's donors, with what their manifests record: the native roots replace the extensions' folder of the same name
	if got := read(t, mnt, "system/sub/fixture"); got != "native source" {
		t.Errorf("system/sub/fixture: %q", got)
	}
	st := lstat(t, mnt, "system/sub/fixture")
	if st.Mode&0o7777 != 0o640 || st.Flags&0x8000 == 0 {
		t.Errorf("the donor file's mode %o flags %x", st.Mode&0o7777, st.Flags)
	}
	value := make([]byte, 16)
	if n, err := unix.Lgetxattr(filepath.Join(mnt, "system/sub/fixture"), "hao.test.donor", value); err != nil || string(value[:n]) != "key" {
		t.Errorf("the donor file's attribute: %q %v", value[:max(n, 0)], err)
	}
	if link, _ := os.Readlink(filepath.Join(mnt, "system/sub/link")); link != "fixture" {
		t.Errorf("the donor link: %q", link)
	}
	for role, text := range map[string]string{"preboot": "boot source", "recovery": "recovery source"} {
		if got := read(t, mnt, role, "DATA-UUID/sub/fixture"); got != text {
			t.Errorf("%s: %q", role, got)
		}
	}
	if got := read(t, mnt, "system", kernelPath); got != "Darwin27 kernel" || lstat(t, mnt, "system", kernelPath).Mode&0o7777 != 0o644 {
		t.Errorf("the kernel file: %q", got)
	}
	if got := read(t, mnt, "system/System/Library/Extensions/KDKOnly.kext/binary"); got != "KDK-only driver" {
		t.Errorf("the KDK's kext: %q", got)
	}
	// Data: the System's own template, and a folder for every firmlink the System has
	if got := read(t, mnt, "data/Library/golden-data"); got != "Golden data, not Tahoe" {
		t.Errorf("the Data template: %q", got)
	}
	for _, dir := range []string{"Library", "private", "pkg", "usr/local"} {
		if st, err := os.Stat(filepath.Join(mnt, "data", dir)); err != nil || !st.IsDir() {
			t.Errorf("Data has no %s for its firmlink", dir)
		}
	}
	if _, err := os.Stat(filepath.Join(mnt, "data/AppleInternal")); err == nil {
		t.Error("a firmlink the System does not have got a folder")
	}
	fl := slices.DeleteFunc(joined(w.calls), func(c string) bool { return !strings.HasPrefix(c, "/staged/fl ") })
	if want := []string{"/staged/fl set " + mnt + "/system/Library Library", "/staged/fl set " + mnt + "/system/private private",
		"/staged/fl set " + mnt + "/system/pkg pkg", "/staged/fl set " + mnt + "/system/usr/local usr/local"}; !reflect.DeepEqual(fl, want) {
		t.Errorf("firmlinks: %v", fl)
	}
	// Preboot, as the snapshot layer leaves it
	core := filepath.Join(mnt, "preboot/DATA-UUID", coreServices)
	if read(t, core, ".root_uuid") != "DATA-UUID" || read(t, core, ".disk_label.contentDetails") != "Golden" {
		t.Error("Preboot's .root_uuid or label")
	}
	for _, rel := range []string{coreServices, "boot/" + coreServices, "cryptex1/current"} {
		if !strings.Contains(read(t, mnt, "preboot/DATA-UUID", rel, "SystemVersion.plist"), "26A428") {
			t.Errorf("no SystemVersion.plist in %s", rel)
		}
	}
	if _, err := os.Stat(filepath.Join(mnt, "system", coreServices, ".disk_label")); err == nil {
		t.Error("bless's label file is still in the System")
	}
	// beside the image
	if read(t, c.Work, "BootKernelExtensions.kc") != "authored collection" || read(t, c.Work, "kc/SystemKernelExtensions.kc") != "authored system collection" {
		t.Error("the collections are not kept as darwin27-kernel linked them")
	}
	v, err := pyjson.Decode([]byte(read(t, c.Work, "boot-efi/manifest.json")))
	must(t, err)
	efi := v.(*pyjson.Object)
	if efi.Str("model") != "FixtureModel" || efi.Str("os_build") != "26A428" || efi.Get("kernel_repairs_applied") != false ||
		efi.Obj("files").Str("boot.efi") != work.SHA256([]byte("authored ESP")) || efi.Obj("opencore_revision").Has("Hardware-Probe") ||
		string(pyjson.Dumps(efi.Obj("opencore_revision"), -1, false)) != `{"Build": 7, "Original-Model": "FixtureModel"}` ||
		efi.Str("kernel_collection_sha256") != work.SHA256([]byte("edited by /staged/metal/kc-hook.sh")) {
		t.Errorf("boot-efi/manifest.json: %s", pyjson.Dumps(efi, 1, false))
	}
	if read(t, c.Work, "post/esp/fixture-producer.json") != `{"generated": true}` {
		t.Error("the post's output folder")
	}
	// the manifests `hao verify` reads
	want := `{
 "dirs": {},
 "files": {
  "Library/golden-data": {
   "content": "seed",
   "flags": [],
   "mode": "0644",
   "owner": "` + ownerText() + `",
   "reason": "macOS appends to it",
   "sha256": "` + work.SHA256([]byte("Golden data, not Tahoe")) + `"
  },
  "System/Library/Kernels/kernel": {
   "flags": [],
   "mode": "0644",
   "owner": "` + ownerText() + `",
   "sha256": "` + work.SHA256([]byte("Darwin27 kernel")) + `"
  }
 },
 "format": 1,
 "pack": "os",
 "recipe": "kernel"
}
`
	if got := read(t, mnt, "data", manifestsDir, "kernel.json"); got != want {
		t.Errorf("the manifest:\n%s", got)
	}
	if got := string(pyjson.Dumps(readRecord(t, c).Get("manifests"), -1, false)); got != `{"kernel": 2}` {
		t.Errorf("manifests in the record: %s", got)
	}
}

func ownerText() string {
	return strings.Join([]string{itoa(os.Getuid()), itoa(os.Getgid())}, ":")
}

func itoa(n int) string { return string(pyjson.Dumps(n, -1, false)) }

// A System that lost a set-ID mode is never snapshotted, and without the record of them nothing is sealed.
func TestTheSetIDGateBeforeTheSeal(t *testing.T) {
	b, w, c := fullBuild(t)
	w.before = func(call Call) error {
		if has(call.Argv, "sh", "-eu", "/staged/hao/kc-hook.sh") { // a recipe replaces login and loses its mode
			return unix.Chmod(filepath.Join(c.Work, "mnt/system/usr/bin/login"), 0o555)
		}
		return nil
	}
	err := began(t, b)
	if err == nil || !strings.Contains(err.Error(), "1 set-user-ID/set-group-ID files differ from the macOS 27 System (diag#0057), not sealed: /usr/bin/login is 0555") {
		t.Fatalf("got %v", err)
	}
	calls := joined(w.calls)
	if index(calls, "bless") >= 0 || index(calls, "diskutil apfs updatePreboot") >= 0 {
		t.Fatal("something of the snapshot ran")
	}
	b, w, c = fullBuild(t)
	w.before = func(call Call) error {
		if has(call.Argv, "sh", "-eu", "/staged/hao/kc-hook.sh") {
			return os.Remove(filepath.Join(c.Work, "set-id.json"))
		}
		return nil
	}
	if err := began(t, b); err == nil || !strings.Contains(err.Error(), "missing System set-ID record; refusing to seal") {
		t.Fatalf("without the record: %v", err)
	}
	if index(joined(w.calls), "bless") >= 0 {
		t.Fatal("blessed without the record")
	}
}

func TestAHeldVolumeIsUnmountedAgainThenForced(t *testing.T) {
	b, w, c := fullBuild(t)
	system := "diskutil unmount " + c.Work + "/mnt/system"
	refused := 0
	w.fail = func(a []string) bool { // held through every plain attempt of the first unmount (the posts'), then free
		if strings.Join(a, " ") == system && refused < unmountTries {
			refused++
			return true
		}
		return false
	}
	var paused int
	b.pause = func(context.Context, time.Duration) error { paused++; return nil }
	must(t, began(t, b))
	calls := joined(w.calls)
	forced := index(calls, "diskutil unmount force "+c.Work+"/mnt/system")
	if forced < 0 || refused != unmountTries || paused != unmountTries {
		t.Fatalf("forced at %d after %d refusals and %d pauses", forced, refused, paused)
	}
	if n := len(slices.DeleteFunc(slices.Clone(calls[:forced]), func(c string) bool { return c != system })); n != unmountTries {
		t.Fatalf("%d plain attempts before the forced one", n)
	}
}

// failedThenResumed fails a build of three posts in its second, and returns what the run that goes on needs.
func failedAfterSnapshot(t *testing.T) (*world, *Config, *Prior) {
	t.Helper()
	b, w, c := fullBuild(t)
	posts := append(slices.Clone(c.raw.List("posts")), pyjson.New().Set("name", "second").Set("script", "/staged/posts/second/apply.sh").Set("folder", "/staged/posts/second"))
	*c = *c.with("posts", posts)
	b.Config, w.config = c, c
	w.fail = func(a []string) bool { return slices.Contains(a, "/staged/posts/second/apply.sh") }
	if err := began(t, b); err == nil {
		t.Fatal("the first run did not fail")
	}
	w.fail, w.calls = nil, nil
	prior, err := ReadPrior(c.Work)
	must(t, err)
	return w, c, prior
}

func goOn(t *testing.T, w *world, c *Config, prior *Prior, after bool) (*Config, error) {
	t.Helper()
	c2 := c.with("work", c.Work+"-again") // in the same LOCAL folder, so every other path is the same
	b, _ := worldBuild(t, c2)
	b.Runner, b.Prior, b.AfterSnapshot = answering{w}, prior, after
	return c2, began(t, b)
}

func TestGoingOnAfterTheSnapshotNeedsTheRecordedSnapshot(t *testing.T) {
	w, c, prior := failedAfterSnapshot(t)
	w.snapshots[0].(map[string]any)["SnapshotUUID"] = "ANOTHER"
	_, err := goOn(t, w, c, prior, true)
	if err == nil || !strings.Contains(err.Error(), "not the ones the failed run recorded") {
		t.Fatalf("another snapshot: %v", err)
	}
	if index(joined(w.calls), "sh -eu") >= 0 {
		t.Fatal("a post ran on a System with another snapshot")
	}
	// a lost seal
	w, c, prior = failedAfterSnapshot(t)
	prior.raw.Obj("snapshot").Set("sealed", "Yes")
	if _, err := goOn(t, w, c, prior, true); err == nil || !strings.Contains(err.Error(), "not the ones the failed run recorded") {
		t.Fatalf("a lost seal: %v", err)
	}
	w, c, prior = failedAfterSnapshot(t)
	w.sealed = "Broken"
	if _, err := goOn(t, w, c, prior, true); err == nil || !strings.Contains(err.Error(), "seal is broken") {
		t.Fatalf("a broken seal: %v", err)
	}
	// the right one: the post that completed is kept, the failed one runs, the System is never mounted writable
	w, c, prior = failedAfterSnapshot(t)
	c2, err := goOn(t, w, c, prior, true)
	must(t, err)
	calls := joined(w.calls)
	var scripts []string
	for _, call := range calls {
		if strings.HasPrefix(call, "sh -eu ") {
			scripts = append(scripts, call)
		}
	}
	if !reflect.DeepEqual(scripts, []string{"sh -eu /staged/posts/second/apply.sh"}) {
		t.Fatalf("scripts: %v", scripts)
	}
	if index(calls, "diskutil mount -mountOptions nobrowse -mountPoint "+c2.Work+"/mnt/system") >= 0 || index(calls, "bless") >= 0 ||
		index(calls, "diskutil partitionDisk") >= 0 || index(calls, "diskutil apfs addVolume") >= 0 || index(calls, "diskutil apfs deleteVolume") >= 0 {
		t.Fatalf("the System was mounted writable, blessed or erased:\n%s", strings.Join(calls, "\n"))
	}
	record := readRecord(t, c2)
	if got := string(pyjson.Dumps(record.Obj("resumed").Get("kept"), -1, false)); got != `["post esp"]` || record.Str("status") != "assembled" {
		t.Fatalf("kept %s, status %s", got, record.Str("status"))
	}
	if !pyjson.Equal(record.Get("snapshot"), prior.raw.Get("snapshot")) {
		t.Fatal("the snapshot in the record is not the failed run's")
	}
}

func TestADiskWithoutTheFailedRunsVolumesIsRefused(t *testing.T) {
	b, w, c := fullBuild(t)
	w.fail = func(a []string) bool { return a[0] == "ditto" && strings.HasSuffix(a[len(a)-1], "/mnt/esp") }
	if err := began(t, b); err == nil {
		t.Fatal("the first run did not fail")
	}
	prior, err := ReadPrior(c.Work)
	must(t, err)
	w.fail, w.calls = nil, nil
	for _, v := range w.volumes {
		v.uuid = "OTHER-" + v.uuid // another disk: none of the failed run's volumes
	}
	_, err = goOn(t, w, c, prior, false)
	if err == nil || !strings.Contains(err.Error(), "is not in the container of /dev/disk70: not the failed run's disk") {
		t.Fatalf("got %v", err)
	}
	calls := joined(w.calls)
	if index(calls, "diskutil mount") >= 0 || index(calls, "diskutil partitionDisk") >= 0 {
		t.Fatalf("something was mounted or erased:\n%s", strings.Join(calls, "\n"))
	}
}

func TestOnlyUnknownOwnersChange(t *testing.T) {
	dir := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(dir, "Ext/A.kext/Contents"), 0o755))
	for _, name := range []string{"Ext/A.kext/Contents/Info.plist", "Ext/B", "Ext/C", ".file", "Ext/.hidden"} { // the System has hidden names at its top
		must(t, os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644))
	}
	must(t, os.Symlink("/elsewhere", filepath.Join(dir, "link")))
	owners := map[uint64][2]uint32{}
	for name, o := range map[string][2]uint32{"Ext/A.kext": {99, 99}, "Ext/A.kext/Contents/Info.plist": {99, 99}, "Ext/B": {99, 80}, "Ext/C": {501, 99}, "link": {99, 0}, ".file": {99, 99}} {
		owners[lstat(t, dir, name).Ino] = o
	}
	was := ownerOf
	ownerOf = func(st unix.Stat_t) (uint32, uint32) { o := owners[st.Ino]; return o[0], o[1] }
	defer func() { ownerOf = was }()
	root, err := os.OpenRoot(dir)
	must(t, err)
	var calls []string
	n, err := fixedOwners(context.Background(), root, func(n vol.Node, uid, gid int) error {
		st, _ := n.Lstat()
		for name := range map[string]bool{"Ext/A.kext": true, "Ext/A.kext/Contents/Info.plist": true, "Ext/B": true, "Ext/C": true, "link": true, ".file": true} {
			if lstat(t, dir, name).Ino == st.Ino {
				calls = append(calls, name+" "+itoa(uid)+" "+itoa(gid))
			}
		}
		return nil
	})
	must(t, err)
	slices.Sort(calls)
	if want := []string{".file 0 0", "Ext/A.kext 0 0", "Ext/A.kext/Contents/Info.plist 0 0", "Ext/B 0 -1", "Ext/C -1 0", "link 0 -1"}; n != 6 || !reflect.DeepEqual(calls, want) {
		t.Fatalf("%d changed: %v", n, calls)
	}
}

// After the last writer, Preboot's cryptex images have no holes: the boot's APFS graft maps none.
func TestCryptexImagesAreLeftWithoutHoles(t *testing.T) {
	const mib = 1 << 20
	holey := func(p string) {
		f, err := os.Create(p)
		must(t, err)
		block := make([]byte, mib)
		_, _ = rand.Read(block)
		_, _ = f.WriteAt(block, 0)
		_, _ = f.WriteAt(block, 128*mib)
		must(t, f.Truncate(200*mib))
		must(t, f.Close())
	}
	dir := t.TempDir()
	holey(filepath.Join(dir, "os.dmg"))
	holey(filepath.Join(dir, "app.dmg"))
	f, err := os.Open(filepath.Join(dir, "os.dmg"))
	must(t, err)
	holes := holeMap(f)
	f.Close()
	if len(holes) == 0 {
		t.Skip("this file system reports no holes")
	}
	must(t, exec.Command("/bin/cp", "-c", filepath.Join(dir, "os.dmg"), filepath.Join(dir, "os.clone.dmg")).Run())
	before := read(t, dir, "os.dmg")
	root, err := os.OpenRoot(dir)
	must(t, err)
	a := &assembler{cmd: &commands{runner: System{}, now: fixedClock()}}
	ctx := context.Background()
	// too little room: refused before anything is written
	if _, err := a.allocateCryptexImages(ctx, root, ".", dir, 1<<20); err == nil || !strings.Contains(err.Error(), "nothing was written") {
		t.Fatalf("without room: %v", err)
	}
	f, _ = os.Open(filepath.Join(dir, "os.dmg"))
	if again := holeMap(f); !reflect.DeepEqual(again, holes) {
		t.Fatalf("holes after the refusal: %v", again)
	}
	f.Close()
	filled, err := a.allocateCryptexImages(ctx, root, ".", dir, 1<<40)
	must(t, err)
	if n, _ := filled.Get("os.dmg").(int64); n == 0 || filled.Len() != 2 {
		t.Fatalf("filled: %s", pyjson.Dumps(filled, -1, false))
	}
	for _, name := range []string{"os.dmg", "app.dmg", "os.clone.dmg"} {
		f, err := os.Open(filepath.Join(dir, name))
		must(t, err)
		if left := holeMap(f); len(left) != 0 {
			t.Errorf("%s still has holes: %v", name, left)
		}
		f.Close()
	}
	if read(t, dir, "os.dmg") != before || !bytes.Equal([]byte(read(t, dir, "os.clone.dmg")), []byte(before)) {
		t.Fatal("the images' bytes changed")
	}
	again, err := a.allocateCryptexImages(ctx, root, ".", dir, -1)
	must(t, err)
	if string(pyjson.Dumps(again, -1, false)) != `{"os.dmg": 0, "app.dmg": 0}` {
		t.Fatalf("a second time: %s", pyjson.Dumps(again, -1, false))
	}
}

func TestSnapshotBlessTakesTheIntelFormOnX86(t *testing.T) {
	if got := strings.Join(snapshotCommand("/w/mnt/system", "arm64"), " "); got != "bless --mount /w/mnt/system --create-snapshot" {
		t.Fatal(got)
	}
	if got := strings.Join(snapshotCommand("/w/mnt/system", "x86_64"), " "); got != "bless --folder /w/mnt/system/System/Library/CoreServices --bootefi --create-snapshot" {
		t.Fatal(got)
	}
}

func TestAnInvalidFirmlinkStopsBeforeDonorsAndKernel(t *testing.T) {
	b, w, c := fullBuild(t)
	w.before = func(call Call) error {
		if has(call.Argv, "diskutil", "enableOwnership", c.Work+"/mnt/data") && index(joined(w.calls), "diskutil apfs addVolume disk71 APFS VM") >= 0 {
			return os.WriteFile(filepath.Join(c.Work, "mnt/system/usr/share/firmlinks"), []byte("/Library\tLibrary\n/usr/../escape\tescape\n"), 0o644)
		}
		return nil
	}
	err := began(t, b)
	if err == nil || !strings.Contains(err.Error(), "invalid firmlink source: /usr/../escape") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(filepath.Join(c.Work, "mnt/system", kernelPath)); err == nil {
		t.Fatal("the kernel was installed after an invalid firmlink")
	}
	if index(joined(w.calls), "/staged/fl") >= 0 || index(joined(w.calls), "/staged/python -I -c") >= 0 {
		t.Fatal("a firmlink was set, or the KDK prepared")
	}
}

// A rendered kit supplies the three Recovery collections alongside its kernel input.
func TestRenderedKitInstallsCheckedCollections(t *testing.T) {
	b, w, c := fullBuild(t)
	h := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(h, "inputs"), 0755))
	must(t, os.MkdirAll(filepath.Join(h, "prelinked"), 0755))
	k := []byte("Darwin27 kernel")
	must(t, os.WriteFile(filepath.Join(h, "inputs/darwin27_kernel"), k, 0644))
	files := pyjson.New()
	for name, text := range map[string]string{"BootKernelExtensions.kc": "checked boot", "SystemKernelExtensions.kc": "checked system", "BootKernelExtensions.kc.elides": "test.kext\n"} {
		must(t, os.WriteFile(filepath.Join(h, "prelinked", name), []byte(text), 0644))
		files.Set(name, work.SHA256([]byte(text)))
	}
	must(t, os.WriteFile(filepath.Join(h, "prelinked/prelinked.json"), pyjson.Dumps(pyjson.New().Set("files", files).Set("kernel_sha256", work.SHA256(k)), 2, true), 0644))
	c.kitDir = h
	c.Hooks[0].Script = filepath.Join(h, "kc-hook.sh")
	// a kit build prepares the KDK and applies the hardware overlay in this program: an empty KDK, no overlay
	c.KDK = t.TempDir()
	must(t, os.MkdirAll(filepath.Join(c.KDK, "System/Library/Extensions"), 0755))
	c.Hardware = nil
	// a kit's userspace step is this program's too; here it only has to be reached, with its recipe's folder
	var reached []string
	orig, hadOrig := producer.Default().Get(producer.OpCryptexSeal)
	producer.Default().RegisterOrReplace(producer.NewFunc(orig.Spec(), func(_ context.Context, req producer.Request) (producer.Result, error) {
		hc := req.Settings.(producer.HookContext)
		reached = append(reached, hc.Folder)
		return producer.Result{}, nil
	}))
	defer func() {
		if hadOrig {
			producer.Default().RegisterOrReplace(orig)
		}
	}()
	must(t, began(t, b))
	if !hadOrig || !producer.Default().HasHook("golden-gate-shared-cache-install") || !slices.Equal(reached, []string{"/staged/userspace"}) {
		t.Fatalf("the kit's userspace step was not this program's: %v", reached)
	}
	if read(t, c.Work, "kc/BootKernelExtensions.kc") != "checked boot" || read(t, c.Work, "mnt/preboot/DATA-UUID/boot/System/Library/KernelCollections/BootKernelExtensions.kc") != "checked boot" {
		t.Fatal("checked boot collection not installed or kept")
	}
	for _, call := range w.calls {
		if slices.Contains(call.Argv, c.Hooks[0].Script) {
			t.Fatal("legacy kernel hook ran for relocated kit")
		}
	}
}
