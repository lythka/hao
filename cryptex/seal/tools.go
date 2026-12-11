package cryptex

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/lythka/hao/internal/core/diskio"
	"github.com/lythka/hao/internal/core/plist"
)

var (
	bigEndian    = binary.BigEndian
	littleEndian = binary.LittleEndian
)

// Tools are the programs a step starts and the place it reports to.
type Tools struct {
	// DMG owns disk image attach, detach, ownership, and APFS cryptex sealing (internal/disk/dmg).
	// When nil, Tools falls back to invoking Apple (for isolated unit tests with fake Apple runners).
	DMG diskio.DMG
	// Apple runs one of macOS's own tools and returns its output. Nil is the tools of this Mac.
	Apple func(ctx context.Context, name string, args ...string) ([]byte, error)
	// Say gets a line for the build's log.
	Say func(string)

	// shrink stands in for a new image's size in a test, which has no use for gigabytes of spare room
	shrink func(int64) int64
}

// sized is the size a new image is made with.
func (t *Tools) sized(n int64) int64 {
	if t.shrink != nil {
		return t.shrink(n)
	}
	return n
}

func (t *Tools) apple() command {
	if t.Apple == nil {
		return apple
	}
	return t.Apple
}

func (t *Tools) say(format string, a ...any) {
	if t.Say != nil {
		t.Say(fmt.Sprintf(format, a...))
	}
}

const (
	hdiutil  = "/usr/bin/hdiutil"
	diskutil = "/usr/sbin/diskutil"
	chflags  = "/usr/bin/chflags"
	unlocked = "noschg,nouchg,norestricted"
	// detachLimit is how long a detach may take after the step's own context has ended: a large image is written out.
	detachLimit = 10 * time.Minute
)

func (t *Tools) enableOwnership(ctx context.Context, device string) error {
	if t.DMG != nil {
		return t.DMG.EnableOwnership(ctx, device)
	}
	_, err := t.apple()(ctx, diskutil, "enableOwnership", device)
	return err
}

func (t *Tools) sealImage(ctx context.Context, image string) (string, error) {
	if t.DMG != nil {
		return t.DMG.SealCryptex(ctx, image)
	}
	return seal(ctx, image, t.apple())
}

// attach mounts the image file IMAGE at the new folder DIR, with owners, and returns what detaches it. The device is
// taken only when macOS lists it for this image.
func (t *Tools) attach(ctx context.Context, image, dir string, writable bool) (detach func() error, err error) {
	if t.DMG != nil {
		return t.DMG.Attach(ctx, image, dir, writable)
	}
	run := t.apple()
	if err := os.Mkdir(dir, 0o755); err != nil {
		return nil, err
	}
	args := []string{"attach"}
	if !writable {
		args = append(args, "-readonly")
	}
	end := func(what string) error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), detachLimit)
		defer cancel()
		_, err := run(ctx, hdiutil, "detach", what)
		return err
	}
	attached, err := plistCommand(ctx, run, hdiutil, append(args, "-nobrowse", "-owners", "on", "-mountpoint", dir, "-plist", image)...)
	if err != nil {
		return nil, errors.Join(err, os.Remove(dir))
	}
	device := ""
	if entries := attached.List("system-entities"); len(entries) > 0 {
		device = plist.AsDict(entries[0]).Str("dev-entry")
	}
	listed, err := plistCommand(ctx, run, hdiutil, "info", "-plist")
	if err == nil && !strings.HasPrefix(device, "/dev/") || err == nil && !mountedHere(listed, device, dir) &&
		!slices.Contains(imageDevices(listed, image), strings.TrimPrefix(device, "/dev/")) {
		err = fmt.Errorf("cannot establish that %s belongs to %s", device, image)
	}
	if err != nil {
		// the device is not known to be this image's, but the mount point is this step's own: what is mounted
		// there is detached by that name
		if e := end(dir); e != nil {
			return nil, errors.Join(err, e)
		}
		return nil, errors.Join(err, os.Remove(dir))
	}
	return func() error { return end(device) }, nil
}

// mountedHere says macOS lists DEVICE in the one attachment that has a volume mounted at DIR. The folder is the
// step's own, so this holds however macOS spells the image's path (an image of the kit can be reached through a link).
func mountedHere(listed plist.Dict, device, dir string) bool {
	want, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	for _, i := range listed.List("images") {
		has, here := false, false
		for _, e := range plist.AsDict(i).List("system-entities") {
			entity := plist.AsDict(e)
			has = has || entity.Str("dev-entry") == device
			if at := entity.Str("mount-point"); at != "" {
				if real, err := filepath.EvalSymlinks(at); err == nil && real == want {
					here = true
				}
			}
		}
		if has && here {
			return true
		}
	}
	return false
}

var imageDeviceRe = regexp.MustCompile(`^/dev/disk[0-9]{1,4}(s[0-9]{1,4})*$`)

// imageDevices returns the devices `hdiutil info -plist` lists for IMAGE, without /dev/.
func imageDevices(info plist.Dict, image string) []string {
	want := resolvedPath(image)
	var devs []string
	for _, i := range info.List("images") {
		row := plist.AsDict(i)
		if resolvedPath(row.Str("image-path")) != want {
			continue
		}
		for _, e := range row.List("system-entities") {
			if dev := plist.AsDict(e).Str("dev-entry"); imageDeviceRe.MatchString(dev) {
				devs = append(devs, strings.TrimPrefix(dev, "/dev/"))
			}
		}
	}
	return devs
}

func resolvedPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// remove deletes PATH, a file, link or tree, whatever flags protect it. Nothing there is no error.
func (t *Tools) remove(ctx context.Context, path string) error {
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	flag := "-RP"
	if st.Mode()&os.ModeSymlink != 0 {
		flag = "-h"
	}
	if _, err := t.apple()(ctx, chflags, flag, unlocked, path); err != nil {
		return err
	}
	return os.RemoveAll(path)
}

// treeSize is the sum of the sizes of everything in the tree at ROOT that is not a folder, links by their own size;
// a link to a folder does not count. STORED: the blocks the volume keeps each in, which for a compressed file is less
// than its size.
func treeSize(ctx context.Context, root string, stored bool) (int64, error) {
	var sum int64
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return context.Cause(ctx)
		}
		if d.Type()&os.ModeSymlink != 0 {
			if st, err := os.Stat(p); err == nil && st.IsDir() {
				return nil
			}
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		if sum += st.Size(); stored {
			sum += st.Sys().(*syscall.Stat_t).Blocks*512 - st.Size()
		}
		return nil
	})
	return sum, err
}

// usedBytes is what the files and metadata of the volume mounted at MOUNT take.
func usedBytes(mount string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(mount, &st); err != nil {
		return 0, err
	}
	return int64(st.Blocks-st.Bfree) * int64(st.Bsize), nil
}

// fittedSize is the image size for a volume whose files will take NEED bytes: room for the file system's own records,
// the seal's integrity data and APFS's reserve, rounded up to 1 MiB.
func fittedSize(need int64) int64 {
	size := need + max(1<<30, need*3/100)
	return (size + 1<<20 - 1) / (1 << 20) * (1 << 20)
}

// rootMeta is the mode and flags of a mounted volume's top folder.
type rootMeta struct {
	mode  uint32
	flags uint32
}

func metaOf(path string) (rootMeta, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return rootMeta{}, fmt.Errorf("%s: %w", path, err)
	}
	return rootMeta{uint32(st.Mode) & 0o7777, st.Flags}, nil
}

func (m rootMeta) apply(path string) error {
	if err := syscall.Chmod(path, m.mode); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := setFlags(path, int(m.flags)); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}
