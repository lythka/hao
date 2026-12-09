package codesig

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// codesign is given a path, so the folder that holds what it signs must be one nobody else can change: else a file
// could be replaced between hao's write and codesign's open.

// Rights of an access control entry that can change what a folder holds (<sys/kauth.h>): write and add_file,
// delete, append and add_subdirectory, delete_child, writeattr, writeextattr, writesecurity, chown.
const aclWriteRights = 1<<2 | 1<<4 | 1<<5 | 1<<6 | 1<<8 | 1<<10 | 1<<12 | 1<<13

const (
	attrCmnExtendedSecurity = 0x00400000
	fsoptNoFollow           = 0x1
	filesecMagic            = 0x012cc16d
	aceKindMask             = 0xf
	acePermit               = 1
)

// aclGrantsWrite reports whether the extended access control list has an allow entry with a right that can change
// what the file or folder holds. The list is read with getattrlist (no link followed) or fgetattrlist: Go without C
// has no acl_get_link_np. A list that cannot be read counts as granting.
func aclGrantsWrite(path string, fd int) bool {
	list := unix.Attrlist{Bitmapcount: 5, Commonattr: attrCmnExtendedSecurity}
	buf := make([]byte, 64<<10)
	var errno unix.Errno
	if path != "" {
		p, err := unix.BytePtrFromString(path)
		if err != nil {
			return true
		}
		_, _, errno = unix.Syscall6(unix.SYS_GETATTRLIST, uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&list)),
			uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), fsoptNoFollow, 0)
	} else {
		_, _, errno = unix.Syscall6(unix.SYS_FGETATTRLIST, uintptr(fd), uintptr(unsafe.Pointer(&list)),
			uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0, 0)
	}
	if errno != 0 {
		return true
	}
	// u32 length of what follows, then an attrreference: i32 offset from itself, u32 length
	total := le.Uint32(buf)
	if total < 12 || int(total) > len(buf) {
		return true
	}
	off, length := int(int32(le.Uint32(buf[4:]))), int(le.Uint32(buf[8:]))
	if length == 0 {
		return false // no list
	}
	sec := sub(buf, uint64(4+off), uint64(4+off+length))
	// kauth_filesec: magic, owner and group (16 bytes each), then kauth_acl: entry count, flags, entries of
	// 16 bytes of who, flags and rights
	if off < 8 || len(sec) < 44 || le.Uint32(sec) != filesecMagic {
		return true
	}
	count := le.Uint32(sec[36:])
	if count == 0xFFFFFFFF { // KAUTH_FILESEC_NOACL
		return false
	}
	if uint64(len(sec)) < 44+24*uint64(count) {
		return true
	}
	for k := range count {
		e := sec[44+24*k:]
		if le.Uint32(e[16:])&aceKindMask == acePermit && le.Uint32(e[20:])&aclWriteRights != 0 {
			return true
		}
	}
	return false
}

// ACLGrantsWrite reports whether the access control list of PATH (no link followed) lets somebody change it.
func ACLGrantsWrite(path string) bool { return aclGrantsWrite(path, -1) }

// UnsharedDir says why somebody other than this user or root can change the folder PATH (a canonical path), or ""
// if nobody can: it and every folder above it owned by this user or root, without an access list granting a write
// right, PATH not writable by group or others at all (a sticky shared folder such as /tmp is refused too), a folder
// above it only if sticky.
func UnsharedDir(path string) (string, error) {
	uid := uint32(os.Geteuid())
	var parts []string
	for _, p := range strings.Split(path, "/") {
		if p != "" {
			parts = append(parts, p)
		}
	}
	for k := 0; k <= len(parts); k++ {
		p := "/" + strings.Join(parts[:k], "/")
		var st unix.Stat_t
		if err := unix.Lstat(p, &st); err != nil {
			return "", &os.PathError{Op: "lstat", Path: p, Err: err}
		}
		last := k == len(parts)
		if st.Mode&unix.S_IFMT != unix.S_IFDIR {
			return p + " is not a directory", nil
		}
		if st.Uid != 0 && st.Uid != uid {
			return fmt.Sprintf("%s is owned by uid %d", p, st.Uid), nil
		}
		if st.Mode&0o022 != 0 && (last || st.Mode&unix.S_ISVTX == 0) {
			return fmt.Sprintf("%s is writable by group or others (mode %o)", p, st.Mode&0o7777), nil
		}
		if ACLGrantsWrite(p) {
			return p + " has an ACL that grants write", nil
		}
	}
	return "", nil
}

