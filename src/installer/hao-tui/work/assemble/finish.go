package assemble

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// The target's side of a build made on a host (tools/hao/src/waydown.py, the finish): what only the Mac the image is for
// does once its disk holds the system. The firmlinks and the boot snapshot a build Mac left to it, the install record
// on Data, and the start-up disk. An image whose finish this program does not know is refused before anything is done.

const (
	finishKind      = "hao-finish"
	finishBootstrap = "System/Library/CoreServices/boot.efi" // OpenCore's Bootstrap on the EFI partition, as OCLP installs it
	finishFallback  = "EFI/BOOT/BOOTX64.EFI"
	installRecord   = "private/var/db/hao/install-record.json" // on the installed Data volume; hao status, verify, update
	ownOpenCore     = "EFI/OC/config-yours.plist"              // the person's own OpenCore configuration, kept beside hao's
	reportWords     = "Start the installer again; if it stops here again, save a report for developers."
)

// FinishSystem is what a build on an everyday macOS left to the target: the System volume, its firmlinks and the boot
// snapshot that must hold them.
type FinishSystem struct {
	Volume    string      // the APFS volume's UUID
	Firmlinks [][2]string // source in the System, target in Data
	Snapshot  bool
}

// FinishManifest is FINISH.json, schema 1.
type FinishManifest struct {
	Model, Target       string // "": any Mac; the generic image
	Startup             string // opencore: bless the disk's OpenCore; firmware: nothing (a VM or PC starts EFI/BOOT/BOOTX64.EFI)
	Bootstrap, Fallback string
	InstallRecord       *pyjson.Object // written to Data with "disk" set; nil: none
	Restart             bool
	System              *FinishSystem
}

// SystemOf is the manifest's "system" from build.json's "finish", or nil when the build left nothing to the target.
func SystemOf(buildFinish []byte) (*FinishSystem, error) {
	v, err := pyjson.Decode(buildFinish)
	o, _ := v.(*pyjson.Object)
	if err != nil {
		return nil, err
	}
	if o == nil || o.Len() == 0 {
		return nil, nil
	}
	kinds := o.List("kinds")
	s := &FinishSystem{Volume: o.Str("system_volume"), Snapshot: slices.Contains(kinds, any("snapshot"))}
	if slices.Contains(kinds, any("firmlinks")) {
		for _, row := range o.List("firmlinks") {
			pair, _ := row.([]any)
			if len(pair) != 2 {
				return nil, errors.New("a firmlink of the build's finish is no pair")
			}
			src, _ := pair[0].(string)
			dst, _ := pair[1].(string)
			s.Firmlinks = append(s.Firmlinks, [2]string{src, dst})
		}
	}
	return s, nil
}

