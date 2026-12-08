package tahoe

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"unicode/utf16"

	"golang.org/x/sys/unix"
)

const block = 2 << 20

// copyCounted copies R to its end, counting, and stops soon after CTX ends.
func copyCounted(ctx context.Context, w io.Writer, r io.Reader, count func(int64)) error {
	buf := make([]byte, block)
	for {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		n, err := r.Read(buf)
		if n > 0 {
			if _, err := w.Write(buf[:n]); err != nil {
				return err
			}
			count(int64(n))
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func writeFile(ctx context.Context, dst string, r io.Reader) error {
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	return errors.Join(copyCounted(ctx, f, r, func(int64) {}), f.Chmod(0o644), f.Close())
}

func hashFile(ctx context.Context, name string, count func(int64)) (string, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	err = copyCounted(ctx, h, f, count)
	return hex.EncodeToString(h.Sum(nil)), err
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

// pyJSON is Python's json.dumps(V, indent=2, sort_keys=True) and a line end, byte for byte: the rows' checksums cover it. A
// struct's fields are in the order of their names.
func pyJSON(v any) ([]byte, error) {
	var b, out bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	for _, r := range b.String() {
		switch {
		case r < 0x7f:
			out.WriteByte(byte(r))
		case r > 0xffff:
			hi, lo := utf16.EncodeRune(r)
			fmt.Fprintf(&out, `\u%04x\u%04x`, hi, lo)
		default:
			fmt.Fprintf(&out, `\u%04x`, r)
		}
	}
	return out.Bytes(), nil
}
