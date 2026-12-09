package cryptex

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
)

var (
	bigEndian    = binary.BigEndian
	littleEndian = binary.LittleEndian
)

// Tools are the programs a step starts and the place it reports to.
type Tools struct {
	// Apple runs one of macOS's own tools and returns its output. Nil is the tools of this Mac.
	Apple func(ctx context.Context, name string, args ...string) ([]byte, error)
	// Kit runs a program of the kit with the recipes' environment and returns its standard output.
	Kit func(ctx context.Context, argv ...string) ([]byte, error)
	// Python is the kit's interpreter, for the recipe programs a step still starts.
	Python string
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

// attach mounts the image file IMAGE at the new folder DIR, with owners, and returns what detaches it. The device is
// taken only when macOS lists it for this image.
func (t *Tools) attach(ctx context.Context, image, dir string, writable bool) (detach func() error, err error) {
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
		device = engine.AsDict(entries[0]).Str("dev-entry")
	}
	listed, err := plistCommand(ctx, run, hdiutil, "info", "-plist")
	if err == nil && !strings.HasPrefix(device, "/dev/") || err == nil && !mountedHere(listed, device, dir) &&
		!slices.Contains(engine.ImageDevices(listed, image), strings.TrimPrefix(device, "/dev/")) {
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
func mountedHere(listed engine.Dict, device, dir string) bool {
	want, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	for _, i := range listed.List("images") {
		has, here := false, false
		for _, e := range engine.AsDict(i).List("system-entities") {
			entity := engine.AsDict(e)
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

// logicalSize is the sum of the sizes of everything in the tree at ROOT that is not a folder, links by their own
// size; a link to a folder does not count (cryptex.py logical_size, which walks with os.walk).
func logicalSize(ctx context.Context, root string) (int64, error) {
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
		sum += st.Size()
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

// fittedSize is the image size for a volume whose files and metadata use USED bytes: room for the seal's integrity
// data and APFS's own reserve, rounded up to 1 MiB.
func fittedSize(used int64) int64 {
	size := used + max(1<<30, used*3/100)
	return (size + 1<<20 - 1) / (1 << 20) * (1 << 20)
}

// builtPath is where compact keeps WORK's first image while it copies: beside it and still named .dmg, because
// hdiutil knows a raw image by that ending.
func builtPath(work string) string {
	ext := filepath.Ext(work)
	return strings.TrimSuffix(work, ext) + ".built" + ext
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
	if err := syscall.Chflags(path, int(m.flags)); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// Sizes is the record of compact: the first image's size, what its volume used, and the new image's size.
type Sizes struct{ Built, Used, Size int64 }

// compact copies the unsealed volume of the image WORK into a new image sized to what it holds and puts that at WORK.
// The first image is made at the files' logical size, but most of them are stored compressed, and the whole image is
// allocated on Preboot later, so the unused part would take space for nothing. META is given to the new volume's top.
// A stop leaves the first image at builtPath(WORK) and maybe a part of the new one at WORK; the caller removes both.
func (t *Tools) compact(ctx context.Context, work, workspace string, meta rootMeta) (s Sizes, err error) {
	built := builtPath(work)
	if err = os.Rename(work, built); err != nil {
		return s, err
	}
	st, err := os.Stat(built)
	if err != nil {
		return s, err
	}
	s.Built = st.Size()
	tag := strings.TrimLeft(filepath.Base(work), ".")
	var v views
	err = func() error {
		source, err := t.view(ctx, &v, built, workspace, tag+"-compact-source", false)
		if err != nil {
			return err
		}
		if s.Used, err = usedBytes(source); err != nil {
			return err
		}
		s.Size = fittedSize(s.Used)
		if err := newImage(ctx, work, t.sized(s.Size), source, t.apple()); err != nil {
			return err
		}
		target, err := t.view(ctx, &v, work, workspace, tag+"-compact-target", true)
		if err != nil {
			return err
		}
		if err := copyTree(ctx, source, target, t.apple()); err != nil {
			return err
		}
		return meta.apply(target)
	}()
	if err = errors.Join(err, v.close()); err != nil {
		return s, err
	}
	return s, t.remove(ctx, built)
}
