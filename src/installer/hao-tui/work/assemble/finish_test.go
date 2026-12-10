package assemble

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

const finishUUID = "11111111-2222-3333-4444-555555555555"

func goodFinish() *pyjson.Object {
	return pyjson.New().Set("schema", 1).Set("kind", "hao-finish").Set("model", "MacBookPro9,2").Set("target", "mbp92").
		Set("startup", "opencore").Set("bootstrap", finishBootstrap).Set("fallback", finishFallback).Set("install_record", nil).Set("restart", true)
}

func goodSystem() *pyjson.Object {
	return pyjson.New().Set("volume", finishUUID).Set("snapshot", true).
		Set("firmlinks", []any{[]any{"/Applications", "Applications"}, []any{"/Users", "Users"}})
}

func TestTheFinishManifestIsKnownOrRefused(t *testing.T) {
	m, err := ParseFinish(pyjson.Dumps(goodFinish().Set("system", goodSystem()), -1, false))
	must(t, err)
	if m.Model != "MacBookPro9,2" || !m.Restart || m.System.Volume != finishUUID || !m.System.Snapshot ||
		!reflect.DeepEqual(m.System.Firmlinks, [][2]string{{"/Applications", "Applications"}, {"/Users", "Users"}}) {
		t.Fatalf("manifest: %+v %+v", m, m.System)
	}
	back, err := ParseFinish(m.FinishJSON())
	must(t, err)
	if !reflect.DeepEqual(back.System, m.System) || back.Startup != "opencore" {
		t.Fatal("it does not read back as it is written")
	}
	if m, err := ParseFinish(pyjson.Dumps(goodFinish(), -1, false)); err != nil || m.System != nil {
		t.Fatalf("without a system: %v", err)
	}
	for why, bad := range map[string]*pyjson.Object{
		"unknown key seal":           goodFinish().Set("seal", true),
		"missing key restart":        func() *pyjson.Object { o := goodFinish(); o.Del("restart"); return o }(),
		"this hao reads schema 1":    goodFinish().Set("schema", 2),
		"startup":                    goodFinish().Set("startup", "grub"),
		"a path inside the EFI":      goodFinish().Set("bootstrap", "/System/boot.efi"),
		"fallback":                   goodFinish().Set("fallback", "EFI/../../x"),
		"install_record: an object":  goodFinish().Set("install_record", "yes"),
		"restart: true or false":     goodFinish().Set("restart", "yes"),
		"model: a string or null":    goodFinish().Set("model", 9),
		"need the snapshot":          goodFinish().Set("system", goodSystem().Set("snapshot", false)),
		"system firmlink":            goodFinish().Set("system", goodSystem().Set("firmlinks", []any{[]any{"Applications", "Applications"}})),
		`system firmlink ["/a"`:      goodFinish().Set("system", goodSystem().Set("firmlinks", []any{[]any{"/a", "../b"}})),
		"an APFS volume UUID":        goodFinish().Set("system", goodSystem().Set("volume", "disk1s1")),
		`system: {"volume"`:          goodFinish().Set("system", pyjson.New().Set("volume", finishUUID)),
		"system firmlinks: a list":   goodFinish().Set("system", goodSystem().Set("firmlinks", "none")),
		"system snapshot: true or f": goodFinish().Set("system", goodSystem().Set("snapshot", "yes")),
	} {
		_, err := ParseFinish(pyjson.Dumps(bad, -1, false))
		var stop *work.Stop
		if !errors.As(err, &stop) || !strings.Contains(stop.Why, why) || stop.What != "this installer cannot finish this image" {
			t.Errorf("want %q, got %v", why, err)
		}
	}
	if _, err := ParseFinish([]byte("[]")); err == nil {
		t.Error("a list was taken for a manifest")
	}
	s, err := SystemOf([]byte(`{"kinds": ["firmlinks", "snapshot"], "system_volume": "` + finishUUID + `", "label": "macOS",
		"firmlinks": [["/Applications", "Applications"], ["/Users", "Users"]]}`))
	must(t, err)
	if !reflect.DeepEqual(s, m.System) {
		t.Fatalf("from build.json: %+v", s)
	}
	if s, err := SystemOf([]byte("null")); err != nil || s != nil {
		t.Fatalf("a build that left nothing: %v %v", s, err)
	}
	if s, _ := SystemOf([]byte(`{"kinds": ["snapshot"], "system_volume": "` + finishUUID + `", "firmlinks": [["/a", "a"]]}`)); len(s.Firmlinks) != 0 || !s.Snapshot {
		t.Fatalf("only the snapshot left: %+v", s)
	}
}

