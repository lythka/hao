package root

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// The installer's volumes, as tools/hao/src/stick.py names them.
const (
	efiName  = "EFI"
	bootName = "HAOBOOT"
	kitName  = "HAO"
)

const (
	partitionLimit = 20 * time.Minute // a slow drive takes minutes; a dead one never answers
	partitionGrace = 30 * time.Second // a partition map written to its end is better than half of one
	settleTries    = 20               // macOS names a new disk's parts a moment after the command that made them has ended
	settlePause    = 500 * time.Millisecond
	ejectTries     = 5
	ejectPause     = 2 * time.Second // Spotlight lets go of a new volume after a moment
)

const (
	untouched = "nothing was erased"
	holdsNone = "the drive may be erased already and holds no installer"
)

// drives erases and ejects. The root helper has one for real drives; the app has one, without root, for an image file.
type drives struct {
	run    runner
	owner  int                                               // who gets the volumes
	root   bool                                              // this process is root, and the drive is a real one
	refuse func(ctx context.Context, q *eraseRequest) string // why the drive may not be erased now
	hold   func(disk string) (held, error)                   // openDisk
	enter  func(v work.Volume) (folder, error)               // openVolume
	pause  func(ctx context.Context, d time.Duration) error  // sleep
	made   *made
}

// made is the drive this process erased: the only one it ejects.
type made struct {
	disk string
	id   engine.Identity
}

// held is a disk kept open. One that was pulled out never answers again, even when its number belongs to another disk.
type held interface {
	answers() error
	Close() error
}

type openedDisk struct{ *os.File }

