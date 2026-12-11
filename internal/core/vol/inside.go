package vol

import (
	"errors"
	"io/fs"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// At follows links that stay inside the volume, as os.Root does. What root writes from a list somebody else made goes
// the strict way instead: every name is opened from its folder's descriptor and a link is an error, wherever it points.

// ErrLink is a link where a folder or a file was expected; ErrNotFolder is anything else that is no folder.
var (
	ErrLink      = errors.New("is a link")
	ErrNotFolder = errors.New("is not a folder")
)

// Child opens the folder NAME inside DIR, never through a link.
func Child(dir *os.File, name string) (*os.File, error) {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err == nil {
		return os.NewFile(uintptr(fd), name), nil
	}
	if errors.Is(err, unix.ENOENT) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	var st unix.Stat_t
	if unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW) == nil {
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFLNK:
			return nil, &fs.PathError{Op: "open", Path: name, Err: ErrLink}
		case unix.S_IFDIR:
		default:
			return nil, &fs.PathError{Op: "open", Path: name, Err: ErrNotFolder}
		}
	}
	return nil, &fs.PathError{Op: "open", Path: name, Err: err}
}

// Top opens ROOT's own folder.
func Top(root *os.Root) (*os.File, error) { return root.Open(".") }

// Enter opens the folder REL below TOP ("" is TOP again), name by name. The error's path is the part of REL that is
// missing, a link or no folder.
func Enter(top *os.File, rel string) (*os.File, error) {
	dir, err := dup(top)
	if err != nil || rel == "" {
		return dir, err
	}
	for i, name := range strings.Split(rel, "/") {
		next, err := Child(dir, name)
		dir.Close()
		if err != nil {
			var pe *fs.PathError
			if errors.As(err, &pe) {
				pe.Path = strings.Join(strings.Split(rel, "/")[:i+1], "/")
			}
			return nil, err
		}
		dir = next
	}
	return dir, nil
}

// Inside is the node REL below TOP, its folder reached as Enter reaches it. The node itself may be anything, or missing.
func Inside(top *os.File, rel string) (Node, error) {
	parent, leaf := "", rel
	if i := strings.LastIndexByte(rel, '/'); i >= 0 {
		parent, leaf = rel[:i], rel[i+1:]
	}
	dir, err := Enter(top, parent)
	if err != nil {
		return Node{}, err
	}
	return Node{dir, leaf}, nil
}

func dup(f *os.File) (*os.File, error) {
	fd, err := unix.FcntlInt(f.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), f.Name()), nil
}

// OpenFile opens the regular file the node is, for reading; a link or anything else is an error.
func (n Node) OpenFile() (*os.File, error) {
	fd, err := unix.Openat(n.Fd(), n.Leaf, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			err = ErrLink
		}
		return nil, &fs.PathError{Op: "open", Path: n.Leaf, Err: err}
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
		unix.Close(fd)
		return nil, &fs.PathError{Op: "open", Path: n.Leaf, Err: errors.New("is no plain file")}
	}
	return os.NewFile(uintptr(fd), n.Leaf), nil
}

// Kind is what the node is: 0 when nothing is there, else its S_IFMT bits.
func (n Node) Kind() (uint32, error) {
	st, err := n.Lstat()
	if errors.Is(err, unix.ENOENT) {
		return 0, nil
	}
	return uint32(st.Mode) & unix.S_IFMT, err
}
