package write

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"golang.org/x/sys/unix"
)

// dedupeBytes is from which size a file whose bytes were copied already becomes a hard link to them: the kit has the
// macOS images in several recipes, which are clones on this Mac and would be whole copies on Mac OS Extended.
var dedupeBytes int64 = 64 << 20

// entry is one thing of a folder, with its path from the top.
type entry struct {
	name string
	info fs.FileInfo
	link string // where a link points
}

func (e entry) isLink() bool { return e.info.Mode()&fs.ModeSymlink != 0 }

// list is everything below TOP of ROOT that SKIP does not leave out, links not followed: a folder's files first, then its
// folders, both by name. That order decides which of two equal files is the copy and which the hard link.
func list(ctx context.Context, root *os.Root, top string, skip func(name string, info fs.FileInfo) bool) ([]entry, error) {
	var out []entry
	var walk func(string) error
	walk = func(dir string) error {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		f, err := root.Open(dir)
		if err != nil {
			return err
		}
		names, err := f.Readdirnames(-1)
		f.Close()
		if err != nil {
			return fmt.Errorf("%s cannot be read: %w", dir, err)
		}
		slices.Sort(names)
		var dirs []entry
		for _, n := range names {
			e := entry{name: path.Join(dir, n)}
			if e.info, err = root.Lstat(e.name); err != nil {
				return err
			}
			if skip != nil && skip(e.name, e.info) {
				continue
			}
			if e.isLink() {
				if e.link, err = root.Readlink(e.name); err != nil {
					return err
				}
			}
			if e.info.IsDir() {
				dirs = append(dirs, e)
			} else {
				out = append(out, e)
			}
		}
		for _, e := range dirs {
			out = append(out, e)
			if err := walk(e.name); err != nil {
				return err
			}
		}
		return nil
	}
	err := walk(top)
	return out, err
}

func bytesOf(entries []entry) int64 {
	var n int64
	for _, e := range entries {
		if e.info.Mode().IsRegular() {
			n += e.info.Size()
		}
	}
	return n
}

// skipNames leaves out every file or folder with one of NAMES, AppleDouble files, and the folders PATHS.
func skipNames(names []string, paths ...string) func(string, fs.FileInfo) bool {
	return func(name string, info fs.FileInfo) bool {
		base := path.Base(name)
		return slices.Contains(names, base) || slices.Contains(paths, name) || (!info.IsDir() && strings.HasPrefix(base, "._"))
	}
}

// source is a folder of this Mac that is copied.
type source struct {
	root    *os.Root
	entries []entry
}

func openSource(ctx context.Context, dir string, skip func(string, fs.FileInfo) bool) (*source, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	s := &source{root: root}
	if s.entries, err = list(ctx, root, ".", skip); err != nil {
		root.Close()
		return nil, err
	}
	return s, nil
}

// twin is a file that became a hard link, and what it links to.
type twin struct{ name, first string }

// copyTree copies S into the folder DEST of V. PLACED is asked about every link first and says whether it put something in
// its place. Files keep their mode and time, links stay links, folders are 0755.
func (v *volume) copyTree(ctx context.Context, rep *work.Report, s *source, dest string, placed func(entry) (bool, error)) ([]twin, error) {
	type key struct {
		size int64
		name string
		mode fs.FileMode
	}
	type copied struct{ name, sum string }
	seen := map[key][]copied{}
	var twins []twin
	if err := v.folder(dest); err != nil {
		return nil, err
	}
next:
	for _, e := range s.entries {
		if err := context.Cause(ctx); err != nil {
			return nil, err
		}
		out := path.Join(dest, e.name)
		switch {
		case e.info.IsDir():
			if err := v.folder(out); err != nil {
				return nil, err
			}
			continue
		case e.isLink():
			if placed != nil {
				if done, err := placed(e); err != nil {
					return nil, err
				} else if done {
					continue
				}
			}
			if err := v.symlink(e.link, out, e.info.Mode()); err != nil {
				return nil, err
			}
			continue
		case !e.info.Mode().IsRegular():
			return nil, fmt.Errorf("%s is neither a file nor a link", filepath.Join(s.root.Name(), e.name))
		}
		rep.Item(out)
		k := key{e.info.Size(), path.Base(e.name), e.info.Mode()}
		large := k.size >= dedupeBytes
		if large && len(seen[k]) > 0 {
			have, err := hashOf(ctx, rep, s.root, e.name)
			if err != nil {
				return nil, err
			}
			for _, c := range seen[k] {
				if c.sum == have {
					if err := v.link(c.name, out); err != nil {
						return nil, err
					}
					twins = append(twins, twin{out, c.name})
					continue next
				}
			}
			rep.Add(-k.size) // not a twin: its bytes count when they are written
		}
		got, err := v.copyFile(ctx, rep, s.root, e.name, out)
		if err != nil {
			return nil, err
		}
		if large {
			seen[k] = append(seen[k], copied{out, got})
		}
	}
	return twins, nil
}

// copyFile copies the regular file NAME of FROM to OUT and returns the sha256 of what was written.
func (v *volume) copyFile(ctx context.Context, rep *work.Report, from *os.Root, name, out string) (string, error) {
	f, err := plain(from, name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	got, err := v.put(ctx, rep, out, f, meta{info.Mode(), info.ModTime()})
	if err != nil {
		return "", fmt.Errorf("%s: %w", out, err)
	}
	return got, nil
}

// copyPath copies a single file of this Mac, its bytes with MODE (0: its own).
func (v *volume) copyPath(ctx context.Context, rep *work.Report, from, out string, mode fs.FileMode) (string, error) {
	f, err := os.Open(from)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", from)
	}
	return v.put(ctx, rep, out, f, meta{mode: cmp.Or(mode, info.Mode())})
}

func (v *volume) symlink(target, name string, mode fs.FileMode) error {
	if err := v.folder(path.Dir(name)); err != nil {
		return err
	}
	if err := v.root.Symlink(target, name); err != nil {
		return err
	}
	// Darwin creates a link with the process umask. Preserve the source link's
	// permissions on the link itself, including when its target is missing.
	info, err := v.root.Lstat(name)
	if err != nil {
		return err
	}
	if info.Mode().Perm() != mode.Perm() {
		parent, err := v.root.Open(path.Dir(name))
		if err != nil {
			return err
		}
		defer parent.Close()
		if err := unix.Fchmodat(int(parent.Fd()), path.Base(name), uint32(mode.Perm()), unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return err
		}
	}
	v.paths = append(v.paths, name)
	return nil
}

func (v *volume) link(first, name string) error {
	if err := v.folder(path.Dir(name)); err != nil {
		return err
	}
	if err := v.root.Link(first, name); err != nil {
		return err
	}
	v.paths = append(v.paths, name)
	return nil
}
