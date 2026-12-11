package assemble

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/internal/core/pyjson"
	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/plan/jobs"
)

// world is test_golden_image.py's FakeCommands: a disk image (or with DISK, test_golden_target.py's whole disk) whose
// volumes are folders. It answers diskutil, hdiutil, bless and the rest from what the commands before did, and does what
// the kit's programs would do to the folders. Nothing is started.
type world struct {
	t      *testing.T
	config *Config
	disk   *diskFake

	mu              sync.Mutex
	calls           []recorded
	volumes         []*fakeVolume
	grouped         bool
	systemCopied    bool
	displacePreboot bool
	esp             string
	attachedRO      map[string]string // device -> mount point for diskutil image attach
	snapshots       []any
	sealed          any
	groupAs         string // the group volgroup makes; empty: Data's UUID, as the real one
	groupSays       string // the group it says it made; empty: the one it made
	groupNothing    bool   // it makes none
	fail            func(argv []string) bool
	before          func(c Call) error // a test's own effect or failure for a command
	lsACL           map[string][]string
}

type fakeVolume struct {
	device, uuid, name, group string
	roles                     []string
	mount, files              string
	writable                  bool
}

func newWorld(t *testing.T, c *Config) *world {
	return &world{t: t, config: c}
}

func (w *world) row(v *fakeVolume) map[string]any {
	row := map[string]any{"DeviceIdentifier": v.device, "VolumeUUID": v.uuid, "APFSVolumeUUID": v.uuid, "Name": v.name,
		"Roles": toList(v.roles), "MountPoint": v.mount, "WritableVolume": v.writable, "APFSContainerReference": "disk71"}
	if v.group != "" {
		row["APFSVolumeGroupID"] = v.group
	}
	if w.sealed != nil && slices.Contains(v.roles, "System") {
		row["Sealed"] = w.sealed
	}
	return row
}

func (w *world) volume(match func(*fakeVolume) bool) *fakeVolume {
	if i := slices.IndexFunc(w.volumes, match); i >= 0 {
		return w.volumes[i]
	}
	return nil
}

func (w *world) work() string { return w.config.Work }

func (w *world) Run(_ context.Context, c Call) ([]byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	a := c.Argv
	w.calls = append(w.calls, recorded{Argv: slices.Clone(a), Env: c.Env, Capture: c.Capture})
	if w.fail != nil && w.fail(a) {
		return nil, failed{a}
	}
	if w.before != nil {
		if err := w.before(c); err != nil {
			return nil, err
		}
	}
	if w.disk != nil {
		if out, ok, err := w.disk.answer(a); ok {
			return out, err
		}
	}
	return w.answer(c)
}

func has(a []string, prefix ...string) bool {
	return len(a) >= len(prefix) && slices.Equal(a[:len(prefix)], prefix)
}

func after(a []string, flag string) string {
	if i := slices.Index(a, flag); i >= 0 && i+1 < len(a) {
		return a[i+1]
	}
	return ""
}

