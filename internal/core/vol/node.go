// Package vol reaches one name of a volume through its opened folder and sets or reads what a path-based call would
// follow a link for: owner, mode, flags, times and extended attributes. The assembler and the overlay installer share it.
package vol

import (
	"encoding/binary"
	"fmt"
	"os"
	"path"
	"strings"

	"golang.org/x/sys/unix"
)

// The flags that are no content: compression is how the bytes are stored, and a firmlink is made by APFS itself.
const (
	UFCompressed = 0x20
	SFRestricted = 0x00080000
	SFFirmlink   = 0x00800000
	// what stops a file from being replaced: system and user immutable, and restricted
	FlagsLocked = 0x00020000 | 0x00000002 | SFRestricted
)

// Node is one name in a volume: the folder that holds it, opened, and its last name.
type Node struct {
	Dir  *os.File
	Leaf string
}

// At opens the folder that holds REL ("" is the volume's top folder).
func At(root *os.Root, rel string) (Node, error) {
	rel = path.Clean("/" + rel)[1:]
	if rel == "" {
		dir, err := root.Open(".")
		return Node{dir, "."}, err
	}
	parent, leaf := path.Split(rel)
	if parent == "" {
		parent = "."
	}
	dir, err := root.Open(strings.TrimSuffix(parent, "/"))
	if err != nil {
		return Node{}, err
	}
	return Node{dir, leaf}, nil
}

func (n Node) Close() { n.Dir.Close() }

func (n Node) Fd() int { return int(n.Dir.Fd()) }

func (n Node) Lstat() (unix.Stat_t, error) {
	var st unix.Stat_t
	err := unix.Fstatat(n.Fd(), n.Leaf, &st, unix.AT_SYMLINK_NOFOLLOW)
	return st, err
}

// Open opens the node itself, a link as the link: for what has no call that takes a folder and a name.
func (n Node) Open() (int, error) {
	return unix.Openat(n.Fd(), n.Leaf, unix.O_EVTONLY|unix.O_SYMLINK|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
}

func (n Node) Chown(uid, gid int) error {
	return unix.Fchownat(n.Fd(), n.Leaf, uid, gid, unix.AT_SYMLINK_NOFOLLOW)
}

func (n Node) Chmod(mode uint32) error {
	return unix.Fchmodat(n.Fd(), n.Leaf, mode&0o7777, unix.AT_SYMLINK_NOFOLLOW)
}

func (n Node) Chflags(flags uint32) error {
	fd, err := n.Open()
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return unix.Fchflags(fd, int(flags))
}

// Xattrs are the node's extended attributes.
func (n Node) Xattrs() (map[string][]byte, error) {
	fd, err := n.Open()
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	return FdXattrs(fd)
}

func FdXattrs(fd int) (map[string][]byte, error) {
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
		value, err := FdXattr(fd, name)
		if err != nil {
			return nil, err
		}
		out[name] = value
	}
	return out, nil
}

func FdXattr(fd int, name string) ([]byte, error) {
	size, err := unix.Fgetxattr(fd, name, nil)
	if err != nil {
		return nil, err
	}
	value := make([]byte, size)
	if size > 0 {
		got, err := unix.Fgetxattr(fd, name, value)
		if err != nil || got != size {
			return nil, fmt.Errorf("the attribute %s changed while it was read", name)
		}
	}
	return value, nil
}

func (n Node) Xattr(name string) ([]byte, error) {
	fd, err := n.Open()
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	return FdXattr(fd, name)
}

// Setxattr sets one attribute; with CREATE it never replaces one that is there.
func (n Node) Setxattr(name string, value []byte, create bool) error {
	fd, err := n.Open()
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	flags := 0
	if create {
		flags = unix.XATTR_CREATE
	}
	return unix.Fsetxattr(fd, name, value, flags)
}

// SetTimes sets the access and modification time, and the creation time. macOS has no call that sets a creation time
// through an open folder and x/sys has none that reads the attribute list, so it is set the way cp -p sets it: a file whose
// modification time is put before its creation time gets that as its creation time too. ABS is the node's whole path,
// for the one case this does not cover (a creation time after the modification time).
func (n Node) SetTimes(st unix.Stat_t, abs string) error {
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
	// attr.h: ATTR_CMN_CRTIME; the last name is not followed, and the folders before it were made by this program
	list := unix.Attrlist{Bitmapcount: 5, Commonattr: unix.ATTR_CMN_CRTIME}
	buf := make([]byte, 16)
	binary.LittleEndian.PutUint64(buf, uint64(st.Btim.Sec)) // a timespec; both of macOS's machines are little-endian
	binary.LittleEndian.PutUint64(buf[8:], uint64(st.Btim.Nsec))
	return unix.Setattrlist(abs, &list, buf, unix.FSOPT_NOFOLLOW)
}

func ReadAll(f *os.File, limit int64) ([]byte, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > limit {
		return nil, fmt.Errorf("%s is no file of a size hao reads", f.Name())
	}
	data := make([]byte, st.Size())
	n, err := f.ReadAt(data, 0)
	if int64(n) == st.Size() {
		err = nil
	}
	return data[:n], err
}

// OpenPlain opens the regular file NAME of ROOT for reading. A link is not followed, wherever it points: what was looked
// at and what was opened are the same file, or nothing is read.
func OpenPlain(root *os.Root, name string) (*os.File, error) {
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