// ParseFinish reads a finish manifest and refuses one this program cannot carry out, with every reason: an unknown key or
// value means a newer hao made the image, and half a finish is worse than none.
func ParseFinish(data []byte) (*FinishManifest, error) {
	v, err := pyjson.Decode(data)
	m, _ := v.(*pyjson.Object)
	if err != nil || m == nil {
		return nil, errors.New("finish manifest: not a JSON object")
	}
	known := []string{"schema", "kind", "model", "target", "startup", "bootstrap", "fallback", "install_record", "restart"}
	var why []string
	for _, k := range slices.Sorted(slices.Values(m.Keys())) {
		if !slices.Contains(known, k) && k != "system" {
			why = append(why, "unknown key "+k)
		}
	}
	for _, k := range slices.Sorted(slices.Values(known)) {
		if !m.Has(k) {
			why = append(why, "missing key "+k)
		}
	}
	text := func(v any) string { return string(pyjson.Dumps(v, -1, false)) }
	if text(m.Get("schema")) != "1" || m.Str("kind") != finishKind {
		why = append(why, fmt.Sprintf("schema %s kind %s: this hao reads schema 1 %s", text(m.Get("schema")), text(m.Get("kind")), finishKind))
	}
	if s := m.Str("startup"); s != "opencore" && s != "firmware" {
		why = append(why, fmt.Sprintf("startup %s: one of opencore, firmware", text(m.Get("startup"))))
	}
	inside := func(p string) bool {
		return p != "" && !strings.HasPrefix(p, "/") && !slices.Contains(strings.Split(p, "/"), "..")
	}
	for _, k := range []string{"bootstrap", "fallback"} {
		if !inside(m.Str(k)) {
			why = append(why, fmt.Sprintf("%s %s: a path inside the EFI partition", k, text(m.Get(k))))
		}
	}
	if r := m.Get("install_record"); r != nil && m.Obj("install_record") == nil {
		why = append(why, "install_record: an object or null")
	}
	restart, ok := m.Get("restart").(bool)
	if !ok {
		why = append(why, "restart: true or false")
	}
	for _, k := range []string{"model", "target"} {
		if _, ok := m.Get(k).(string); m.Get(k) != nil && !ok {
			why = append(why, k+": a string or null")
		}
	}
	out := &FinishManifest{Model: m.Str("model"), Target: m.Str("target"), Startup: m.Str("startup"), Bootstrap: m.Str("bootstrap"),
		Fallback: m.Str("fallback"), InstallRecord: m.Obj("install_record"), Restart: restart}
	if sys := m.Get("system"); sys != nil {
		s := m.Obj("system")
		if s == nil || !slices.Equal(slices.Sorted(slices.Values(s.Keys())), []string{"firmlinks", "snapshot", "volume"}) {
			why = append(why, `system: {"volume", "firmlinks", "snapshot"} or null`)
		} else {
			out.System = &FinishSystem{Volume: s.Str("volume")}
			if len(out.System.Volume) != 36 {
				why = append(why, fmt.Sprintf("system volume %s: an APFS volume UUID", text(s.Get("volume"))))
			}
			snapshot, ok := s.Get("snapshot").(bool)
			if out.System.Snapshot = snapshot; !ok {
				why = append(why, "system snapshot: true or false")
			}
			links, ok := s.Get("firmlinks").([]any)
			if !ok {
				why = append(why, "system firmlinks: a list")
			}
			for _, row := range links {
				pair, _ := row.([]any)
				var src, dst string
				if len(pair) == 2 {
					src, _ = pair[0].(string)
					dst, _ = pair[1].(string)
				}
				if !strings.HasPrefix(src, "/") || src == "/" || slices.Contains(strings.Split(src, "/"), "..") || !inside(dst) {
					why = append(why, fmt.Sprintf(`system firmlink %s: ["/absolute/in/System", "relative/in/Data"]`, text(row)))
					continue
				}
				out.System.Firmlinks = append(out.System.Firmlinks, [2]string{src, dst})
			}
			if len(links) > 0 && !snapshot {
				why = append(why, "system: firmlinks need the snapshot (the boot snapshot must hold them)")
			}
		}
	}
	if len(why) > 0 {
		return nil, &work.Stop{What: "this installer cannot finish this image", Why: strings.Join(why, "; "), Left: "nothing was written",
			Do: []string{"Use the installer made with the same hao release."}}
	}
	return out, nil
}

// Finisher finishes an installed disk.
type Finisher struct {
	Runner Runner
	Disk   string // disk0: the disk that was written
	// FL is the firmlink tool, by its whole path: needed when the build left firmlinks.
	FL string

	enter func(mount, device string) (*os.Root, error)
	cmd   *commands
}

func (f *Finisher) tools() *commands {
	if f.cmd == nil {
		f.cmd = &commands{runner: f.Runner, now: func() (t time.Time) { return t }}
	}
	if f.enter == nil {
		f.enter = enterVolume
	}
	return f.cmd
}