func (w *world) answer(c Call) ([]byte, error) {
	a := c.Argv
	last := a[len(a)-1]
	t := w.t
	switch {
	case has(a, "hdiutil", "attach", "-imagekey"):
		return plistBytes(map[string]any{"system-entities": []any{map[string]any{"dev-entry": "/dev/disk70"}}}), nil
	case has(a, "hdiutil", "attach", "-readonly"):
		return nil, goldenSource(after(a, "-mountpoint"))
	case has(a, "diskutil", "image", "attach"):
		mp := after(a, "--mountPoint")
		if err := goldenSource(mp); err != nil {
			return nil, err
		}
		if w.attachedRO == nil {
			w.attachedRO = map[string]string{}
		}
		w.attachedRO["/dev/disk80"] = mp
		return []byte("/dev/disk80\n/dev/disk81\tEF57347C-0000-11AA-AA11-0030654\n/dev/disk81s1\t41504653-0000-11AA-AA11-0030654\t" + mp + "\n"), nil
	case has(a, "diskutil", "eject"):
		if mp, ok := w.attachedRO[last]; ok {
			delete(w.attachedRO, last)
			return nil, emptied(mp)
		}
		if !strings.HasPrefix(last, "/dev/") {
			return nil, emptied(last)
		}
		return nil, nil
	case has(a, "hdiutil", "info"):
		devs := []any{}
		for _, d := range []string{"/dev/disk70", "/dev/disk70s1", "/dev/disk70s2", "/dev/disk71"} {
			devs = append(devs, map[string]any{"dev-entry": d})
		}
		return plistBytes(map[string]any{"images": []any{map[string]any{"image-path": w.config.Image, "writeable": true, "system-entities": devs}}}), nil
	case has(a, "hdiutil", "detach") && !strings.HasPrefix(last, "/dev/"):
		return nil, emptied(last)
	case has(a, "hdiutil"):
		return nil, nil
	case has(a, "diskutil", "partitionDisk"):
		w.volumes = []*fakeVolume{{device: "disk71s1", uuid: "SYSTEM-UUID", name: "Golden"}}
	case has(a, "diskutil", "apfs", "list", "-plist"):
		if len(a) == 5 && a[4] != "disk71" {
			return plistBytes(map[string]any{"Containers": []any{map[string]any{"ContainerReference": a[4],
				"PhysicalStores": []any{map[string]any{"DeviceIdentifier": "disk0s2"}}}}}), nil
		}
		rows := []any{}
		for _, v := range w.volumes {
			rows = append(rows, w.row(v))
		}
		return plistBytes(map[string]any{"Containers": []any{map[string]any{"ContainerReference": "disk71",
			"PhysicalStores": []any{map[string]any{"DeviceIdentifier": "disk70s2"}}, "Volumes": rows}}}), nil
	case has(a, "diskutil", "apfs", "changeVolumeRole"):
		t.Error("APFS cannot promote an ordinary volume to System")
	case has(a, "diskutil", "apfs", "addVolume"):
		key := map[string]string{"S": "System", "D": "Data", "B": "Preboot", "R": "Recovery", "V": "VM"}[after(a, "-role")]
		if key != "System" && key != "Data" && !w.grouped {
			t.Error("extra volume before group")
		}
		if key == "Data" && !w.systemCopied {
			t.Error("Data created before the Golden System copy")
		}
		n := 0
		for _, v := range w.volumes {
			i, _ := strconv.Atoi(v.device[strings.LastIndex(v.device, "s")+1:])
			n = max(n, i)
		}
		v := &fakeVolume{device: "disk71s" + strconv.Itoa(n+1), uuid: strings.ToUpper(key) + "-UUID", name: a[5], roles: []string{key}}
		w.volumes = append(w.volumes, v)
	case a[0] == "/staged/volgroup":
		if len(a) != 4 || a[1] != "disk71" || len(w.volumes) != 2 || w.volumes[0].device != "disk71s"+a[2] || w.volumes[1].device != "disk71s"+a[3] ||
			w.volumes[0].mount == "" || w.volumes[1].mount != "" {
			t.Errorf("volgroup %v with %d volumes", a[1:], len(w.volumes))
			return nil, failed{a}
		}
		group := cmp.Or(w.groupAs, w.volumes[1].uuid)
		if !w.groupNothing {
			w.volumes[0].group, w.volumes[1].group, w.grouped = group, group, true
		}
		return []byte(cmp.Or(w.groupSays, group) + "\n"), nil
	case has(a, "diskutil", "apfs", "deleteVolume"):
		w.volumes = slices.DeleteFunc(w.volumes, func(v *fakeVolume) bool { return v.device == last })
	case has(a, "diskutil", "mount") || has(a, "mount", "-o"):
		readonly := a[0] == "mount" // mount -o nobrowse,rdonly -t apfs /dev/DEVICE POINT
		device, point := last, after(a, "-mountPoint")
		if readonly {
			device, point = strings.TrimPrefix(a[len(a)-2], "/dev/"), last
		}
		if v := w.volume(func(v *fakeVolume) bool { return v.device == device }); v != nil {
			if v.files != "" && v.files != point { // the volume's files, mounted again elsewhere (a resume)
				if err := copyTree(v.files, point); err != nil {
					return nil, err
				}
			}
			v.mount, v.files, v.writable = point, point, !readonly
		} else if !readonly && strings.HasSuffix(device, "s1") {
			// FSKit ESP mount on Darwin >= 26
			if w.esp != "" && w.esp != point {
				if err := copyTree(w.esp, point); err != nil {
					return nil, err
				}
			}
			w.esp = point
		}
	case has(a, "diskutil", "apfs", "listSnapshots", "-plist"):
		return plistBytes(map[string]any{"Snapshots": w.snapshots}), nil
	case a[0] == "/sbin/mount_msdos": // the ESP's files, mounted again elsewhere (a resume)
		if w.esp != "" && w.esp != last {
			if err := copyTree(w.esp, last); err != nil {
				return nil, err
			}
		}
		w.esp = last
	case has(a, "diskutil", "enableOwnership") && filepath.Base(last) == "esp":
		t.Error("FAT EFI volume does not support Unix ownership")
	case has(a, "diskutil", "unmount"):
		for _, v := range w.volumes {
			if last == v.device || last == v.mount {
				v.mount = ""
			}
		}
	case has(a, "diskutil", "apfs", "updatePreboot"):
		if v := w.volume(func(v *fakeVolume) bool { return slices.Contains(v.roles, "Preboot") }); w.displacePreboot && v != nil {
			v.mount = "/Volumes/UnexpectedPreboot"
		}
	case has(a, "diskutil", "info", "-plist"):
		if a[3] == "/" {
			return plistBytes(map[string]any{"DeviceIdentifier": "disk1s1s1", "APFSContainerReference": "disk1"}), nil
		}
		v := w.volume(func(v *fakeVolume) bool {
			return a[3] == v.device || a[3] == v.uuid || (v.mount != "" && samePath(a[3], v.mount))
		})
		if v == nil {
			return nil, failed{a} // diskutil: no such disk or volume
		}
		return plistBytes(w.row(v)), nil
	case has(a, "rm", "-rf"):
		return nil, os.RemoveAll(a[2])
	case has(a, "ls", "-lde"):
		text := "drwxr-xr-x  2 root  wheel  64 Jan  1 00:00 " + last + "\n"
		for i, e := range w.lsACL[last] {
			text += fmt.Sprintf(" %d: %s\n", i, e)
		}
		return []byte(text), nil
	case has(a, "chmod", "-h", "+a#"):
		if w.lsACL == nil {
			w.lsACL = map[string][]string{}
		}
		w.lsACL[last] = append(w.lsACL[last], a[4])
	case a[0] == "ditto":
		source, target := a[len(a)-2], last
		if source == filepath.Join(w.work(), "filesystem", "System") {
			w.systemCopied = true
		}
		if st, err := os.Stat(source); err == nil && st.IsDir() {
			return nil, copyTree(source, target)
		}
		data, err := os.ReadFile(source)
		if err != nil {
			return nil, err
		}
		return nil, os.WriteFile(target, data, 0o644)
	case has(a, "cp", "-c"):
		data, err := os.ReadFile(a[2])
		if err != nil {
			return nil, err
		}
		return nil, os.WriteFile(a[3], data, 0o644)
	case a[0] == w.config.Python && len(a) > 2 && a[1] == "-I" && a[2] == "-c": // the KDK preparer
		kext := filepath.Join(last, "KDKOnly.kext")
		if err := os.MkdirAll(kext, 0o755); err != nil {
			return nil, err
		}
		return nil, os.WriteFile(filepath.Join(kext, "binary"), []byte("KDK-only driver"), 0o644)
	case has(a, "sh", "-eu") && len(w.config.Hooks) > 0 && a[2] == w.config.Hooks[0].Script:
		kc := filepath.Join(a[3], "System/Library/KernelCollections")
		if err := os.MkdirAll(kc, 0o755); err != nil {
			return nil, err
		}
		for name, text := range map[string]string{"BootKernelExtensions.kc": "authored collection",
			"BootKernelExtensions.kc.elides": "com.apple.iokit.IOPCIFamily\n", "SystemKernelExtensions.kc": "authored system collection"} {
			if err := os.WriteFile(filepath.Join(kc, name), []byte(text), 0o644); err != nil {
				return nil, err
			}
		}
	case has(a, "sh", "-eu") && slices.ContainsFunc(w.config.Hooks, func(h Hook) bool { return h.Script == a[2] }):
		// a later recipe changes the collection; the record keeps darwin27-kernel's bytes
		return nil, os.WriteFile(filepath.Join(a[3], "System/Library/KernelCollections/BootKernelExtensions.kc"), []byte("edited by "+a[2]), 0o644)
	case has(a, "sh", "-eu") && len(w.config.Posts) > 0 && a[2] == w.config.Posts[0].Script:
		output := c.Env["PATCH_OUTPUT_DIR"]
		if st, err := os.Stat(output); err != nil || !st.IsDir() {
			t.Errorf("PATCH_OUTPUT_DIR %q is no folder", output)
		}
		return nil, os.WriteFile(filepath.Join(output, "fixture-producer.json"), []byte(`{"generated": true}`), 0o644)
	case a[0] == "bless" && slices.Contains(a, "--create-snapshot"):
		w.snapshots = append(w.snapshots, map[string]any{"SnapshotName": "com.apple.os.update-FIXTURE",
			"SnapshotUUID": fmt.Sprintf("SNAP-UUID-%d", len(w.snapshots)), "SnapshotXID": int64(7)})
	case a[0] == "bless" && slices.Contains(a, "--label"):
		folder := after(a, "--folder")
		for _, name := range []string{".disk_label", ".disk_label_2x"} {
			if err := os.WriteFile(filepath.Join(folder, name), []byte("new label"), 0o644); err != nil {
				return nil, err
			}
		}
	}
	return nil, nil
}

