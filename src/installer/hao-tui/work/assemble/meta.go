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

const rootlessXattr = "com.apple.rootless"

// copyLinkMeta copies owner, mode, com.apple.rootless xattr, times, and non-compression BSD flags
// from REL of SRC to the newly created symlink REL of DST, purely in-process (no subprocesses).
func copyLinkMeta(src, dst *os.Root, dstTop, rel string) error {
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
	if err := to.Chown(int(st.Uid), int(st.Gid)); err != nil {
		return fmt.Errorf("/%s: its owner could not be set: %w", rel, err)
	}
	if err := to.Chmod(uint32(st.Mode)); err != nil {
		return fmt.Errorf("/%s: its mode could not be set: %w", rel, err)
	}
	if st.Flags&vol.SFRestricted != 0 {
		if val, xerr := from.Xattr(rootlessXattr); xerr == nil {
			if err := to.Setxattr(rootlessXattr, val, false); err != nil {
				return fmt.Errorf("/%s: its %s attribute could not be set: %w", rel, rootlessXattr, err)
			}
		} else if !errors.Is(xerr, unix.ENOATTR) {
			return fmt.Errorf("/%s: reading %s: %w", rel, rootlessXattr, xerr)
		}
	}
	if err := to.SetTimes(st, path.Join(dstTop, rel)); err != nil {
		return fmt.Errorf("/%s: its times could not be set: %w", rel, err)
	}
	now, err := to.Lstat()
	if err != nil {
		return err
	}
	wantFlags := metadataFlags(st.Flags, now.Flags, false)
	if now.Flags != wantFlags {
		if err := to.Chflags(wantFlags); err != nil {
			return fmt.Errorf("/%s: its flags could not be set: %w", rel, err)
		}
	}
	return nil
}

// restoreSetID puts back the set-ID modes, BSD flags (SF_RESTRICTED, SF_NOUNLINK, UF_HIDDEN, etc.),
// and com.apple.rootless xattrs of SRC's REL on DST that ditto drops (nosuid mounts drop set-ID bits,
// and BOMCopier/ditto drops SF_RESTRICTED, SF_NOUNLINK, UF_HIDDEN, and com.apple.rootless on symlinks
// and copied directory roots). It returns the source's set-ID entries for the check before the seal.
func restoreSetID(ctx context.Context, src, dst *os.Root, rel string) ([]setID, error) {
	var found []setID
	type pendingDirFlag struct {
		path  string
		flags uint32
	}
	var dirFlags []pendingDirFlag

	checkNode := func(name string, info fs.FileInfo) error {
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return nil
		}
		isLink := info.Mode()&fs.ModeSymlink != 0
		needSetID := !isLink && st.Mode&setIDBits != 0
		if needSetID {
			found = append(found, setID{name, uint32(st.Mode) & 0o7777, st.Uid, st.Gid})
		}
		wantSrcFlags := st.Flags &^ vol.UFCompressed
		needRootless := st.Flags&vol.SFRestricted != 0
		if !needSetID && wantSrcFlags == 0 {
			return nil
		}

		to, err := vol.At(dst, name)
		if err != nil {
			return err
		}
		defer to.Close()
		dstSt, err := to.Lstat()
		if err != nil {
			return err
		}
		if needSetID {
			if dstSt.Mode&unix.S_IFMT == unix.S_IFLNK {
				return errors.New("set-ID target became a symlink: " + name)
			}
			if uint32(dstSt.Mode)&0o7777 != uint32(st.Mode)&0o7777 {
				if err := to.Chmod(uint32(st.Mode) & 0o7777); err != nil {
					return err
				}
			}
		}
		if needRootless {
			from, ferr := vol.At(src, name)
			if ferr != nil {
				return ferr
			}
			val, xerr := from.Xattr(rootlessXattr)
			from.Close()
			if xerr == nil {
				cur, cerr := to.Xattr(rootlessXattr)
				if errors.Is(cerr, unix.ENOATTR) || (cerr == nil && string(cur) != string(val)) {
					if err := to.Setxattr(rootlessXattr, val, false); err != nil {
						return fmt.Errorf("/%s: its %s attribute could not be set: %w", name, rootlessXattr, err)
					}
				} else if cerr != nil {
					return cerr
				}
			} else if !errors.Is(xerr, unix.ENOATTR) {
				return xerr
			}
		}
		if wantSrcFlags != 0 {
			targetFlags := metadataFlags(st.Flags, dstSt.Flags, false)
			if dstSt.Flags != targetFlags {
				if info.IsDir() {
					// Apply directory flags deepest-first after all children are updated.
					dirFlags = append(dirFlags, pendingDirFlag{path: name, flags: targetFlags})
				} else if err := to.Chflags(targetFlags); err != nil {
					return fmt.Errorf("/%s: its flags could not be set: %w", name, err)
				}
			}
		}
		return nil
	}

	top, err := src.Lstat(rel)
	if err != nil {
		return nil, err
	}
	if err := checkNode(rel, top); err != nil {
		return nil, err
	}
	if top.IsDir() {
		err = fs.WalkDir(src.FS(), rel, func(name string, d fs.DirEntry, werr error) error {
			if werr != nil {
				return werr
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
			return checkNode(name, info)
		})
		if err != nil {
			return nil, err
		}
	}
	// Apply directory flags deepest-first (reverse walk order) so locked/restricted parents never block children.
	for i := len(dirFlags) - 1; i >= 0; i-- {
		df := dirFlags[i]
		to, err := vol.At(dst, df.path)
		if err != nil {
			return nil, err
		}
		err = to.Chflags(df.flags)
		to.Close()
		if err != nil {
			return nil, fmt.Errorf("/%s: its flags could not be set: %w", df.path, err)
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