// Finish does what only the target does once the disk holds the system: what the build left to it, the install record,
// then the start-up disk. A nil manifest is an image without one: OpenCore is blessed and no record written. It returns
// whether the Mac will start the disk.
func (f *Finisher) Finish(ctx context.Context, rep *work.Report, m *FinishManifest) (bool, error) {
	if m == nil {
		m = &FinishManifest{Startup: "opencore", Bootstrap: finishBootstrap, Fallback: finishFallback, Restart: true}
	}
	f.Disk = engine.Normalize(f.Disk)
	if m.System != nil {
		if err := f.system(ctx, rep, m.System); err != nil {
			return false, err
		}
	}
	if m.InstallRecord != nil {
		record := pyjson.Clone(m.InstallRecord).(*pyjson.Object)
		f.record(ctx, rep, record.Set("disk", f.Disk))
	}
	if m.Startup == "firmware" {
		rep.Log(work.Info, "start-up disk: the firmware starts "+m.Fallback+" (no bless on a VM or PC)")
		return true, nil
	}
	return f.startupDisk(ctx, rep, m.Bootstrap, m.Fallback), nil
}

// system mounts the System volume (found by its UUID) read-write, sets each firmlink as golden-pristine.sh sets it, takes
// the boot snapshot, and unmounts. Any failure stops: the disk is written but would not start as it was built.
func (f *Finisher) system(ctx context.Context, rep *work.Report, s *FinishSystem) (err error) {
	t := f.tools()
	notRun := "The disk is written but its last steps did not run."
	stop := func(what string, cause error) error {
		return &work.Stop{What: what, Left: notRun, Do: []string{reportWords}, Err: cause}
	}
	info, err := t.plist(ctx, "diskutil", "info", "-plist", s.Volume)
	if err != nil || info.Str("DeviceIdentifier") == "" || !strings.EqualFold(info.Str("VolumeUUID"), s.Volume) {
		return stop("the new System volume was not found", err)
	}
	device := info.Str("DeviceIdentifier")
	if !onDiskContainer(ctx, t, device, f.Disk) {
		return stop("the new System volume is not on the disk that was written", nil)
	}
	if len(s.Firmlinks) > 0 && f.FL == "" {
		return stop("this installer has no firmlink tool", nil)
	}
	mount, err := os.MkdirTemp("", "hao-system-")
	if err != nil {
		return stop("the new System volume could not be opened", err)
	}
	// A Recovery mounts the new volumes as soon as they are written (/Volumes/macOS); mount_apfs refuses a second mount (75).
	_ = t.run(ctx, "diskutil", "unmount", device)
	if err := t.run(ctx, "mount", "-t", "apfs", "-o", "nobrowse", "/dev/"+device, mount); err != nil {
		return stop("the new System volume could not be opened", err)
	}
	defer func() { // also after a stop
		_, uerr := t.call(context.WithoutCancel(ctx), Call{Argv: []string{"umount", mount}, Limit: unmountLimit})
		if uerr == nil {
			_ = os.Remove(mount)
		}
		if err == nil && uerr != nil {
			err = stop("the new System volume could not be closed", uerr)
		}
	}()
	for _, link := range s.Firmlinks {
		if _, err := t.call(ctx, Call{Argv: []string{f.FL, "set", mount + link[0], link[1]}, Env: map[string]string{"PATH": toolPath}}); err != nil {
			return stop("a system link could not be set ("+link[0]+")", err)
		}
	}
	if len(s.Firmlinks) > 0 {
		rep.Log(work.Info, fmt.Sprintf("system links: %d set", len(s.Firmlinks)))
	}
	if s.Snapshot {
		if err := t.run(ctx, snapshotCommand(mount, "x86_64")...); err != nil {
			return stop("the start-up snapshot could not be made", err)
		}
	}
	return nil
}

// onDiskContainer reports whether DEVICE is a volume of an APFS container whose store is on DISK.
func onDiskContainer(ctx context.Context, t *commands, device, disk string) bool {
	return volumeByRole(ctx, t, disk, func(v engine.Dict) bool { return v.Str("DeviceIdentifier") == device }) != ""
}

