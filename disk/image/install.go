package image

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/work"
)

const (
	flagUFCompressed uint32 = 0x20
	flagSFRestricted uint32 = 0x00080000
	flagSFFirmlink   uint32 = 0x00800000
	flagLocked       uint32 = 0x00020000 | 0x00000002 | flagSFRestricted
)

type rootNode struct {
	dir  *os.File
	leaf string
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

func (n rootNode) close()  { n.dir.Close() }
func (n rootNode) fd() int { return int(n.dir.Fd()) }

func (n rootNode) lstat() (unix.Stat_t, error) {
	var st unix.Stat_t
	return st, unix.Fstatat(n.fd(), n.leaf, &st, unix.AT_SYMLINK_NOFOLLOW)
}

func (n rootNode) openEvt() (int, error) {
	return unix.Openat(n.fd(), n.leaf, unix.O_EVTONLY|unix.O_SYMLINK|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
}

func (n rootNode) openNoFollow() (*os.File, error) {
	fd, err := unix.Openat(n.fd(), n.leaf, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), n.leaf), nil
}

func (n rootNode) chown(uid, gid int) error {
	return unix.Fchownat(n.fd(), n.leaf, uid, gid, unix.AT_SYMLINK_NOFOLLOW)
}

func (n rootNode) chmod(mode uint32) error {
	return unix.Fchmodat(n.fd(), n.leaf, mode&0o7777, unix.AT_SYMLINK_NOFOLLOW)
}

func (n rootNode) chflags(flags uint32) error {
	fd, err := n.openEvt()
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return unix.Fchflags(fd, int(flags))
}

func (n rootNode) setxattr(name string, value []byte) error {
	fd, err := n.openEvt()
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return unix.Fsetxattr(fd, name, value, 0)
}

func (n rootNode) setTimes(st unix.Stat_t, abs string) error {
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

func copyXattrs(r, w *os.File) error {
	xs, err := fdXattrs(int(r.Fd()))
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(xs)) {
		if err := unix.Fsetxattr(int(w.Fd()), name, xs[name], 0); err != nil {
			return fmt.Errorf("extended attribute %s: %w", name, err)
		}
	}
	return nil
}

func openPlainFile(root *os.Root, name string) (*os.File, error) {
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

func unlockRoot(root *os.Root, name string) error {
	one := func(rel string) error {
		n, err := nodeAt(root, rel)
		if err != nil {
			return err
		}
		defer n.close()
		st, err := n.lstat()
		if err != nil || st.Flags&flagLocked == 0 {
			return err
		}
		return n.chflags(st.Flags &^ flagLocked)
	}
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return one(name)
	}
	return fs.WalkDir(root.FS(), name, func(rel string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return one(rel)
	})
}

// ApplyTahoePlan executes a pure TahoeInstallPlan onto targetRoot, reading verified payload files
// from the read-only artifact root art. Disk exclusively owns mounted volume mutation and metadata.
func ApplyTahoePlan(ctx context.Context, rep *work.Report, art, root *os.Root, plan *producer.TahoeInstallPlan) error {
	if plan == nil {
		return errors.New("apply tahoe plan: nil plan")
	}
	var count func(int64)
	if rep != nil {
		count = rep.Add
	}
	for _, rel := range plan.ReplaceRoots {
		if err := root.MkdirAll(path.Dir(rel), 0o755); err != nil {
			return err
		}
		if _, err := root.Lstat(rel); err == nil {
			if err := unlockRoot(root, rel); err != nil {
				return err
			}
			if err := root.RemoveAll(rel); err != nil {
				return err
			}
		}
	}
	for _, e := range plan.Entries {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		if err := root.MkdirAll(path.Dir(e.Path), 0o755); err != nil {
			return err
		}
		switch e.Kind {
		case "directory":
			if err := root.MkdirAll(e.Path, 0o755); err != nil {
				return err
			}
		case "symlink":
			if err := root.Symlink(e.LinkTarget, e.Path); err != nil {
				return err
			}
		case "file":
			src, err := openPlainFile(art, path.Join("payload", plan.Role, e.Path))
			if err != nil {
				return err
			}
			sum, _, err := work.NewFile(ctx, root, e.Path, 0o644, src, count)
			src.Close()
			if err != nil {
				return err
			}
			if sum != e.SHA256 {
				return errors.New("donor file differs from manifest: " + path.Join(art.Name(), "payload", plan.Role, e.Path))
			}
		default:
			return errors.New("unknown donor entry kind: " + e.Kind)
		}
	}
	for _, e := range slices.Backward(plan.Entries) {
		n, err := nodeAt(root, e.Path)
		if err != nil {
			return fmt.Errorf("/%s: %w", e.Path, err)
		}
		err = applyTahoeMeta(n, e)
		n.close()
		if err != nil {
			return fmt.Errorf("/%s: %w", e.Path, err)
		}
	}
	return nil
}

func applyTahoeMeta(n rootNode, e producer.TahoeInstallEntry) error {
	if err := n.chown(int(e.UID), int(e.GID)); err != nil {
		return err
	}
	if err := n.chmod(e.Mode); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(e.Xattrs)) {
		if err := n.setxattr(name, e.Xattrs[name]); err != nil {
			return fmt.Errorf("attribute %s: %w", name, err)
		}
	}
	if e.MtimeNS != nil {
		ts := unix.NsecToTimespec(*e.MtimeNS)
		if err := unix.UtimesNanoAt(n.fd(), n.leaf, []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return err
		}
	}
	st, err := n.lstat()
	if err != nil {
		return err
	}
	return n.chflags(e.Flags&^(flagUFCompressed|flagSFFirmlink) | st.Flags&flagUFCompressed)
}

