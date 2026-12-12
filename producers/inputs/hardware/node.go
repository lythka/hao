package hardware

import (
	"os"
	"path"
	"strings"

	"golang.org/x/sys/unix"
)

type rootNode struct {
	Dir  *os.File
	Leaf string
}

func nodeAt(root *os.Root, rel string) (rootNode, error) {
	rel = path.Clean("/" + rel)[1:]
	if rel == "" {
		dir, err := root.Open(".")
		return rootNode{dir, "."}, err
	}
	parent, leaf := path.Split(rel)
	if parent == "" {
		parent = "."
	}
	dir, err := root.Open(strings.TrimSuffix(parent, "/"))
	if err != nil {
		return rootNode{}, err
	}
	return rootNode{dir, leaf}, nil
}

func (n rootNode) Close()  { n.Dir.Close() }
func (n rootNode) Fd() int { return int(n.Dir.Fd()) }

func (n rootNode) Lstat() (unix.Stat_t, error) {
	var st unix.Stat_t
	err := unix.Fstatat(n.Fd(), n.Leaf, &st, unix.AT_SYMLINK_NOFOLLOW)
	return st, err
}

func (n rootNode) Open() (int, error) {
	return unix.Openat(n.Fd(), n.Leaf, unix.O_EVTONLY|unix.O_SYMLINK|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
}

func (n rootNode) OpenFile() (*os.File, error) {
	fd, err := unix.Openat(n.Fd(), n.Leaf, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), n.Leaf), nil
}

func (n rootNode) Chmod(mode uint32) error {
	return unix.Fchmodat(n.Fd(), n.Leaf, mode&0o7777, unix.AT_SYMLINK_NOFOLLOW)
}

func (n rootNode) Chflags(flags uint32) error {
	fd, err := n.Open()
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return unix.Fchflags(fd, int(flags))
}