// DirUnshared says why somebody else could rename or replace the entries of the folder open at DIR, or "" if nobody
// can: owned by one of OWNERS, writable by neither group nor others, and without an access list granting a write
// right.
func DirUnshared(dir *os.File, owners ...uint32) (string, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(dir.Fd()), &st); err != nil {
		return "", err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return "not a directory", nil
	}
	ok := false
	for _, o := range owners {
		ok = ok || st.Uid == o
	}
	if !ok {
		return fmt.Sprintf("owned by uid %d", st.Uid), nil
	}
	if st.Mode&0o022 != 0 {
		return fmt.Sprintf("writable by group or others (mode %o)", st.Mode&0o7777), nil
	}
	if aclGrantsWrite("", int(dir.Fd())) {
		return "an ACL grants write", nil
	}
	return "", nil
}

type fileID struct {
	dev int32
	ino uint64
}

// Private is a new folder (mode 0700) for files codesign will read, made only under a parent UnsharedDir accepts
// (TMPDIR, else the system's temporary folder).
type Private struct {
	Name  string
	ident fileID
	files map[string]fileID
}

// NewPrivate makes the folder. An error says to set TMPDIR to a folder only this user can change.
func NewPrivate(prefix string) (*Private, error) {
	parent, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return nil, err
	}
	why, err := UnsharedDir(parent)
	if err != nil {
		return nil, err
	}
	if why != "" {
		return nil, fmt.Errorf("no private place for code-signing work: %s (set TMPDIR to a directory only you can change)", why)
	}
	for {
		var r [6]byte
		rand.Read(r[:])
		name := filepath.Join(parent, prefix+hex.EncodeToString(r[:]))
		if err := unix.Mkdir(name, 0o700); errors.Is(err, unix.EEXIST) {
			continue
		} else if err != nil {
			return nil, &os.PathError{Op: "mkdir", Path: name, Err: err}
		}
		var st unix.Stat_t
		if err := unix.Lstat(name, &st); err != nil {
			return nil, err
		}
		return &Private{Name: name, ident: fileID{st.Dev, st.Ino}, files: map[string]fileID{}}, nil
	}
}

// Created records the file PATH (just written under this folder) by inode, for Check.
func (p *Private) Created(path string) error {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return &os.PathError{Op: "lstat", Path: path, Err: err}
	}
	p.files[path] = fileID{st.Dev, st.Ino}
	return nil
}

// Check confirms, before each codesign, that the path still names that same folder (inode, owner, mode), and that
// each given file under it is still the inode written there.
func (p *Private) Check(paths ...string) error {
	var st unix.Stat_t
	if err := unix.Lstat(p.Name, &st); err != nil {
		return &os.PathError{Op: "lstat", Path: p.Name, Err: err}
	}
	if (fileID{st.Dev, st.Ino}) != p.ident || st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Uid != uint32(os.Geteuid()) || st.Mode&0o077 != 0 {
		return fmt.Errorf("the code-signing work directory %s was replaced or opened up", p.Name)
	}
	for _, f := range paths {
		if err := unix.Lstat(f, &st); err != nil {
			return &os.PathError{Op: "lstat", Path: f, Err: err}
		}
		if id, ok := p.files[f]; !ok || (fileID{st.Dev, st.Ino}) != id || st.Mode&unix.S_IFMT != unix.S_IFREG {
			return fmt.Errorf("%s was replaced before codesign read it", f)
		}
	}
	return nil
}

// Remove deletes the folder and what it holds.
func (p *Private) Remove() { os.RemoveAll(p.Name) }
