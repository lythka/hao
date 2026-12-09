package cryptex

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"howett.net/plist"
)

const apfsTools = "/System/Library/Filesystems/apfs.fs/Contents/Resources"

func plistCommand(ctx context.Context, run command, name string, args ...string) (engine.Dict, error) {
	b, err := run(ctx, name, args...)
	if err != nil {
		return nil, err
	}
	var v map[string]any
	_, err = plist.Unmarshal(b, &v)
	return engine.Dict(v), err
}

// NewImage creates a fresh sparse raw file and formats only the device verified to belong to it.
func NewImage(ctx context.Context, image string, size int64, like string) error {
	return newImage(ctx, image, size, like, apple)
}
func newImage(ctx context.Context, image string, size int64, like string, run command) (err error) {
	const mib = 1 << 20
	if size <= 0 || size > (1<<63-1)-(mib-1) {
		return errors.New("invalid cryptex size")
	}
	st, err := os.Stat(like)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return errors.New("reference cryptex is not a folder")
	}
	meta := st.Sys().(*syscall.Stat_t)
	info, err := plistCommand(ctx, run, "/usr/sbin/diskutil", "info", "-plist", like)
	if err != nil {
		return err
	}
	volume := info.Str("VolumeName")
	if volume == "" {
		return errors.New("reference cryptex has no volume name")
	}
	f, err := os.OpenFile(image, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0644)
	if err != nil {
		return err
	}
	err = f.Truncate((size + mib - 1) / mib * mib)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	err = withRaw(ctx, image, run, func(whole string, _ []any, _ []string) error {
		_, err := run(ctx, apfsTools+"/newfs_apfs", "-i", "-U", fmt.Sprint(meta.Uid), "-G", fmt.Sprint(meta.Gid), "-v", volume, whole)
		return err
	})
	if err != nil { // the file is this call's own: a failed format leaves none
		err = errors.Join(err, os.Remove(image))
	}
	return err
}

func alias(pre *os.Root) error {
	const dir = "Cryptexes/Rosetta/System/Library"
	const link = dir + "/dyld"
	const target = "../../../OS/System/Library/dyld"
	st, err := pre.Lstat(link)
	if err == nil {
		if st.Mode()&os.ModeSymlink != 0 {
			got, err := pre.Readlink(link)
			if err == nil && got == target {
				return nil
			}
		}
		return errors.New("unexpected Rosetta cache directory or link")
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err = pre.MkdirAll(dir, 0755); err != nil {
		return err
	}
	return pre.Symlink(target, link)
}

// Install places the finished images in the prepared Preboot group. It makes the new OS clone before replacing the old one.
func Install(ctx context.Context, pre *os.Root, group, kind string) error {
	_, err := install(ctx, pre, group, kind, apple)
	return err
}

// install returns whether a new image took an old one's place: until then a failure leaves Preboot's images as they
// were.
func install(ctx context.Context, pre *os.Root, group, kind string, run command) (placed bool, err error) {
	err = place(ctx, pre, group, kind, run, &placed)
	return placed, err
}

func place(ctx context.Context, pre *os.Root, group, kind string, run command, placed *bool) error {
	if !fs.ValidPath(group) || group == "." || strings.Contains(group, "/") {
		return errors.New("invalid Preboot group")
	}
	current := path.Join(group, "cryptex1/current")
	dir, err := pre.OpenRoot(current)
	if err != nil {
		return err
	}
	defer dir.Close()
	osName := ".golden-gate-os.dmg"
	var inputs []string
	switch kind {
	case "userspace":
		inputs = []string{osName, ".golden-gate-app.dmg"}
	case "cache":
		osName = ".golden-gate-shared-cache-os.dmg"
		inputs = []string{osName}
	default:
		return errors.New("unknown cryptex install")
	}
	for _, p := range inputs {
		st, err := dir.Lstat(p)
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() {
			return fmt.Errorf("expected finished image at %s", p)
		}
	}
	if kind == "userspace" {
		if err = alias(pre); err != nil {
			return err
		}
	}
	const clone = ".hao-install-clone.dmg"
	if err = dir.Remove(clone); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	mount := filepath.Join(pre.Name(), current)
	if _, err = run(ctx, "/bin/cp", "-c", filepath.Join(mount, osName), filepath.Join(mount, clone)); err != nil {
		return err
	}
	defer dir.Remove(clone)
	outputs := []string{"os.dmg", "os.clone.dmg"}
	if kind == "userspace" {
		outputs = append(outputs, "app.dmg")
	}
	for _, p := range outputs {
		st, err := dir.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() {
			return fmt.Errorf("unexpected existing cryptex file %s", p)
		}
		if _, err = run(ctx, "/usr/bin/chflags", "noschg,nouchg,norestricted", filepath.Join(mount, p)); err != nil {
			return err
		}
	}
	for _, pair := range [][2]string{{osName, "os.dmg"}, {clone, "os.clone.dmg"}, {".golden-gate-app.dmg", "app.dmg"}} {
		if slices.Contains(outputs, pair[1]) {
			if err = dir.Rename(pair[0], pair[1]); err != nil {
				return err
			}
			*placed = true
		}
	}
	return nil
}
