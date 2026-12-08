package fetch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// Path is where the file with SHA256 is once it was fetched.
func Path(cache, sha256 string) string { return filepath.Join(cache, "sha256", sha256) }

// cache is the two folders, held open. Files are opened relative to them and never through a link, and the open file that
// was checked is the one that is moved, so nothing put in their place meanwhile is used.
type cache struct {
	dir        string
	sha, parts *os.File
}

// notOurs is something in the cache hao must not use: no other source helps, and hao does not remove it.
type notOurs struct{ path, why string }

func (e *notOurs) Error() string { return e.path + " " + e.why }

// wrongBytes is a file that is not the pinned one. It is never kept.
type wrongBytes struct{ why string }

func (e *wrongBytes) Error() string { return e.why }

func openCache(dir string) (*cache, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	root, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := private(root, dir); err != nil {
		return nil, err
	}
	c := &cache{dir: dir}
	if c.sha, err = folder(root, dir, "sha256"); err != nil {
		return nil, err
	}
	if c.parts, err = folder(root, dir, "partial"); err != nil {
		c.sha.Close()
		return nil, err
	}
	return c, nil
}

func (c *cache) Close() { c.sha.Close(); c.parts.Close() }

func folder(root *os.File, dir, name string) (*os.File, error) {
	if err := unix.Mkdirat(int(root.Fd()), name, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, &fs.PathError{Op: "mkdir", Path: filepath.Join(dir, name), Err: err}
	}
	path := filepath.Join(dir, name)
	f, err := openAt(root, name, path, unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		return nil, &notOurs{path, "is a link or not a folder"}
	}
	if err := private(f, path); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func openAt(dir *os.File, name, path string, flags int) (*os.File, error) {
	fd, err := unix.Openat(int(dir.Fd()), name, flags|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0o644)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}

// private refuses a folder that another account owns or can write: what was checked in it could be changed.
func private(f *os.File, path string) error {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR || int(st.Uid) != os.Geteuid() || st.Mode&0o022 != 0 {
		return &notOurs{path, fmt.Sprintf("is not a folder only this account can write (owner %d, mode %o)", st.Uid, st.Mode&0o7777)}
	}
	return nil
}

// cached opens F in the cache; nil when it is not there.
func (c *cache) cached(f File) (*os.File, error) {
	p, err := openAt(c.sha, f.SHA256, Path(c.dir, f.SHA256), unix.O_RDONLY)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, &notOurs{Path(c.dir, f.SHA256), "is a link or cannot be read"}
	}
	return p, nil
}

// has reports F in the cache, whole and right. A wrong file there is not used; the download takes its place.
func (c *cache) has(ctx context.Context, f File, count func(int64)) (bool, error) {
	p, err := c.cached(f)
	if p == nil || err != nil {
		return false, err
	}
	defer p.Close()
	return matches(ctx, p, f, count)
}

// partial opens F's partial file: what an earlier run left, or a new one. FRESH starts it again.
func (c *cache) partial(f File, fresh bool) (*os.File, error) {
	path := filepath.Join(c.dir, "partial", f.SHA256)
	if fresh {
		if err := unix.Unlinkat(int(c.parts.Fd()), f.SHA256, 0); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, &notOurs{path, "cannot be removed"}
		}
	}
	p, err := openAt(c.parts, f.SHA256, path, unix.O_RDWR)
	if errors.Is(err, fs.ErrNotExist) {
		if p, err = openAt(c.parts, f.SHA256, path, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL); err != nil {
			return nil, err
		}
	}
	if err != nil {
		return nil, &notOurs{path, "is a link or cannot be written"}
	}
	st, err := c.ours(p, path)
	if err == nil {
		if e := unix.Flock(int(p.Fd()), unix.LOCK_EX|unix.LOCK_NB); e != nil {
			err = &notOurs{path, "is being downloaded by another hao"}
		} else if st.Size > f.Size {
			err = p.Truncate(0)
		}
	}
	if err != nil {
		p.Close()
		return nil, err
	}
	return p, nil
}