// ApplyHardwarePlan executes a pure HardwareApplyPlan onto mounted offline System and Data roots,
// reading overlay files from art and generated plists from stageDir.
func ApplyHardwarePlan(ctx context.Context, rep *work.Report, art *os.Root, stageDir string, sys, data *os.Root, uid, gid int, plan *producer.HardwareApplyPlan) error {
	if plan == nil {
		return errors.New("apply hardware plan: nil plan")
	}
	top, err := os.Stat("/")
	if err != nil {
		return err
	}
	for _, r := range []*os.Root{sys, data} {
		if st, err := r.Stat("."); err != nil || os.SameFile(st, top) {
			return errors.Join(errors.New("offline System/Data roots are required; refusing the booted root"), err)
		}
	}
	removeAny := func(r *os.Root, name string) error {
		st, err := r.Lstat(name)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			return err
		case st.Mode().IsRegular() || st.Mode()&fs.ModeSymlink != 0:
			return r.Remove(name)
		}
		return r.RemoveAll(name)
	}
	for _, rel := range plan.DataRemovals {
		if err := removeAny(data, rel); err != nil {
			return err
		}
	}
	for _, rel := range plan.DataPrefWrites {
		raw, err := os.ReadFile(filepath.Join(stageDir, "data", filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		f, err := data.OpenFile(rel, os.O_WRONLY|os.O_TRUNC, 0)
		if err != nil {
			return err
		}
		_, werr := f.Write(raw)
		if err := errors.Join(werr, f.Close()); err != nil {
			return err
		}
	}
	if plan.DataRelocateDir != "" {
		if err := data.MkdirAll(plan.DataRelocateDir, 0o755); err != nil {
			return err
		}
	}
	for _, rn := range plan.DataRenames {
		if err := removeAny(data, rn.To); err != nil {
			return err
		}
		if err := data.Rename(rn.From, rn.To); err != nil {
			return err
		}
	}
	in := &hwInstaller{ctx: ctx, art: art, sys: sys, uid: uid, gid: gid}
	if rep != nil {
		in.count = rep.Add
	}
	mergedMojaveOpenGL := false
	for _, op := range plan.SystemOps {
		if rep != nil {
			rep.Item(op.Dest)
		}
		if op.Operation == "Remove System Volume" {
			rel := strings.TrimLeft(path.Clean("/"+op.Dest), "/")
			if _, err := sys.Lstat(rel); err == nil {
				if err := unlockRoot(sys, rel); err != nil {
					return err
				}
				if err := removeAny(sys, rel); err != nil {
					return err
				}
			}
			continue
		}
		if err := in.entry(op.Operation, op.SrcRel, op.ParentRel); err != nil {
			return err
		}
		if path.Clean("/"+op.Dest) == "/System/Library/Frameworks/OpenGL.framework" &&
			strings.HasPrefix(op.SrcRel, "payload/10.14.") {
			mergedMojaveOpenGL = true
		}
	}
	if mergedMojaveOpenGL {
		if err := routeNonMetalGLVMPlugin(ctx, sys, uid, gid, in.count); err != nil {
			return err
		}
	}
	for _, rb := range plan.SymbolRebinds {
		if err := applySymbolRebind(sys, uid, gid, rb); err != nil {
			return err
		}
	}
	if plan.RepairSrcRel != "" && plan.RepairDstRel != "" {
		if err := in.installRepair(data, plan.RepairSrcRel, plan.RepairDstRel); err != nil {
			return err
		}
	}
	if plan.RecordStageRel != "" && plan.RecordDstRel != "" {
		raw, err := os.ReadFile(filepath.Join(stageDir, filepath.FromSlash(plan.RecordStageRel)))
		if err != nil {
			return err
		}
		f, err := sys.OpenFile(plan.RecordDstRel, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
		if err != nil {
			return err
		}
		_, werr := f.Write(raw)
		if err := errors.Join(werr, f.Close()); err != nil {
			return err
		}
		if err := errors.Join(sys.Chmod(plan.RecordDstRel, 0o644), sys.Chown(plan.RecordDstRel, uid, gid)); err != nil {
			return err
		}
	}
	return nil
}

type hwInstaller struct {
	ctx      context.Context
	art, sys *os.Root
	uid, gid int
	count    func(int64)
}

func (in *hwInstaller) entry(op, src, parent string) error {
	dst := path.Join(parent, path.Base(src))
	if op == "Merge System Volume" || op == "Merge Data Volume" {
		return in.sync(src, dst, true)
	}
	st, err := in.art.Stat(src)
	tree := err == nil && st.IsDir()
	if _, err := in.sys.Stat(dst); err == nil {
		if !tree {
			if l, err := in.sys.Lstat(dst); err == nil && l.IsDir() {
				return fmt.Errorf("rm: %s: is a directory", dst)
			}
			err = in.sys.Remove(dst)
		} else {
			err = in.sys.RemoveAll(dst)
		}
		if err != nil {
			return err
		}
	}
	if !tree {
		return in.copyFile(src, dst)
	}
	return in.copyTree(src, dst)
}

func (in *hwInstaller) own(name string, link bool) error {
	if link {
		n, err := nodeAt(in.sys, name)
		if err != nil {
			return err
		}
		defer n.close()
		return errors.Join(n.chmod(0o755), n.chown(in.uid, in.gid))
	}
	return errors.Join(in.sys.Chmod(name, 0o755), in.sys.Chown(name, in.uid, in.gid))
}

func (in *hwInstaller) write(r *os.File, dst string, finish func(*os.File) error) (string, error) {
	w, err := in.sys.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	sum, _, err := work.CopyHash(in.ctx, w, r, in.count)
	if err == nil {
		err = finish(w)
	}
	if err = errors.Join(err, w.Close()); err != nil {
		return "", errors.Join(err, in.sys.Remove(dst))
	}
	return sum, nil
}

func (in *hwInstaller) copyFile(src, dst string) error {
	r, err := in.art.Open(src)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.New("Source file not found: " + src)
	} else if err != nil {
		return err
	}
	defer r.Close()
	if st, err := r.Stat(); err != nil || !st.Mode().IsRegular() {
		return errors.Join(fmt.Errorf("%s is not a file", src), err)
	}
	if _, err := in.write(r, dst, func(w *os.File) error { return copyXattrs(r, w) }); err != nil {
		return err
	}
	return in.own(dst, false)
}

func (in *hwInstaller) copyTree(src, dst string) error {
	st, err := in.art.Lstat(src)
	if err != nil {
		return err
	}
	switch {
	case st.Mode()&fs.ModeSymlink != 0:
		target, err := in.art.Readlink(src)
		if err != nil {
			return err
		}
		if err := in.sys.Symlink(target, dst); err != nil {
			return err
		}
		return in.own(dst, true)
	case st.Mode().IsRegular():
		return in.copyFile(src, dst)
	case !st.IsDir():
		return fmt.Errorf("%s is not a file, folder or link", src)
	}
	if err := in.sys.Mkdir(dst, 0o700); err != nil {
		return err
	}
	r, err := in.art.Open(src)
	if err != nil {
		return err
	}
	w, err := in.sys.Open(dst)
	if err != nil {
		r.Close()
		return err
	}
	xerr := copyXattrs(r, w)
	r.Close()
	w.Close()
	if xerr != nil {
		return xerr
	}
	entries, err := in.list(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := in.copyTree(path.Join(src, e.Name()), path.Join(dst, e.Name())); err != nil {
			return err
		}
	}
	return in.own(dst, false)
}

func (in *hwInstaller) list(dir string) ([]fs.DirEntry, error) {
	f, err := in.art.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.ReadDir(-1)
}

func (in *hwInstaller) sync(src, dst string, top bool) error {
	if err := context.Cause(in.ctx); err != nil {
		return err
	}
	sn, err := nodeAt(in.art, src)
	if err != nil {
		return fmt.Errorf("rsync: %s: %w", src, err)
	}
	defer sn.close()
	st, err := sn.lstat()
	if err != nil {
		return fmt.Errorf("rsync: %s: %w", src, err)
	}
	dn, err := nodeAt(in.sys, dst)
	if err != nil {
		return err
	}
	defer dn.close()
	old, err := dn.lstat()
	there := err == nil
	if err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	kind, oldKind := st.Mode&unix.S_IFMT, old.Mode&unix.S_IFMT
	mtime := time.Unix(st.Mtim.Sec, 0)
	switch kind {
	case unix.S_IFDIR:
		if there && oldKind != unix.S_IFDIR {
			if err := in.sys.Remove(dst); err != nil {
				return err
			}
			there = false
		}
		if !there {
			if err := in.sys.Mkdir(dst, 0o700); err != nil {
				return err
			}
		}
		entries, err := in.list(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := in.sync(path.Join(src, e.Name()), path.Join(dst, e.Name()), false); err != nil {
				return err
			}
		}
		return errors.Join(in.own(dst, false), in.sys.Chtimes(dst, mtime, mtime))
	case unix.S_IFLNK:
		target, err := in.art.Readlink(src)
		if err != nil {
			return err
		}
		if was, _ := in.sys.Readlink(dst); !there || oldKind != unix.S_IFLNK || was != target {
			if there {
				if err := in.sys.Remove(dst); err != nil {
					return err
				}
			}
			if err := in.sys.Symlink(target, dst); err != nil {
				return err
			}
		}
		at := []unix.Timespec{{Sec: st.Mtim.Sec}, {Sec: st.Mtim.Sec}}
		return errors.Join(dn.chmod(uint32(st.Mode)), dn.chown(in.uid, in.gid),
			unix.UtimesNanoAt(dn.fd(), dn.leaf, at, unix.AT_SYMLINK_NOFOLLOW))
	case unix.S_IFREG:
	default:
		return fmt.Errorf("%s is not a file, folder or link", src)
	}
	if there && oldKind == unix.S_IFREG && old.Size == st.Size && old.Mtim.Sec == st.Mtim.Sec {
		if !top && old.Nlink > 1 {
			return nil
		}
		return in.own(dst, false)
	}
	if there && oldKind == unix.S_IFDIR {
		return fmt.Errorf("rsync: cannot put a file in place of the folder %s", dst)
	}
	r, err := in.art.Open(src)
	if err != nil {
		return err
	}
	defer r.Close()
	tmp := ""
	for i := 0; tmp == ""; i++ {
		tmp = path.Join(path.Dir(dst), "."+path.Base(dst)+".hao"+strconv.Itoa(i))
		if _, err := in.sys.Lstat(tmp); err == nil {
			tmp = ""
		}
	}
	if _, err := in.write(r, tmp, func(*os.File) error { return nil }); err != nil {
		return err
	}
	err = errors.Join(in.own(tmp, false), in.sys.Chtimes(tmp, mtime, mtime))
	if err == nil {
		err = in.sys.Rename(tmp, dst)
	}
	if err != nil {
		return errors.Join(err, in.sys.Remove(tmp))
	}
	return nil
}

func (in *hwInstaller) installRepair(data *os.Root, srcRel, dstRel string) error {
	if err := data.MkdirAll(path.Dir(dstRel), 0o755); err != nil {
		return err
	}
	sn, err := nodeAt(in.art, srcRel)
	if err != nil {
		return err
	}
	defer sn.close()
	r, err := sn.openNoFollow()
	if err != nil {
		return err
	}
	defer r.Close()
	var st unix.Stat_t
	if err := unix.Fstat(int(r.Fd()), &st); err != nil {
		return err
	}
	if l, err := data.Lstat(dstRel); err == nil {
		if l.IsDir() {
			return errors.New("Data's " + dstRel + " is a folder")
		}
		if err := data.Remove(dstRel); err != nil {
			return err
		}
	}
	dataIn := *in
	dataIn.sys = data
	if _, err := dataIn.write(r, dstRel, func(w *os.File) error { return copyXattrs(r, w) }); err != nil {
		return err
	}
	n, err := nodeAt(data, dstRel)
	if err != nil {
		return err
	}
	defer n.close()
	if err := n.setTimes(st, path.Join(data.Name(), dstRel)); err != nil {
		return err
	}
	if flags := st.Flags &^ flagUFCompressed; flags != 0 {
		if err := n.chflags(flags); err != nil {
			return err
		}
	}
	return dataIn.own(dstRel, false)
}


// routeNonMetalGLVMPlugin routes OpenGL.framework's libGLVMPlugin.dylib to Tahoe's platform-signed
// libGLVMPlugin32023.dylib when Mojave 10.14.x OpenGL.framework is merged onto Darwin 27 so CVMCompiler
// compiles legacy non-Metal GL shaders (HD 3000 / TeraScale 2) against Tahoe's LLVM 32023 bitcode.
func routeNonMetalGLVMPlugin(ctx context.Context, sys *os.Root, uid, gid int, count func(int64)) error {
	const (
		libsDir = "System/Library/Frameworks/OpenGL.framework/Versions/A/Libraries"
		srcRel  = libsDir + "/libGLVMPlugin32023.dylib"
		dstRel  = libsDir + "/libGLVMPlugin.dylib"
	)
	st, err := sys.Lstat(srcRel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return nil
	}
	r, err := openPlainFile(sys, srcRel)
	if err != nil {
		return err
	}
	defer r.Close()
	if _, err := sys.Lstat(dstRel); err == nil {
		if err := unlockRoot(sys, dstRel); err != nil {
			return err
		}
	}
	tmp := libsDir + "/.libGLVMPlugin.dylib.hao"
	_ = sys.Remove(tmp)
	w, err := sys.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, _, err = work.CopyHash(ctx, w, r, count)
	if err == nil {
		err = copyXattrs(r, w)
	}
	if err = errors.Join(err, w.Close()); err != nil {
		return errors.Join(err, sys.Remove(tmp))
	}
	err = errors.Join(sys.Chmod(tmp, 0o755), sys.Chown(tmp, uid, gid), sys.Chtimes(tmp, st.ModTime(), st.ModTime()))
	if err == nil {
		err = sys.Rename(tmp, dstRel)
	}
	if err != nil {
		return errors.Join(err, sys.Remove(tmp))
	}
	return nil
}
