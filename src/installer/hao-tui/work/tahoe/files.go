package tahoe

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

func writeFile(ctx context.Context, dst string, r io.Reader) error {
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = work.Copy(ctx, f, r, nil)
	return errors.Join(err, f.Chmod(0o644), f.Close())
}

// clone makes DST the same file as SRC with MODE, without using space where the volume can share it.
func clone(ctx context.Context, src, dst string, mode uint32) error {
	err := unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW|unix.CLONE_NOOWNERCOPY)
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EXDEV) {
		var f *os.File
		if f, err = os.Open(src); err == nil {
			err = writeFile(ctx, dst, f)
			f.Close()
		}
	}
	if err != nil {
		return &fs.PathError{Op: "copy", Path: src, Err: err}
	}
	return unix.Chmod(dst, mode)
}

// readable opens every folder and file under TOP to this user, as Apple's modes may not.
func readable(top string) error {
	return filepath.WalkDir(top, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		add := fs.FileMode(0o600)
		if d.IsDir() {
			add = 0o700
		} else if !d.Type().IsRegular() {
			return nil
		}
		st, err := d.Info()
		if err != nil || st.Mode().Perm()&add == add {
			return err
		}
		return os.Chmod(name, st.Mode().Perm()|add) // before its entries are read
	})
}

// removeAll removes the private folder DIR.
func removeAll(dir string) error {
	if err := os.RemoveAll(dir); err == nil {
		return nil
	}
	_ = readable(dir) // Apple's folders may be closed to this user
	return os.RemoveAll(dir)
}

// size is how many bytes the files at P hold.
func size(p string) (n int64, err error) {
	err = filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		st, err := d.Info()
		if err == nil {
			n += st.Size()
		}
		return err
	})
	return n, err
}