// installed is a disk after the image was written: disk3 with its EFI partition and a container with System and Data,
// whose volumes are folders.
type installedDisk struct {
	dir     string
	calls   []string
	mounted map[string]string
	fail    func(string) bool
}

func (d *installedDisk) Run(_ context.Context, c Call) ([]byte, error) {
	line := strings.Join(c.Argv, " ")
	d.calls = append(d.calls, line)
	if d.fail != nil && d.fail(line) {
		return nil, failed{c.Argv}
	}
	a := c.Argv
	switch {
	case has(a, "diskutil", "info", "-plist"):
		devices := map[string]string{finishUUID: "disk4s1", "disk4s1": "disk4s1", "disk4s2": "disk4s2", "disk3s1": "disk3s1"}
		dev, ok := devices[a[3]]
		if !ok {
			return nil, failed{a}
		}
		row := map[string]any{"DeviceIdentifier": dev, "MountPoint": d.mounted[dev]}
		if dev == "disk4s1" {
			row["VolumeUUID"] = finishUUID
		}
		return plistBytes(row), nil
	case has(a, "diskutil", "apfs", "list", "-plist"):
		return plistBytes(map[string]any{"Containers": []any{
			map[string]any{"ContainerReference": "disk1", "PhysicalStores": []any{map[string]any{"DeviceIdentifier": "disk0s2"}},
				"Volumes": []any{map[string]any{"DeviceIdentifier": "disk1s5", "Roles": []any{"Data"}}}},
			map[string]any{"ContainerReference": "disk4", "PhysicalStores": []any{map[string]any{"DeviceIdentifier": "disk3s2"}},
				"Volumes": []any{map[string]any{"DeviceIdentifier": "disk4s1", "Roles": []any{"System"}}, map[string]any{"DeviceIdentifier": "disk4s2", "Roles": []any{"Data"}}}},
		}}), nil
	case has(a, "diskutil", "list", "-plist", "disk3"):
		return plistBytes(map[string]any{"AllDisksAndPartitions": []any{map[string]any{"Partitions": []any{
			map[string]any{"DeviceIdentifier": "disk3s1", "Content": "EFI"}, map[string]any{"DeviceIdentifier": "disk3s2", "Content": "Apple_APFS"}}}}}), nil
	case has(a, "diskutil", "mount"):
		d.mounted[a[2]] = filepath.Join(d.dir, a[2])
	case has(a, "diskutil", "unmount"):
		delete(d.mounted, a[2])
	}
	return nil, nil
}

func newInstalled(t *testing.T) (*installedDisk, *Finisher) {
	d := &installedDisk{dir: t.TempDir(), mounted: map[string]string{}}
	for _, dev := range []string{"disk3s1", "disk4s2"} {
		must(t, os.MkdirAll(filepath.Join(d.dir, dev), 0o755))
	}
	must(t, os.MkdirAll(filepath.Join(d.dir, "disk3s1/System/Library/CoreServices"), 0o755))
	must(t, os.WriteFile(filepath.Join(d.dir, "disk3s1", finishBootstrap), []byte("OpenCore"), 0o644))
	f := &Finisher{Runner: d, Disk: "/dev/disk3", FL: "/usr/local/hao/bin/fl", enter: func(mount, _ string) (*os.Root, error) { return os.OpenRoot(mount) }}
	return d, f
}