// volumeByRole is the device of the first volume PICK takes in the container on DISK, or "".
func volumeByRole(ctx context.Context, t *commands, disk string, pick func(engine.Dict) bool) string {
	list, err := t.plist(ctx, "diskutil", "apfs", "list", "-plist")
	if err != nil {
		return ""
	}
	for _, c := range list.List("Containers") {
		row := engine.AsDict(c)
		on := false
		for _, s := range row.List("PhysicalStores") {
			on = on || engine.OnDisk(engine.AsDict(s).Str("DeviceIdentifier"), disk)
		}
		if !on {
			continue
		}
		for _, v := range row.List("Volumes") {
			if vol := engine.AsDict(v); pick(vol) {
				return vol.Str("DeviceIdentifier")
			}
		}
	}
	return ""
}

func hasRole(role string) func(engine.Dict) bool {
	return func(v engine.Dict) bool { return slices.Contains(v.List("Roles"), any(role)) }
}

// mounted is DEVICE's mount point, mounting it when it is not; HERE says this call mounted it.
func (f *Finisher) mounted(ctx context.Context, device string) (mount string, here bool) {
	t := f.tools()
	info, err := t.plist(ctx, "diskutil", "info", "-plist", device)
	if err != nil {
		return "", false
	}
	if mount = info.Str("MountPoint"); mount != "" {
		return mount, false
	}
	_ = t.run(ctx, "diskutil", "mount", device)
	if info, err = t.plist(ctx, "diskutil", "info", "-plist", device); err != nil {
		return "", true
	}
	return info.Str("MountPoint"), true
}

// record writes the install record on the installed Data volume, root:wheel 0644. A failure is a warning and no stop:
// the system is installed.
func (f *Finisher) record(ctx context.Context, rep *work.Report, record *pyjson.Object) {
	t := f.tools()
	warn := func(why string) {
		rep.Log(work.Warn, "the install record was not written ("+why+"): hao status will not know this install")
	}
	device := volumeByRole(ctx, t, f.Disk, hasRole("Data"))
	if device == "" {
		warn("no Data volume found on /dev/" + f.Disk)
		return
	}
	mount, here := f.mounted(ctx, device)
	if here {
		defer func() { _ = t.run(context.WithoutCancel(ctx), "diskutil", "unmount", device) }()
	}
	if mount == "" {
		warn("the Data volume could not be opened")
		return
	}
	root, err := f.enter(mount, device)
	if err != nil {
		warn(err.Error())
		return
	}
	defer root.Close()
	tmp := strings.TrimSuffix(installRecord, ".json") + ".tmp"
	err = root.MkdirAll(path.Dir(installRecord), 0o755)
	if err == nil {
		_ = root.Remove(tmp)
		err = root.WriteFile(tmp, append(pyjson.Dumps(record, 1, true), '\n'), 0o644)
	}
	if err == nil {
		err = root.Chmod(tmp, 0o644)
	}
	if err == nil {
		err = asRoot(func() error { return root.Lchown(tmp, 0, 0) })
	}
	if err == nil {
		err = root.Rename(tmp, installRecord)
	}
	if err != nil {
		warn(err.Error())
		return
	}
	rep.Log(work.Info, "install record: /"+installRecord)
}

