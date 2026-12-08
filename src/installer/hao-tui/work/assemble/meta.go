package assemble

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// Owners, modes, flags, times and extended attributes of one file, link or folder of a volume, set without following a
// link. A node is reached through its folder, which os.Root opened: no path is given to the kernel that a link in the
// volume could lead elsewhere.

// The flags that are no content: compression is how the bytes are stored, and a firmlink is made by APFS itself.
const (
	ufCompressed = 0x20
	sfFirmlink   = 0x00800000
	// what stops a file from being replaced: system and user immutable, and restricted
	flagsLocked = 0x00020000 | 0x00000002 | 0x00080000
)

// node is one name in a volume: the folder that holds it, opened, and its last name.
type node struct {
	dir  *os.File
	leaf string
}

// nodeAt opens the folder that holds REL ("" is the volume's top folder).
func nodeAt(root *os.Root, rel string) (node, error) {
	rel = path.Clean("/" + rel)[1:]
	if rel == "" {
		dir, err := root.Open(".")
		return node{dir, "."}, err
	}
	parent, leaf := path.Split(rel)
	if parent == "" {
		parent = "."
	}
	dir, err := root.Open(strings.TrimSuffix(parent, "/"))
	if err != nil {
		return node{}, err
	}
	return node{dir, leaf}, nil
}

func (n node) Close() { n.dir.Close() }

func (n node) fd() int { return int(n.dir.Fd()) }

func (n node) lstat() (unix.Stat_t, error) {
	var st unix.Stat_t
	err := unix.Fstatat(n.fd(), n.leaf, &st, unix.AT_SYMLINK_NOFOLLOW)
	return st, err
}

// open opens the node itself, a link as the link: for what has no call that takes a folder and a name.
func (n node) open() (int, error) {
	return unix.Openat(n.fd(), n.leaf, unix.O_EVTONLY|unix.O_SYMLINK|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
}

func (n node) chown(uid, gid int) error {
	return unix.Fchownat(n.fd(), n.leaf, uid, gid, unix.AT_SYMLINK_NOFOLLOW)
}

func (n node) chmod(mode uint32) error {
	return unix.Fchmodat(n.fd(), n.leaf, mode&0o7777, unix.AT_SYMLINK_NOFOLLOW)
}

func (n node) chflags(flags uint32) error {
	fd, err := n.open()
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return unix.Fchflags(fd, int(flags))
}

// xattrs are the node's extended attributes.
func (n node) xattrs() (map[string][]byte, error) {
	fd, err := n.open()
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	return fdXattrs(fd)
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
		value, err := fdXattr(fd, name)
		if err != nil {
			return nil, err
		}
		out[name] = value
	}
	return out, nil
}

