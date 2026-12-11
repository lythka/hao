package place

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// RemovePrivate removes a private staging tree, including read-only source
// folders. A failed detach leaves its mount and ancestors for cleanup retries.
func RemovePrivate(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return os.Remove(dir)
	}
	top, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	top, err = filepath.Abs(top)
	if err != nil {
		return err
	}
	n, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
	if err != nil {
		return err
	}
	for {
		all := make([]unix.Statfs_t, n+8)
		n, err = unix.Getfsstat(all, unix.MNT_NOWAIT)
		if err != nil {
			return err
		}
		if n >= len(all) {
			continue
		}
		var protected []string
		for _, v := range all[:n] {
			p := unix.ByteSliceToString(v.Mntonname[:])
			for _, name := range []string{p, strings.TrimPrefix(p, "/System/Volumes/Data")} {
				if name == top || strings.HasPrefix(name, top+"/") {
					protected = append(protected, name)
					break
				}
			}
		}
		return removeExcept(top, protected)
	}
}

func removeExcept(dir string, mounts []string) error {
	below := false
	for _, m := range mounts {
		if m == dir {
			return fmt.Errorf("leaving mounted image at %s", dir)
		}
		below = below || strings.HasPrefix(m, dir+"/")
	}
	if below {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		var errs []error
		for _, entry := range entries {
			errs = append(errs, removeExcept(filepath.Join(dir, entry.Name()), mounts))
		}
		return errors.Join(errs...)
	}
	if err := os.RemoveAll(dir); err == nil {
		return nil
	}
	if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.Chmod(p, 0700)
		}
		return nil
	}); err != nil {
		return err
	}
	return os.RemoveAll(dir)
}
