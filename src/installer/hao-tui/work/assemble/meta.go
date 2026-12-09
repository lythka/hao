package assemble

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/vol"
)

// Owners, modes, flags, times and extended attributes of one file, link or folder of a volume, set without following a
// link. A node is reached through its folder, which os.Root opened: no path is given to the kernel that a link in the
// volume could lead elsewhere.

// metadataFlags is what a copied node's flags are: the source's, with the target's own compression state, and without
// the firmlink bit of a declared firmlink anchor, which APFS sets itself later.
func metadataFlags(source, target uint32, firmlink bool) uint32 {
	mask := uint32(vol.UFCompressed)
	if firmlink {
		mask |= vol.SFFirmlink
	}
	return (source &^ mask) | (target & vol.UFCompressed)
}

// firmlinkName is the attribute of a firmlink anchor, which only APFS writes.
const firmlinkName = "com.apple.fs.firmlink"

// copyMetadata gives REL of DST the owner, mode, access list, attributes, times and flags REL of SRC has. A firmlink
// anchor (FIRMLINK) gets everything but what makes it a firmlink.
func (a *assembler) copyMetadata(ctx context.Context, src, dst *os.Root, srcTop, dstTop, rel string, firmlink bool) error {
	from, err := vol.At(src, rel)
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := vol.At(dst, rel)
	if err != nil {
		return err
	}
	defer to.Close()
	st, err := from.Lstat()
	if err != nil {
		return err
	}
	fail := func(what string, err error) error {
		return fmt.Errorf("/%s: its %s could not be set: %w", rel, what, err)
	}
	if err := to.Chown(int(st.Uid), int(st.Gid)); err != nil {
		return fail("owner", err)
	}
	if err := to.Chmod(uint32(st.Mode)); err != nil {
		return fail("mode", err)
	}
	if err := a.copyACL(ctx, path.Join(srcTop, rel), path.Join(dstTop, rel)); err != nil {
		return fail("access list", err)
	}
	attrs, err := from.Xattrs()
	if err != nil {
		return fail("attributes", err)
	}
	for _, name := range slices.Sorted(maps.Keys(attrs)) {
		if firmlink && name == firmlinkName {
			continue
		}
		if err := to.Setxattr(name, attrs[name], false); err != nil {
			return fail("attribute "+name, err)
		}
	}
	if err := to.SetTimes(st, path.Join(dstTop, rel)); err != nil {
		return fail("times", err)
	}
	now, err := to.Lstat()
	if err != nil {
		return err
	}
	if err := to.Chflags(metadataFlags(st.Flags, now.Flags, firmlink)); err != nil {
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
		n, err := vol.At(dst, f.path)
		if err != nil {
			return nil, err
		}
		st, err := n.Lstat()
		if err == nil && st.Mode&unix.S_IFMT == unix.S_IFLNK {
			err = errors.New("set-ID target became a symlink: " + f.path)
		}
		if err == nil && uint32(st.Mode)&0o7777 != f.mode {
			err = n.Chmod(f.mode)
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
	return append(pyjson.Dumps(rows, 1, false), '\n')
}

func parseSetID(data []byte) ([]setID, error) {
	v, err := pyjson.Decode(data)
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