// copyTree copies SOURCE over TARGET, links as links, as ditto merges a folder into one that is there.
func copyTree(source, target string) error {
	return filepath.WalkDir(source, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(source, p)
		to := filepath.Join(target, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.MkdirAll(to, 0o755)
		case info.Mode()&fs.ModeSymlink != 0:
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			_ = os.Remove(to)
			return os.Symlink(link, to)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		_ = os.Remove(to)
		if err := os.WriteFile(to, data, info.Mode().Perm()); err != nil {
			return err
		}
		var st unix.Stat_t
		if err := unix.Lstat(p, &st); err != nil {
			return err
		}
		return unix.Chmod(to, uint32(st.Mode)&0o7777)
	})
}

// emptied removes everything in DIR and leaves it, as a detached image leaves its mount point.
func emptied(dir string) error {
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if fd, oerr := unix.Open(p, unix.O_EVTONLY|unix.O_SYMLINK, 0); err == nil && oerr == nil {
			_ = unix.Fchflags(fd, 0)
			_ = unix.Close(fd)
		}
		return nil
	})
	names, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, n := range names {
		if err := os.RemoveAll(filepath.Join(dir, n.Name())); err != nil {
			return err
		}
	}
	return nil
}

const (
	cryptexLink  = "../../System/Volumes/Preboot/Cryptexes/OS"
	cryptexValue = "/System/Volumes/Preboot/Cryptexes/Incoming/OS"
)

