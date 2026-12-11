package root

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/internal/core/diskio"
	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/disk/probe"
)

// onImage is drives for an image file this user attached. It runs in the app, without root, and can reach nothing else:
// the disk has to be the one hdiutil lists for that very file.
func onImage(run runner, image string) *drives {
	return &drives{run: run, owner: os.Getuid(), hold: openDisk, enter: openVolume, pause: sleep,
		refuse: func(ctx context.Context, q *eraseRequest) string { return notThisImage(ctx, run, q, image) }}
}

func notThisImage(ctx context.Context, run runner, q *eraseRequest, image string) string {
	// hdiutil can leave an image out of its list for a moment while others come and go
	err := settled(ctx, sleep, func() error {
		info, err := plistOf(ctx, run, "hdiutil", "info", "-plist")
		if err == nil && !slices.Contains(devicesOf(info, image), q.Disk) {
			err = errors.New("not listed")
		}
		return err
	})
	if err != nil {
		return "/dev/" + q.Disk + " is not the image file " + image
	}
	disk, err := plistOf(ctx, run, "diskutil", "info", "-plist", q.Disk)
	if err != nil {
		return "the image file could not be read; try again"
	}
	if !disk.Bool("WholeDisk") || disk.Str("VirtualOrPhysical") != "Virtual" || disk.Str("BusProtocol") != "Disk Image" {
		return "/dev/" + q.Disk + " is not a disk image"
	}
	if disk.Int("TotalSize") != q.Expect.Size || q.Expect.Size < q.Minimum {
		return "the image file is too small, or not the one that was attached"
	}
	return ""
}

// WithoutHelper is what needs no administrator: an installer in an image file, without its Recovery. The test of a whole job
// uses it where nobody can type a password.
func WithoutHelper(run diskio.Session) diskio.Privileged {
	return alone{&client{run: run, tools: system(func(s string) { run.Log(work.Info, s) })}}
}

type alone struct{ *client }

func (a alone) Erase(ctx context.Context, t diskio.Target, bootMB int) (diskio.Volumes, error) {
	if t.Image == "" {
		return diskio.Volumes{}, notErased("an administrator has to allow it", nil)
	}
	return a.client.Erase(ctx, t, bootMB)
}

func (alone) Recovery(context.Context, diskio.RecoveryRequest, *work.Report) error {
	return errors.New("the Recovery needs an administrator")
}

func (alone) Close() error { return nil }

// AttachImage makes the new image file IMAGE, SIZE bytes long and taking no space yet, and attaches it: the target for an
// installer in a file instead of on a drive. If it is still attached when the job ends, the job did not finish it: it is
// then detached and the file removed.
func AttachImage(run diskio.Session, image string, size int64) (diskio.Target, error) {
	fail := func(err error) (diskio.Target, error) {
		return diskio.Target{}, &work.Stop{What: "the image file could not be made", Why: reason(err), Left: "nothing was written", Err: err,
			Do: []string{"Name a new file in a folder of yours."}}
	}
	image, err := filepath.Abs(image)
	if err != nil {
		return fail(err)
	}
	tools := system(func(s string) { run.Log(work.Info, s) })
	f, err := os.OpenFile(image, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW, 0o644) // never a file or link that is there
	if err != nil {
		return fail(err)
	}
	attached := false
	run.Undo("removing the unfinished image file", func(ctx context.Context) error { return dropImage(ctx, tools, image, attached) })
	if err := errors.Join(f.Truncate(size), f.Close()); err != nil {
		return fail(err)
	}
	ctx := run.Context()
	if _, err := tools.Run(ctx, "hdiutil", "attach", "-imagekey", "diskimage-class=CRawDiskImage", "-nomount", "-plist", image); err != nil {
		return fail(err)
	}
	attached = true
	target := diskio.Target{Policy: diskio.External, Image: image}
	err = settled(ctx, sleep, func() error {
		info, err := plistOf(ctx, tools, "hdiutil", "info", "-plist")
		if err != nil {
			return err
		}
		devs := devicesOf(info, image)
		i := slices.IndexFunc(devs, diskName.MatchString)
		if i < 0 {
			return errors.New("macOS attached it as no disk")
		}
		target.Disk = devs[i]
		target.Expect, err = probe.IdentityOf(ctx, tools, target.Disk)
		return err
	})
	if err != nil {
		return fail(err)
	}
	return target, nil
}

// dropImage removes the unfinished IMAGE. One that was attached and is not any more was ejected: it is whole, and stays.
func dropImage(ctx context.Context, run runner, image string, attached bool) error {
	var devs []string
	for range 3 { // listed once is attached; left out once proves nothing
		info, err := plistOf(ctx, run, "hdiutil", "info", "-plist")
		if err != nil {
			return err
		}
		if devs = devicesOf(info, image); len(devs) > 0 || sleep(ctx, settlePause) != nil {
			break
		}
	}
	if len(devs) == 0 && attached {
		return nil
	}
	if err := detach(ctx, run, devs); err != nil {
		return err
	}
	return os.Remove(image)
}

// detach lets go of one image by its DEVS, with force when it has to.
func detach(ctx context.Context, run runner, devs []string) error {
	for _, dev := range devs {
		if !diskName.MatchString(dev) {
			continue
		}
		if _, err := run.clean(ctx, "hdiutil", "detach", "/dev/"+dev); err == nil {
			return nil
		}
		_, err := run.clean(ctx, "hdiutil", "detach", "-force", "/dev/"+dev)
		return err
	}
	if len(devs) > 0 {
		return errors.New("macOS names no whole disk for an attached image")
	}
	return nil
}