// startupDisk blesses the OpenCore Bootstrap on the disk's EFI partition, so a Mac with another startable disk starts
// hao's macOS. A Mac with only this disk finds the Bootstrap by itself, so a failure is a warning. It returns whether it
// was blessed.
func (f *Finisher) startupDisk(ctx context.Context, rep *work.Report, bootstrap, fallback string) bool {
	t := f.tools()
	esp := ""
	if list, err := t.plist(ctx, "diskutil", "list", "-plist", f.Disk); err == nil {
		if all := list.List("AllDisksAndPartitions"); len(all) > 0 {
			for _, p := range engine.AsDict(all[0]).List("Partitions") {
				if part := engine.AsDict(p); part.Str("Content") == "EFI" && esp == "" {
					esp = part.Str("DeviceIdentifier")
				}
			}
		}
	}
	if esp == "" || !engine.OnDisk(esp, f.Disk) {
		rep.Log(work.Warn, "the start-up disk was not set (no EFI partition found on /dev/"+f.Disk+"): choose it in the Option picker")
		return false
	}
	_ = t.run(ctx, "diskutil", "mount", esp)
	mount := ""
	if info, err := t.plist(ctx, "diskutil", "info", "-plist", esp); err == nil {
		mount = info.Str("MountPoint")
	}
	blessed := false
	var own bool
	if mount != "" {
		if root, err := f.enter(mount, esp); err == nil {
			target := bootstrap
			if _, err := root.Stat(bootstrap); err != nil {
				if _, err := root.Stat(fallback); err == nil {
					target = fallback // the generic layout (VMs, PCs): no Apple-style Bootstrap
				}
			}
			_, yerr := root.Stat(ownOpenCore)
			own = yerr == nil
			blessed = t.run(ctx, "bless", "--mount", mount, "--file", mount+"/"+target, "--setBoot") == nil
			if blessed && own {
				f.openCoreDefault(ctx, rep, root)
			}
			root.Close()
		}
	}
	if !blessed {
		rep.Log(work.Warn, "the start-up disk was not set (bless on /dev/"+esp+" failed): choose it in the Option picker")
		return false
	}
	rep.Log(work.Info, "start-up disk: OpenCore on /dev/"+esp)
	return true
}

// openCoreDefault is for a person's own OpenCore (a PC): macOS becomes its default entry, or its picker counts down to
// the first entry it lists, which is the USB installer while that is plugged in. Only when its configuration has
// RequestBootVarRouting, which keeps the value in OpenCore's own NVRAM space: without it bless would name the APFS volume
// to the firmware itself. A failure is a warning: the picker still lists macOS.
func (f *Finisher) openCoreDefault(ctx context.Context, rep *work.Report, esp *os.Root) {
	t := f.tools()
	routing := false
	if data, err := rootFile(esp, "EFI/OC/config.plist", 64<<20); err == nil {
		if config, err := readPlist(data); err == nil {
			uefi, _ := config["UEFI"].(map[string]any)
			quirks, _ := uefi["Quirks"].(map[string]any)
			routing, _ = quirks["RequestBootVarRouting"].(bool)
		}
	}
	if !routing {
		rep.Log(work.Info, "OpenCore default: yours (RequestBootVarRouting is off): choose macOS in its picker")
		return
	}
	device := volumeByRole(ctx, t, f.Disk, hasRole("System"))
	ok := false
	if device != "" {
		mount, here := f.mounted(ctx, device)
		if mount != "" {
			ok = t.run(ctx, "bless", "--mount", mount, "--setBoot") == nil
		}
		if here {
			_ = t.run(context.WithoutCancel(ctx), "diskutil", "unmount", device)
		}
	}
	if !ok {
		rep.Log(work.Warn, "OpenCore's default entry was not set: choose macOS in its picker")
		return
	}
	rep.Log(work.Info, "OpenCore default: macOS (/dev/"+device+")")
}

// FinishJSON is the manifest as FINISH.json has it (waydown.encode).
func (m *FinishManifest) FinishJSON() []byte {
	null := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	o := pyjson.New().Set("schema", 1).Set("kind", finishKind).Set("model", null(m.Model)).Set("target", null(m.Target)).
		Set("startup", m.Startup).Set("bootstrap", m.Bootstrap).Set("fallback", m.Fallback).Set("restart", m.Restart)
	if m.InstallRecord != nil {
		o.Set("install_record", m.InstallRecord)
	} else {
		o.Set("install_record", nil)
	}
	if s := m.System; s != nil {
		links := []any{}
		for _, l := range s.Firmlinks {
			links = append(links, []any{l[0], l[1]})
		}
		o.Set("system", pyjson.New().Set("volume", s.Volume).Set("firmlinks", links).Set("snapshot", s.Snapshot))
	}
	return append(pyjson.Dumps(o, 1, true), '\n')
}