func finished(t *testing.T, f *Finisher, m *FinishManifest) (blessed bool, err error) {
	t.Helper()
	err = inStep(t, func(ctx context.Context, rep *work.Report) error {
		var ferr error
		blessed, ferr = f.Finish(ctx, rep, m)
		return ferr
	})
	return blessed, err
}

func TestTheFinishRunsFirmlinksThenTheSnapshotThenTheRest(t *testing.T) {
	d, f := newInstalled(t)
	m, err := ParseFinish(pyjson.Dumps(goodFinish().Set("system", goodSystem()).Set("install_record", pyjson.New().Set("release", "v0.0.1")), -1, false))
	must(t, err)
	blessed, err := finished(t, f, m)
	must(t, err)
	if !blessed {
		t.Fatal("not blessed")
	}
	var mount string
	for _, c := range d.calls {
		if rest, ok := strings.CutPrefix(c, "mount -t apfs -o nobrowse /dev/disk4s1 "); ok {
			mount = rest
		}
	}
	esp := filepath.Join(d.dir, "disk3s1")
	want := []string{
		"diskutil info -plist " + finishUUID,
		"diskutil apfs list -plist", // the volume is on the disk that was written
		"diskutil unmount disk4s1",  // a Recovery has already mounted it
		"mount -t apfs -o nobrowse /dev/disk4s1 " + mount,
		"/usr/local/hao/bin/fl set " + mount + "/Applications Applications",
		"/usr/local/hao/bin/fl set " + mount + "/Users Users",
		"bless --folder " + mount + "/System/Library/CoreServices --bootefi --create-snapshot",
		"umount " + mount,
		"diskutil apfs list -plist",
		"diskutil info -plist disk4s2", "diskutil mount disk4s2", "diskutil info -plist disk4s2",
		"diskutil unmount disk4s2",
		"diskutil list -plist disk3",
		"diskutil mount disk3s1", "diskutil info -plist disk3s1",
		"bless --mount " + esp + " --file " + esp + "/" + finishBootstrap + " --setBoot",
	}
	if !reflect.DeepEqual(d.calls, want) {
		t.Fatalf("commands:\n%s", strings.Join(d.calls, "\n"))
	}
	if mount == "" || !strings.Contains(mount, "hao-system-") {
		t.Fatalf("mount %q", mount)
	}
	if _, err := os.Stat(mount); err == nil {
		t.Error("the mount point is still there")
	}
	record := read(t, d.dir, "disk4s2", installRecord)
	if record != "{\n \"disk\": \"disk3\",\n \"release\": \"v0.0.1\"\n}\n" {
		t.Fatalf("the install record: %q", record)
	}
}