func fdXattr(fd int, name string) ([]byte, error) {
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

func (n node) xattr(name string) ([]byte, error) {
	fd, err := n.open()
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	return fdXattr(fd, name)
}

// setxattr sets one attribute; with CREATE it never replaces one that is there.
func (n node) setxattr(name string, value []byte, create bool) error {
	fd, err := n.open()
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

// setTimes sets the access and modification time, and the creation time. macOS has no call that sets a creation time
// through an open folder and x/sys has none that reads the attribute list, so it is set the way cp -p sets it: a file whose
// modification time is put before its creation time gets that as its creation time too. ABS is the node's whole path,
// for the one case this does not cover (a creation time after the modification time).
func (n node) setTimes(st unix.Stat_t, abs string) error {
	born := []unix.Timespec{st.Btim, st.Btim}
	if err := unix.UtimesNanoAt(n.fd(), n.leaf, born, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if err := unix.UtimesNanoAt(n.fd(), n.leaf, []unix.Timespec{st.Atim, st.Mtim}, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	now, err := n.lstat()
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

// metadataFlags is what a copied node's flags are: the source's, with the target's own compression state, and without
// the firmlink bit of a declared firmlink anchor, which APFS sets itself later.
func metadataFlags(source, target uint32, firmlink bool) uint32 {
	mask := uint32(ufCompressed)
	if firmlink {
		mask |= sfFirmlink
	}
	return (source &^ mask) | (target & ufCompressed)
}

// firmlinkName is the attribute of a firmlink anchor, which only APFS writes.
const firmlinkName = "com.apple.fs.firmlink"

// copyMetadata gives REL of DST the owner, mode, access list, attributes, times and flags REL of SRC has. A firmlink
// anchor (FIRMLINK) gets everything but what makes it a firmlink.
func (a *assembler) copyMetadata(ctx context.Context, src, dst *os.Root, srcTop, dstTop, rel string, firmlink bool) error {
	from, err := nodeAt(src, rel)
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := nodeAt(dst, rel)
	if err != nil {
		return err
	}
	defer to.Close()
	st, err := from.lstat()
	if err != nil {
		return err
	}
	fail := func(what string, err error) error {
		return fmt.Errorf("/%s: its %s could not be set: %w", rel, what, err)
	}
	if err := to.chown(int(st.Uid), int(st.Gid)); err != nil {
		return fail("owner", err)
	}
	if err := to.chmod(uint32(st.Mode)); err != nil {
		return fail("mode", err)
	}
	if err := a.copyACL(ctx, path.Join(srcTop, rel), path.Join(dstTop, rel)); err != nil {
		return fail("access list", err)
	}
	attrs, err := from.xattrs()
	if err != nil {
		return fail("attributes", err)
	}
	for _, name := range slices.Sorted(mapKeys(attrs)) {
		if firmlink && name == firmlinkName {
			continue
		}
		if err := to.setxattr(name, attrs[name], false); err != nil {
			return fail("attribute "+name, err)
		}
	}
	if err := to.setTimes(st, path.Join(dstTop, rel)); err != nil {
		return fail("times", err)
	}
	now, err := to.lstat()
	if err != nil {
		return err
	}
	if err := to.chflags(metadataFlags(st.Flags, now.Flags, firmlink)); err != nil {
		return fail("flags", err)
	}
	return nil
}

var aclLine = regexp.MustCompile(`^ ([0-9]+): (.+)$`)

// copyACL gives TO the access control list FROM has. Go without C cannot read one: the calls are acl_get_link_np and
// getattrlist, the first is in libc and x/sys has no getattrlist. So ls prints it and chmod sets it, entry by entry, and
// ls prints it again: anything but the same list stops the build.
func (a *assembler) copyACL(ctx context.Context, from, to string) error {
	read := func(p string) ([]string, error) {
		out, err := a.cmd.read(ctx, "ls", "-lde", p)
		if err != nil {
			return nil, err
		}
		var entries []string
		for i, line := range strings.Split(string(out), "\n") {
			if m := aclLine.FindStringSubmatch(line); i > 0 && m != nil {
				entries = append(entries, m[2])
			}
		}
		return entries, nil
	}
	want, err := read(from)
	if err != nil || len(want) == 0 {
		return err
	}
	for i, entry := range want {
		if err := a.cmd.run(ctx, "chmod", "-h", "+a#", strconv.Itoa(i), entry, to); err != nil {
			return err
		}
	}
	got, err := read(to)
	if err != nil {
		return err
	}
	if !slices.Equal(got, want) {
		return fmt.Errorf("it reads back as %q, not %q", got, want)
	}
	return nil
}

// setID is one set-user-ID or set-group-ID file or folder of the source System.
type setID struct {
	path           string
	mode, uid, gid uint32
}

const setIDBits = unix.S_ISUID | unix.S_ISGID

// setIDFiles are the set-ID files and folders at or below REL of ROOT, as lstat reads them; a link is never one.
func setIDFiles(ctx context.Context, root *os.Root, rel string) ([]setID, error) {
	var found []setID
	add := func(name string, info fs.FileInfo) {
		st := info.Sys().(*syscall.Stat_t)
		if st.Mode&setIDBits != 0 && info.Mode()&fs.ModeSymlink == 0 {
			found = append(found, setID{name, uint32(st.Mode) & 0o7777, st.Uid, st.Gid})
		}
	}
	top, err := root.Lstat(rel)
	if err != nil {
		return nil, err
	}
	if !top.IsDir() {
		add(rel, top)
		return found, nil
	}
	err = fs.WalkDir(root.FS(), rel, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		if name == rel {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		add(name, info)
		return nil
	})
	return found, err
}

// restoreSetID puts back the set-ID modes of SRC's REL on DST. ditto drops them when the source volume is mounted nosuid:
// a disk image attached from the USB installer inherits the drive's nosuid, and login, sudo, su and newgrp lost theirs. It
// returns what SRC has, for the check before the seal.
func restoreSetID(ctx context.Context, src, dst *os.Root, rel string) ([]setID, error) {
	found, err := setIDFiles(ctx, src, rel)
	if err != nil {
		return nil, err
	}
	for _, f := range found {
		n, err := nodeAt(dst, f.path)
		if err != nil {
			return nil, err
		}
		st, err := n.lstat()
		if err == nil && st.Mode&unix.S_IFMT == unix.S_IFLNK {
			err = errors.New("set-ID target became a symlink: " + f.path)
		}
		if err == nil && uint32(st.Mode)&0o7777 != f.mode {
			err = n.chmod(f.mode)
		}
		n.Close()
		if err != nil {
			return nil, err
		}
	}
	return found, nil
}

// checkSetID names each set-ID file of the source System whose file in ROOT is a regular file or folder with another
// mode or owner. A file a recipe removed is no problem; one a recipe replaced must keep the mode and owner too.
func checkSetID(expected []setID, root *os.Root) []string {
	var bad []string
	for _, e := range expected {
		info, err := root.Lstat(e.path)
		if err != nil || info.Mode()&fs.ModeSymlink != 0 {
			continue
		}
		st := info.Sys().(*syscall.Stat_t)
		if mode := uint32(st.Mode) & 0o7777; mode != e.mode || st.Uid != e.uid || st.Gid != e.gid {
			bad = append(bad, fmt.Sprintf("/%s is %04o %d:%d, not %04o %d:%d", e.path, mode, st.Uid, st.Gid, e.mode, e.uid, e.gid))
		}
	}
	return bad
}

func setIDJSON(found []setID) []byte {
	rows := []any{}
	for _, f := range found {
		rows = append(rows, []any{f.path, int(f.mode), int(f.uid), int(f.gid)})
	}
	return append(dumps(rows, 1, false), '\n')
}

func parseSetID(data []byte) ([]setID, error) {
	v, err := decodeJSON(data)
	rows, ok := v.([]any)
	if err != nil || !ok {
		return nil, errors.New("the record of the System's set-ID files cannot be read")
	}
	var out []setID
	for _, r := range rows {
		row, _ := r.([]any)
		if len(row) != 4 {
			return nil, errors.New("the record of the System's set-ID files cannot be read")
		}
		name, _ := row[0].(string)
		var n [3]uint32
		for i := range n {
			v, err := strconv.ParseUint(fmt.Sprint(row[i+1]), 10, 32)
			if err != nil {
				return nil, errors.New("the record of the System's set-ID files cannot be read")
			}
			n[i] = uint32(v)
		}
		out = append(out, setID{name, n[0], n[1], n[2]})
	}
	return out, nil
}
