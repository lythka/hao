package work

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
)

// The one way to copy and to hash. COUNT, where a function takes it, gets each piece of bytes once it is written or
// hashed (nil: not counted); a copy returns with CTX's cause soon after CTX ends.

// SHA256 is the sha256 of B, in hex.
func SHA256(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

var buffers = sync.Pool{New: func() any { b := make([]byte, 1<<20); return &b }}

// Copy copies R to W until R ends and says how many bytes it copied.
func Copy(ctx context.Context, w io.Writer, r io.Reader, count func(int64)) (int64, error) {
	buf := buffers.Get().(*[]byte)
	defer buffers.Put(buf)
	var n int64
	for {
		if err := context.Cause(ctx); err != nil {
			return n, err
		}
		k, rerr := r.Read(*buf)
		if k > 0 {
			if _, err := w.Write((*buf)[:k]); err != nil {
				return n, err
			}
			n += int64(k)
			if count != nil {
				count(int64(k))
			}
		}
		if rerr == io.EOF {
			return n, nil
		}
		if rerr != nil {
			return n, rerr
		}
	}
}

// Hash reads R to its end and gives its sha256 and length.
func Hash(ctx context.Context, r io.Reader, count func(int64)) (string, int64, error) {
	return CopyHash(ctx, io.Discard, r, count)
}

// CopyHash copies R to W and gives the sha256 and length of what it copied.
func CopyHash(ctx context.Context, w io.Writer, r io.Reader, count func(int64)) (string, int64, error) {
	h := sha256.New()
	n, err := Copy(ctx, io.MultiWriter(w, h), r, count)
	if err != nil {
		return "", n, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// HashAt is the sha256 of the N bytes of R from OFF. Fewer is an error: a file that changed is not the one looked at.
func HashAt(ctx context.Context, r io.ReaderAt, off, n int64, count func(int64)) (string, error) {
	sum, got, err := Hash(ctx, io.NewSectionReader(r, off, n), count)
	if err == nil && got == n {
		return sum, nil
	}
	if err == nil {
		err = io.ErrUnexpectedEOF
	} else if cause := context.Cause(ctx); cause != nil {
		return "", cause
	}
	return "", fmt.Errorf("reading %d bytes at %d: %w", n, off, err)
}

// openPlain opens the regular file NAME of ROOT for reading without following a link.
func openPlain(root *os.Root, name string) (*os.File, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is no plain file", name)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	if after, err := f.Stat(); err != nil || !os.SameFile(before, after) {
		f.Close()
		return nil, fmt.Errorf("%s changed while it was opened", name)
	}
	return f, nil
}

// HashFile is the sha256 of the file NAME. Through ROOT (nil: NAME is a path) it must be a plain file: a link is not
// followed, wherever it points.
func HashFile(ctx context.Context, root *os.Root, name string, count func(int64)) (string, error) {
	open := os.Open
	if root != nil {
		open = func(name string) (*os.File, error) { return openPlain(root, name) }
	}
	f, err := open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sum, _, err := Hash(ctx, f, count)
	return sum, err
}

// NewFile writes R to the new file NAME, made with PERM (of ROOT when it is not nil), and gives the sha256 and length
// of what it wrote. A file or link that is there is an error.
func NewFile(ctx context.Context, root *os.Root, name string, perm os.FileMode, r io.Reader, count func(int64)) (string, int64, error) {
	create := os.OpenFile
	if root != nil {
		create = root.OpenFile
	}
	f, err := create(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return "", 0, err
	}
	sum, n, err := CopyHash(ctx, f, r, count)
	return sum, n, errors.Join(err, f.Close())
}

// WriteNew writes DATA to the new file PATH with PERM whatever the umask is. A file or link that is there is an error.
func WriteNew(path string, data []byte, perm os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Chmod(perm), f.Close())
}

// TreeHashLine writes one entry line in release/lock.py's content_sha256 format.
func TreeHashLine(w io.Writer, rel string, mode uint32, body string) {
	fmt.Fprintf(w, "%s %04o %s\n", rel, mode&0o7777, body)
}

// Reader is R, which gives CTX's cause once CTX has ended and counts what is read, for a reader handed on, as to an
// archive's reader.
func Reader(ctx context.Context, r io.Reader, count func(int64)) io.Reader {
	return reader{ctx, r, count}
}

type reader struct {
	ctx   context.Context
	r     io.Reader
	count func(int64)
}

func (r reader) Read(b []byte) (int, error) {
	if err := context.Cause(r.ctx); err != nil {
		return 0, err
	}
	n, err := r.r.Read(b)
	if n > 0 && r.count != nil {
		r.count(int64(n))
	}
	return n, err
}