func TestAFinishThatFailsSaysTheDiskIsNotAsBuilt(t *testing.T) {
	system := &FinishManifest{Startup: "opencore", Bootstrap: finishBootstrap, Fallback: finishFallback,
		System: &FinishSystem{Volume: finishUUID, Snapshot: true, Firmlinks: [][2]string{{"/Users", "Users"}}}}
	for what, fail := range map[string]string{
		"the new System volume was not found":       "diskutil info -plist " + finishUUID,
		"the new System volume could not be opened": "mount -t apfs",
		"a system link could not be set (/Users)":   "/usr/local/hao/bin/fl set",
		"the start-up snapshot could not be made":   "bless --folder",
		"the new System volume could not be closed": "umount ",
	} {
		d, f := newInstalled(t)
		d.fail = func(line string) bool { return strings.HasPrefix(line, fail) }
		_, err := finished(t, f, system)
		var stop *work.Stop
		if !errors.As(err, &stop) || stop.What != what || !strings.Contains(stop.Left, "last steps did not run") {
			t.Errorf("%s: got %v", what, err)
		}
		if strings.HasPrefix(fail, "/usr") || strings.HasPrefix(fail, "bless") { // unmounted whatever happens
			if last := d.calls[len(d.calls)-1]; !strings.HasPrefix(last, "umount ") {
				t.Errorf("%s: the System was left mounted: %s", what, last)
			}
		}
		for _, c := range d.calls {
			if strings.Contains(c, "--setBoot") {
				t.Errorf("%s: the disk was blessed after a failed finish", what)
			}
		}
	}
	// a volume with the UUID on another disk is not touched
	d, f := newInstalled(t)
	f.Disk = "disk9"
	if _, err := finished(t, f, system); err == nil || !strings.Contains(err.Error(), "not on the disk that was written") {
		t.Fatalf("another disk: %v", err)
	}
	if len(d.calls) != 2 {
		t.Fatalf("commands: %v", d.calls)
	}
	// firmlinks without a tool
	_, f = newInstalled(t)
	f.FL = ""
	if _, err := finished(t, f, system); err == nil || !strings.Contains(err.Error(), "no firmlink tool") {
		t.Fatalf("without fl: %v", err)
	}
}

func TestTheStartupDisk(t *testing.T) {
	// firmware: nothing is blessed
	d, f := newInstalled(t)
	blessed, err := finished(t, f, &FinishManifest{Startup: "firmware", Bootstrap: finishBootstrap, Fallback: finishFallback})
	if err != nil || !blessed || len(d.calls) != 0 {
		t.Fatalf("firmware: %v %v %v", blessed, err, d.calls)
	}
	// no Bootstrap, the fallback is there
	d, f = newInstalled(t)
	esp := filepath.Join(d.dir, "disk3s1")
	must(t, os.Remove(filepath.Join(esp, finishBootstrap)))
	must(t, os.MkdirAll(filepath.Join(esp, "EFI/BOOT"), 0o755))
	must(t, os.WriteFile(filepath.Join(esp, finishFallback), []byte("x"), 0o644))
	if blessed, err := finished(t, f, nil); err != nil || !blessed || d.calls[len(d.calls)-1] != "bless --mount "+esp+" --file "+esp+"/"+finishFallback+" --setBoot" {
		t.Fatalf("the fallback: %v %v", err, d.calls)
	}
	// bless fails: a warning, no stop, and the Mac is not said to start the disk
	d, f = newInstalled(t)
	d.fail = func(line string) bool { return strings.HasPrefix(line, "bless") }
	if blessed, err := finished(t, f, nil); err != nil || blessed {
		t.Fatalf("a failed bless: %v %v", blessed, err)
	}
	// a person's own OpenCore with RequestBootVarRouting: macOS becomes its default entry
	d, f = newInstalled(t)
	esp = filepath.Join(d.dir, "disk3s1")
	must(t, os.MkdirAll(filepath.Join(esp, "EFI/OC"), 0o755))
	must(t, os.WriteFile(filepath.Join(esp, ownOpenCore), []byte("yours"), 0o644))
	must(t, os.WriteFile(filepath.Join(esp, "EFI/OC/config.plist"), []byte(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict><key>UEFI</key><dict><key>Quirks</key><dict><key>RequestBootVarRouting</key><true/></dict></dict></dict></plist>`), 0o644))
	must(t, os.MkdirAll(filepath.Join(d.dir, "disk4s1"), 0o755))
	if blessed, err := finished(t, f, nil); err != nil || !blessed {
		t.Fatalf("an own OpenCore: %v", err)
	}
	system := filepath.Join(d.dir, "disk4s1")
	if n := len(d.calls); d.calls[n-2] != "bless --mount "+system+" --setBoot" || d.calls[n-1] != "diskutil unmount disk4s1" {
		t.Fatalf("an own OpenCore: %v", d.calls)
	}
}