// ours refuses anything but a plain file of this account with one name.
func (c *cache) ours(p *os.File, path string) (st unix.Stat_t, err error) {
	if err := unix.Fstat(int(p.Fd()), &st); err != nil {
		return st, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || int(st.Uid) != os.Geteuid() || st.Nlink != 1 {
		return st, &notOurs{path, "is not a plain file of this account"}
	}
	return st, nil
}

// still reports that F's name in partial/ is the open file ST.
func (c *cache) still(f File, st unix.Stat_t) bool {
	var now unix.Stat_t
	err := unix.Fstatat(int(c.parts.Fd()), f.SHA256, &now, unix.AT_SYMLINK_NOFOLLOW)
	return err == nil && now.Dev == st.Dev && now.Ino == st.Ino
}

// drop removes the partial file P of F.
func (c *cache) drop(p *os.File, f File) {
	var st unix.Stat_t
	if unix.Fstat(int(p.Fd()), &st) == nil && c.still(f, st) {
		_ = unix.Unlinkat(int(c.parts.Fd()), f.SHA256, 0)
	}
}

// place checks the open file P and moves that file into the cache. *wrongBytes when it is not F.
func (c *cache) place(ctx context.Context, p *os.File, f File, count func(int64)) error {
	path := filepath.Join(c.dir, "partial", f.SHA256)
	ok, err := matches(ctx, p, f, count)
	if err != nil {
		return err // stopped while checking: the next run checks it again
	}
	if !ok {
		return &wrongBytes{"it is not the file the release pins (its size or sha256 differs)"}
	}
	st, err := c.ours(p, path)
	if err != nil {
		return err
	}
	if !c.still(f, st) {
		return &notOurs{path, "changed while it was checked"}
	}
	if err := p.Chmod(0o644); err != nil {
		return err
	}
	if err := unix.Renameat(int(c.parts.Fd()), f.SHA256, int(c.sha.Fd()), f.SHA256); err != nil {
		return &notOurs{path, "cannot be moved into the cache: " + err.Error()}
	}
	return nil
}

// matches reads all of P and reports that it is F.
func matches(ctx context.Context, p *os.File, f File, count func(int64)) (bool, error) {
	st, err := p.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() != f.Size {
		return false, err
	}
	sum, err := Sum(ctx, io.NewSectionReader(p, 0, f.Size+1), count)
	return sum == f.SHA256, err
}

// Sum is the sha256 of everything in R. COUNT gets the bytes as they are hashed; it ends soon after CTX does.
func Sum(ctx context.Context, r io.Reader, count func(int64)) (string, error) {
	h := sha256.New()
	if _, err := copyAll(ctx, h, r, count); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func copyAll(ctx context.Context, w io.Writer, r io.Reader, count func(int64)) (n int64, err error) {
	buf := make([]byte, 2<<20)
	for {
		if ctx.Err() != nil {
			return n, context.Cause(ctx)
		}
		k, rerr := r.Read(buf)
		if k > 0 {
			if _, err := w.Write(buf[:k]); err != nil {
				return n, err
			}
			n += int64(k)
			count(int64(k))
		}
		if rerr == io.EOF {
			return n, nil
		}
		if rerr != nil {
			return n, rerr
		}
	}
}

// local is the Stop for a failure on this Mac, which no other source of the file can help; nil for any other error.
func local(name string, err error) error {
	var bad *notOurs
	var path *fs.PathError
	switch {
	case errors.As(err, &bad):
		return &work.Stop{What: "hao's download folder cannot be used", Why: bad.Error(), Left: "hao did not change it",
			Do: []string{"close any other hao, then remove " + bad.path + " and try again"}, Err: err}
	case errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT):
		return &work.Stop{What: name + " could not be saved", Why: "this Mac's disk is full", Left: "what arrived is kept",
			Do: []string{"free some space and try again: hao goes on from where it stopped"}, Err: err}
	case errors.As(err, &path):
		return &work.Stop{What: name + " could not be saved", Why: err.Error(), Left: "what arrived is kept",
			Do: []string{"check the folder and try again"}, Err: err}
	}
	return nil
}