// goldenSource makes a small macOS 27 System at DIR: what test_golden_pristine.py's fixture has.
func goldenSource(dir string) error {
	put := func(name, text string) error {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		return os.WriteFile(p, []byte(text), 0o644)
	}
	files := map[string]string{
		"System/Library/CoreServices/SystemVersion.plist": `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict><key>ProductVersion</key><string>27.0</string><key>ProductBuildVersion</key><string>26A428</string></dict></plist>
`,
		"System/Library/Extensions/GoldenArm.kext/Contents/Info.plist": "Golden ARM extension",
		"System/Library/Templates/Data/Library/golden-data":            "Golden data, not Tahoe",
		"System/Library/Templates/Data/private/etc/golden.conf":        "Golden settings",
		"usr/share/firmlinks": "/AppleInternal\tAppleInternal\n/Library\tLibrary\n/private\tprivate\n/pkg\tpkg\n/usr/local\tusr/local\n",
		"usr/bin/login":       "login",
	}
	for name, text := range files {
		if err := put(name, text); err != nil {
			return err
		}
	}
	if err := unix.Chmod(filepath.Join(dir, "usr/bin/login"), 0o4555); err != nil {
		return err
	}
	for _, name := range []string{"Library", "private", "pkg", "usr/local", "System/Cryptexes"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			return err
		}
	}
	if err := os.Symlink("private/etc", filepath.Join(dir, "etc")); err != nil {
		return err
	}
	link := filepath.Join(dir, altPath)
	if err := os.Symlink(cryptexLink, link); err != nil {
		return err
	}
	return unix.Lsetxattr(link, altName, []byte(cryptexValue), 0)
}

// testAltName gives the OS cryptex link's attribute a name an ordinary account can set, for one test.
func testAltName(t *testing.T) {
	was := altName
	altName = "hao.test.altlink"
	t.Cleanup(func() { altName = was })
}