func openDisk(disk string) (held, error) {
	f, err := os.OpenFile("/dev/r"+disk, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	return openedDisk{f}, nil
}

func (d openedDisk) answers() error {
	_, err := d.ReadAt(make([]byte, 4096), 0)
	return err
}

// confirmed is the rule for real drives: the one the person confirmed, checked by this process with its own questions, and
// never one that holds ALSO.
func confirmed(run runner, also ...string) func(context.Context, *eraseRequest) string {
	return func(ctx context.Context, q *eraseRequest) string {
		return engine.Recheck(ctx, run, q.Disk, q.Expect, engine.External, q.Minimum, append(slices.Clone(q.Sources), also...)...)
	}
}

func notErased(why string, err error) error {
	return &work.Stop{What: "the USB drive was not erased", Why: why, Left: untouched, Err: err,
		Do: []string{"Check the drive is plugged in, then choose it again."}}
}

// erase checks the drive, erases it and returns its three volumes, mounted.
func (d *drives) erase(ctx context.Context, q *eraseRequest) (work.Volumes, error) {
	var none work.Volumes
	if err := q.check(); err != nil {
		return none, notErased(err.Error(), err)
	}
	dev, err := d.hold(q.Disk)
	if err != nil {
		return none, notErased("the drive could not be opened", err)
	}
	defer dev.Close()
	why := d.refuse(ctx, q)
	if err := context.Cause(ctx); err != nil {
		return none, &work.Stop{What: "erasing the USB drive was stopped", Left: untouched, Err: err}
	}
	if why != "" {
		return none, notErased(why, nil)
	}
	// Nobody may be using the drive any more. This takes seconds, so the drive is asked once more after it: as long as it
	// answers, the disk with this number is the one that was checked.
	_, _ = d.run.Run(ctx, "diskutil", "unmountDisk", "force", "/dev/"+q.Disk)
	if err := dev.answers(); err != nil {
		return none, notErased("the drive stopped answering. Was it unplugged?", err)
	}
	if err := context.Cause(ctx); err != nil {
		return none, &work.Stop{What: "erasing the USB drive was stopped", Left: untouched, Err: err}
	}
	dev.Close() // diskutil cannot partition a disk somebody has open
	_, err = d.run(ctx, call{argv: []string{"diskutil", "partitionDisk", "/dev/" + q.Disk, "GPT",
		"MS-DOS", bootName, strconv.Itoa(q.BootMB) + "M", "JHFS+", kitName, "R"}, limit: partitionLimit, grace: partitionGrace})
	if err != nil {
		return none, broken(ctx, "the USB drive could not be erased", err)
	}
	id, err := engine.IdentityOf(context.WithoutCancel(ctx), d.run, q.Disk) // also after a cancel: release needs it
	if err != nil {
		return none, broken(ctx, "the erased USB drive could not be read", err)
	}
	d.made = &made{disk: q.Disk, id: id}
	var vols work.Volumes
	err = settled(ctx, d.pause, func() (err error) { vols, err = d.volumes(ctx, q.Disk); return err })
	if err != nil {
		return none, broken(ctx, "the erased USB drive could not be opened", err)
	}
	if d.made.id, err = engine.IdentityOf(ctx, d.run, q.Disk); err != nil { // now that every partition is listed
		return none, broken(ctx, "the erased USB drive could not be read", err)
	}
	return vols, nil
}

// broken is a failure once the erase has begun.
func broken(ctx context.Context, what string, err error) error {
	if cause := context.Cause(ctx); cause != nil {
		return &work.Stop{What: "erasing the USB drive was stopped", Left: holdsNone, Err: errors.Join(cause, err),
			Do: []string{"Make the installer again. The downloads are kept."}}
	}
	return &work.Stop{What: what, Why: reason(err), Left: holdsNone, Err: err,
		Do: []string{"Plug the drive straight into this Mac and make the installer again. The downloads are kept.", "If it fails again, use another drive."}}
}

// reason is what a tool said, without its command line.
func reason(err error) string {
	var c *engine.CommandError
	if errors.As(err, &c) {
		said := strings.Split(c.Stderr, "\n")
		for _, line := range slices.Backward(said) {
			if line = strings.TrimSpace(line); line != "" && !strings.Contains(line, "is deprecated") {
				return line
			}
		}
		return c.Err.Error()
	}
	return err.Error()
}

// volumes finds EFI, HAOBOOT and HAO on DISK, exactly those and in this order, mounts what is not mounted and hands them to
// their owner.
func (d *drives) volumes(ctx context.Context, disk string) (work.Volumes, error) {
	var vols work.Volumes
	list, err := d.plist(ctx, "diskutil", "list", "-plist", disk)
	if err != nil {
		return vols, err
	}
	var parts []any
	if all := list.List("AllDisksAndPartitions"); len(all) == 1 {
		parts = engine.AsDict(all[0]).List("Partitions")
	}
	into := []struct {
		name string
		vol  *work.Volume
	}{{efiName, &vols.EFI}, {bootName, &vols.Boot}, {kitName, &vols.Kit}}
	if len(parts) != len(into) {
		return vols, fmt.Errorf("the drive has %d partitions and not three", len(parts))
	}
	for i, p := range into {
		part := engine.AsDict(parts[i])
		name := part.Str("VolumeName")
		if part.Str("Content") == "EFI" {
			name = efiName
		}
		dev := part.Str("DeviceIdentifier")
		if name != p.name || dev != disk+"s"+strconv.Itoa(i+1) {
			return vols, fmt.Errorf("partition %d is %q (%s) and not %s", i+1, name, dev, p.name)
		}
		if *p.vol, err = d.mounted(ctx, disk, dev, p.name); err != nil {
			return vols, fmt.Errorf("%s: %w", p.name, err)
		}
	}
	return vols, nil
}

func (d *drives) mounted(ctx context.Context, disk, dev, name string) (work.Volume, error) {
	v := work.Volume{Device: dev}
	for mount := true; ; mount = false {
		info, err := d.plist(ctx, "diskutil", "info", "-plist", dev)
		if err != nil {
			return v, err
		}
		if info.Str("DeviceIdentifier") != dev || info.Str("ParentWholeDisk") != disk {
			return v, errors.New("it is not on the drive any more")
		}
		v.Mount, v.UUID = info.Str("MountPoint"), info.Str("VolumeUUID")
		if v.UUID == "" {
			v.UUID = info.Str("DiskUUID")
		}
		if v.Mount != "" || !mount {
			break
		}
		argv := []string{"diskutil", "mount"}
		if name != kitName { // FAT keeps no owners: without this the volume is closed to everyone but who mounted it
			argv = append(argv, "-mountOptions", "noowners")
		}
		if _, err := d.run.Run(ctx, append(argv, dev)...); err != nil {
			return v, err
		}
	}
	if v.Mount == "" {
		return v, errors.New("it is not mounted")
	}
	if v.UUID == "" { // without it the volume cannot be told from one that took its place
		return v, errors.New("it has no volume UUID")
	}
	if name == kitName && d.root {
		// A new volume ignores ownership, and then every user of this Mac can change every file on it. If it stays so, hao's
		// own checks before anything runs from the drive still stop it, so this is no reason to fail.
		_, _ = d.run.Run(ctx, "diskutil", "enableOwnership", dev)
	}
	top, err := d.enter(v)
	if err != nil {
		return v, err
	}
	defer top.Close()
	if d.root && (name == kitName || !top.ownerless()) {
		if err := top.Chown(d.owner, -1); err != nil {
			return v, err
		}
	}
	if name == kitName { // no other user adds to its top folder
		return v, top.Chmod(0o755)
	}
	return v, nil
}

// folder is a volume's top folder, opened once and checked to be on that volume.
type folder interface {
	Chown(uid, gid int) error
	Chmod(os.FileMode) error
	ownerless() bool
	Close() error
}

type openedFolder struct {
	*os.File
	flags uint32
}

// openVolume opens V's mount point. What was opened is asked which device it is on, and not the path: another volume can
// take the path at any time.
func openVolume(v work.Volume) (folder, error) {
	f, err := os.OpenFile(v.Mount, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	var fs unix.Statfs_t
	if err := unix.Fstatfs(int(f.Fd()), &fs); err != nil {
		f.Close()
		return nil, err
	}
	if from := unix.ByteSliceToString(fs.Mntfromname[:]); from != "/dev/"+v.Device || unix.ByteSliceToString(fs.Mntonname[:]) != v.Mount {
		f.Close()
		return nil, fmt.Errorf("another volume (%s) is mounted in its place", from)
	}
	return openedFolder{f, fs.Flags}, nil
}

func (f openedFolder) ownerless() bool { return f.flags&unix.MNT_IGNORE_OWNERSHIP != 0 }

// eject unmounts the drive that was erased here, without force: a file still being written is a fault and not something to
// cut off.
func (d *drives) eject(ctx context.Context) error {
	left := "the installer is written. The drive is still in use"
	if d.made == nil {
		return &work.Stop{What: "the USB drive was not ejected", Why: "hao has not erased it", Left: "nothing was changed"}
	}
	dev := "/dev/" + d.made.disk
	if err := d.same(ctx); err != nil {
		return &work.Stop{What: "the USB drive was not ejected", Why: "it is no longer there. Was it unplugged?", Err: err,
			Left: "the installer was written, but the drive may not have kept all of it", Do: []string{"Make the installer again. The downloads are kept."}}
	}
	for try := 1; ; try++ {
		_, err := d.run.Run(ctx, "diskutil", "unmountDisk", dev)
		if err == nil {
			break
		}
		if try == ejectTries || d.pause(ctx, ejectPause) != nil {
			return &work.Stop{What: "the USB drive was not ejected", Why: reason(err), Left: left, Err: err,
				Do: []string{"Close the windows and programs that use it, then eject it in the Finder before you unplug it."}}
		}
	}
	_, err := d.run.Run(ctx, "diskutil", "eject", dev)
	if err != nil && !d.root { // an image file is whole only once it is detached; a drive can be pulled out when unmounted
		return &work.Stop{What: "the image file was not detached", Why: reason(err), Left: left, Err: err, Do: []string{"Eject it in the Finder."}}
	}
	d.made = nil
	return nil
}

func (d *drives) same(ctx context.Context) error {
	now, err := engine.IdentityOf(ctx, d.run, d.made.disk)
	if err == nil && (now.Size != d.made.id.Size || !slices.Equal(now.Partitions, d.made.id.Partitions)) {
		err = errors.New("another disk has its number")
	}
	return err
}

// release is for an app that went away without ejecting: the drive can then be pulled out.
func (d *drives) release() {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupLimit)
	defer cancel()
	if d.made != nil && d.same(ctx) == nil {
		_, _ = d.run.clean(ctx, "diskutil", "unmountDisk", "/dev/"+d.made.disk)
	}
}

func (d *drives) plist(ctx context.Context, argv ...string) (engine.Dict, error) {
	return plistOf(ctx, d.run, argv...)
}

func plistOf(ctx context.Context, run runner, argv ...string) (engine.Dict, error) {
	out, err := run.Run(ctx, argv...)
	if err != nil {
		return nil, err
	}
	return dict(out)
}

func dict(out []byte) (engine.Dict, error) {
	v, err := engine.DecodePlist(out)
	if err != nil {
		return nil, err
	}
	return engine.AsDict(v), nil
}

// settled does FN again until it succeeds, for some seconds.
func settled(ctx context.Context, pause func(context.Context, time.Duration) error, fn func() error) error {
	for try := 1; ; try++ {
		err := fn()
		if err == nil || try == settleTries || pause(ctx, settlePause) != nil {
			return err
		}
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

// devicesOf are the devices hdiutil lists for the image file IMAGE, none when it is not attached. This and not what attach
// said decides which devices hao touches: a number can have gone to another image since.
func devicesOf(info engine.Dict, image string) []string {
	var devs []string
	for _, i := range info.List("images") {
		row := engine.AsDict(i)
		if resolved(row.Str("image-path")) != resolved(image) {
			continue
		}
		for _, e := range row.List("system-entities") {
			if dev := engine.AsDict(e).Str("dev-entry"); anyDevice.MatchString(dev) {
				devs = append(devs, strings.TrimPrefix(dev, "/dev/"))
			}
		}
	}
	return devs
}

func resolved(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}
