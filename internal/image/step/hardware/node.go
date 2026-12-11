package hardware

import (
	"encoding/binary"
	"fmt"
	"os"
	"path"
	"strings"

	"golang.org/x/sys/unix"
)

const flagUFCompressed uint32 = 0x20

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

func (n rootNode) Chown(uid, gid int) error {
	return unix.Fchownat(n.Fd(), n.Leaf, uid, gid, unix.AT_SYMLINK_NOFOLLOW)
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

func (n rootNode) SetTimes(st unix.Stat_t, abs string) error {
	born := []unix.Timespec{st.Btim, st.Btim}
	if err := unix.UtimesNanoAt(n.Fd(), n.Leaf, born, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if err := unix.UtimesNanoAt(n.Fd(), n.Leaf, []unix.Timespec{st.Atim, st.Mtim}, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	now, err := n.Lstat()
	if err != nil || now.Btim == st.Btim {
		return err
	}
	list := unix.Attrlist{Bitmapcount: 5, Commonattr: unix.ATTR_CMN_CRTIME}
	buf := make([]byte, 16)
	binary.LittleEndian.PutUint64(buf, uint64(st.Btim.Sec))
	binary.LittleEndian.PutUint64(buf[8:], uint64(st.Btim.Nsec))
	return unix.Setattrlist(abs, &list, buf, unix.FSOPT_NOFOLLOW)
}

func fdXattrs(fd int) (map[string][]byte, error) {
	size, err := unix.Flistxattr(fd, nil)
	if err != nil {
		return nil, err
	}
	names := make([]byte, size)
	if size > 0 {
		if size, err = unix.Flistxattr(fd, names); err != nil {
			return nil, err
		}
	}
	out := map[string][]byte{}
	for name := range strings.SplitSeq(string(names[:size]), "\x00") {
		if name == "" {
			continue
		}
		vsize, err := unix.Fgetxattr(fd, name, nil)
		if err != nil {
			return nil, err
		}
		val := make([]byte, vsize)
		if vsize > 0 {
			got, err := unix.Fgetxattr(fd, name, val)
			if err != nil || got != vsize {
				return nil, fmt.Errorf("the attribute %s changed while it was read", name)
			}
		}
		out[name] = val
	}
	return out, nil
}