// worldBuild is a build of the fixture's configuration in a world of folders.
func worldBuild(t *testing.T, c *Config) (*Build, *world) {
	t.Helper()
	testAltName(t)
	w := newWorld(t, c)
	b := &Build{Config: c, Runner: answering{w}, CheckKit: Unchecked("a test"), VolGroup: "/staged/volgroup", Environ: fixtureEnviron, Source: "test", now: fixedClock(),
		machine: "arm64", darwin: 25, pause: func(context.Context, time.Duration) error { return nil },
		enter: func(mount, _ string) (*os.Root, error) { return os.OpenRoot(mount) }}
	return b, w
}

// inStep runs FN as the one step of a job: a layer needs a step's report.
func inStep(t *testing.T, fn func(ctx context.Context, rep *work.Report) error) error {
	t.Helper()
	plan := work.Plan{Steps: []work.Step{{ID: "one", Name: "one"}}}
	return jobs.Begin(context.Background(), plan, func(run *jobs.Run) error { return run.Step("one", fn) }).Wait()
}

// makeDonors makes the donor folders and the OpenCore partition of test_golden_image.py's setUp, with manifests an
// ordinary account can install.
func makeDonors(t *testing.T, c *Config) {
	t.Helper()
	uid, gid := os.Getuid(), os.Getgid()
	for key, dir := range c.Donors {
		role := map[string]string{"boot": "preboot", "native": "system"}[key]
		if role == "" {
			role = key
		}
		text := key + " source"
		must(t, os.MkdirAll(filepath.Join(dir, "payload", role, "sub"), 0o755))
		must(t, os.WriteFile(filepath.Join(dir, "payload", role, "sub/fixture"), []byte(text), 0o644))
		rows := []any{
			pyjson.New().Set("role", role).Set("path", "sub").Set("kind", "directory").Set("uid", uid).Set("gid", gid).Set("mode", "755").
				Set("flags", "0").Set("mtime_ns", nil).Set("xattrs", pyjson.New()),
			pyjson.New().Set("role", role).Set("path", "sub/fixture").Set("kind", "file").Set("uid", uid).Set("gid", gid).Set("mode", "640").
				Set("flags", "8000").Set("mtime_ns", nil).Set("xattrs", pyjson.New().Set("hao.test.donor", "6b6579")).Set("sha256", work.SHA256([]byte(text))),
			pyjson.New().Set("role", role).Set("path", "sub/link").Set("kind", "symlink").Set("uid", uid).Set("gid", gid).Set("mode", "755").
				Set("flags", "0").Set("mtime_ns", nil).Set("xattrs", pyjson.New()).Set("link_target", "fixture"),
		}
		manifest := pyjson.New().Set("schema", 1).Set("entries", rows).Set("replacement_policy", "replace-maximal-declared-roots")
		must(t, os.WriteFile(filepath.Join(dir, "manifest.json"), pyjson.Dumps(manifest, 2, true), 0o644))
	}
	must(t, os.MkdirAll(filepath.Join(c.ESP, "EFI/OC"), 0o755))
	must(t, os.WriteFile(filepath.Join(c.ESP, "boot.efi"), []byte("authored ESP"), 0o644))
	must(t, os.WriteFile(filepath.Join(c.ESP, "EFI/OC/config.plist"), []byte(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict><key>#Revision</key><dict><key>Original-Model</key><string>FixtureModel</string>
<key>Hardware-Probe</key><data>cHJpdmF0ZSBwcm9iZQ==</data><key>Build</key><integer>7</integer></dict></dict></plist>
`), 0o644))
	kernel := filepath.Join(filepath.Dir(c.ESP), "kernel")
	must(t, os.WriteFile(kernel, []byte("Darwin27 kernel"), 0o644))
	*c = *c.with("kernel", kernel)
	if _, err := os.Stat(c.KDK); err != nil {
		kdkDir := filepath.Join(filepath.Dir(c.ESP), "kdk")
		must(t, os.MkdirAll(filepath.Join(kdkDir, "System/Library/Extensions/KDKOnly.kext"), 0o755))
		must(t, os.WriteFile(filepath.Join(kdkDir, "System/Library/Extensions/KDKOnly.kext/binary"), []byte("KDK-only driver"), 0o644))
		*c = *c.with("kdk", kdkDir)
	}
	if c.Hardware != nil {
		if _, err := os.Stat(c.Hardware.Artifact); err != nil {
			*c = *c.with("hardware", nil)
		}
	}
}
