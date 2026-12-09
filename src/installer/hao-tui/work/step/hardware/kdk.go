package hardware

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/vol"
)

const (
	cpuX86   = 0x01000007
	cpuARM64 = 0x0100000c
)

// KDK is what IntelKDK left out and cut, as paths inside the folder it made, sorted.
type KDK struct {
	Excluded []string `json:"excluded_bundles"` // bundles whose code is arm64e only
	Thinned  []string `json:"thinned"`          // programs cut to their x86_64 slice
}

// debugName is a name the kit has for debugging only: symbols, development and KASAN builds.
func debugName(name string) bool {
	return strings.HasSuffix(name, ".dSYM") || strings.HasSuffix(name, "_development") || strings.HasSuffix(name, "_kasan")
}

// IntelKDK makes the new folder OUT from SRC, the kit's System/Library/Extensions, as OCLP's kdk_intel_payload.py
// prepares it: without what debugName names, without the kernel extensions whose code is arm64e only, and with every fat
// program inside a kernel extension cut to its generic x86_64 slice. Folders, files and links keep their modes, times and
// flags; extended attributes are not copied (Python's shutil copies none on macOS). Every program inside a kernel
// extension is read before anything is made, and a fat header that does not hold together is refused. OUT is there only
// when it is whole.
func IntelKDK(ctx context.Context, rep *work.Report, src, out string) (k KDK, err error) {
	if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
		return k, errors.Join(errors.New("payload staging destination already exists"), err)
	}
	from, err := os.OpenRoot(src)
	if err != nil {
		return k, err
	}
	defer from.Close()
	excluded, thin := map[string]bool{}, map[string][2]int64{}
	err = fs.WalkDir(from.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil || rel == "." {
			return err
		}
		if d.IsDir() {
			if debugName(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || debugName(d.Name()) {
			return nil
		}
		bundle := path.Dir(rel)
		for bundle != "." && !kext(path.Base(bundle)) {
			bundle = path.Dir(bundle)
		}
		if bundle == "." {
			return nil
		}
		f, err := from.Open(rel)
		if err != nil {
			return err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return err
		}
		arches, x86, err := header(f, st.Size())
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		if len(arches) > 0 && !slices.ContainsFunc(arches, func(a [2]uint32) bool { return a != [2]uint32{cpuARM64, 2} }) {
			excluded[bundle] = true
		} else if x86 != nil {
			thin[rel] = *x86
		}
		return context.Cause(ctx)
	})
	if err != nil {
		return k, err
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o777); err != nil {
		return k, err
	}
	if err := os.Mkdir(out, 0o700); err != nil {
		return k, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(out))
		}
	}()
	to, err := os.OpenRoot(out)
	if err != nil {
		return k, err
	}
	defer to.Close()
	c := kdkCopy{ctx: ctx, from: from, to: to, excluded: excluded, thin: thin}
	if rep != nil {
		c.count = rep.Add
	}
	if err := c.tree("."); err != nil {
		return k, err
	}
	k.Excluded = slices.Sorted(maps.Keys(excluded))
	slices.Sort(c.thinned)
	k.Thinned = c.thinned
	return k, nil
}

// kext is pathlib's `suffix == '.kext'`: a name that ends in .kext and is more than that.
func kext(name string) bool { return len(name) > len(".kext") && strings.HasSuffix(name, ".kext") }

type kdkCopy struct {
	ctx      context.Context
	from, to *os.Root
	excluded map[string]bool
	thin     map[string][2]int64
	thinned  []string
	count    func(int64)
}

// tree copies the folder REL and what it holds that is not left out, as shutil.copytree(symlinks=True) copies it.
func (c *kdkCopy) tree(rel string) error {
	d, err := c.from.Open(rel)
	if err != nil {
		return err
	}
	entries, err := d.ReadDir(-1)
	d.Close()
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := path.Join(rel, e.Name())
		if c.excluded[name] || debugName(e.Name()) {
			continue
		}
		if err := context.Cause(c.ctx); err != nil {
			return err
		}
		switch t := e.Type(); {
		case t&fs.ModeSymlink != 0:
			target, err := c.from.Readlink(name)
			if err == nil {
				err = c.to.Symlink(target, name)
			}
			if err == nil {
				err = c.stat(name)
			}
			if err != nil {
				return err
			}
		case t.IsDir():
			if err := c.to.Mkdir(name, 0o700); err != nil {
				return err
			}
			if err := c.tree(name); err != nil {
				return err
			}
		case t.IsRegular():
			if err := c.file(name); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%s is not a file, folder or link", name)
		}
	}
	return c.stat(rel)
}

// file copies the file REL, or only its x86_64 slice when it is a program to cut.
func (c *kdkCopy) file(rel string) error {
	r, err := c.from.Open(rel)
	if err != nil {
		return err
	}
	defer r.Close()
	var src io.Reader = r
	part, cut := c.thin[rel]
	if cut {
		src = io.NewSectionReader(r, part[0], part[1])
	}
	w, err := c.to.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	n, err := work.Copy(c.ctx, w, src, c.count)
	if err = errors.Join(err, w.Close()); err == nil && cut && n != part[1] {
		err = errors.New("source changed while thinning")
	}
	if err != nil {
		return fmt.Errorf("%s: %w", rel, err)
	}
	if cut {
		c.thinned = append(c.thinned, rel)
	}
	return c.stat(rel)
}

// stat gives REL the source's times, mode and flags, in shutil.copystat's order; a link is not followed.
func (c *kdkCopy) stat(rel string) error {
	sn, err := vol.At(c.from, rel)
	if err != nil {
		return err
	}
	defer sn.Close()
	st, err := sn.Lstat()
	if err != nil {
		return err
	}
	n, err := vol.At(c.to, rel)
	if err != nil {
		return err
	}
	defer n.Close()
	if err := unix.UtimesNanoAt(n.Fd(), n.Leaf, []unix.Timespec{st.Atim, st.Mtim}, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if err := n.Chmod(uint32(st.Mode)); err != nil {
		return err
	}
	if st.Flags != 0 {
		return n.Chflags(st.Flags)
	}
	return nil
}

// header reads the Mach-O header of R, SIZE bytes long: its architectures (CPU and subtype without capability bits) and,
// for a fat file, where its generic x86_64 slice is. Anything that is no 64-bit or fat Mach-O has none. A fat header that
// does not hold together is refused with OCLP's words.
func header(r io.ReaderAt, size int64) (arches [][2]uint32, x86 *[2]int64, err error) {
	var b [12]byte
	if n, _ := r.ReadAt(b[:4], 0); n < 4 {
		return nil, nil, nil
	}
	var order binary.ByteOrder = binary.BigEndian
	wide := false
	switch string(b[:4]) {
	case "\xcf\xfa\xed\xfe", "\xfe\xed\xfa\xcf":
		if b[0] == 0xcf {
			order = binary.LittleEndian
		}
		if n, _ := r.ReadAt(b[:8], 4); n != 8 {
			return nil, nil, errors.New("truncated Mach-O")
		}
		return [][2]uint32{{order.Uint32(b[:]), order.Uint32(b[4:]) & 0xffffff}}, nil, nil
	case "\xca\xfe\xba\xbe":
	case "\xbe\xba\xfe\xca":
		order = binary.LittleEndian
	case "\xca\xfe\xba\xbf":
		wide = true
	case "\xbf\xba\xfe\xca":
		order, wide = binary.LittleEndian, true
	default:
		return nil, nil, nil
	}
	if n, _ := r.ReadAt(b[:4], 4); n != 4 {
		return nil, nil, errors.New("truncated fat header")
	}
	count, width := uint64(order.Uint32(b[:])), uint64(20)
	if wide {
		width = 32
	}
	end := uint64(size)
	if count < 1 || count > 64 || 8+count*width > end {
		return nil, nil, errors.New("invalid fat architecture count")
	}
	table := make([]byte, count*width)
	if _, err := r.ReadAt(table, 8); err != nil {
		return nil, nil, err
	}
	type slice struct {
		cpu, sub uint32
		off, n   uint64
	}
	var all []slice
	hasX86 := false
	for i := range count {
		e := table[i*width:]
		s := slice{cpu: order.Uint32(e), sub: order.Uint32(e[4:]) & 0xffffff}
		var align uint32
		if wide {
			s.off, s.n, align = order.Uint64(e[8:]), order.Uint64(e[16:]), order.Uint32(e[24:])
		} else {
			s.off, s.n, align = uint64(order.Uint32(e[8:])), uint64(order.Uint32(e[12:])), order.Uint32(e[16:])
		}
		if align > 30 || s.off%(1<<align) != 0 || s.off < 8+count*width || s.n < 12 || s.n > end || s.off > end-s.n {
			return nil, nil, errors.New("invalid fat slice bounds")
		}
		if slices.ContainsFunc(all, func(o slice) bool { return s.off < o.off+o.n && o.off < s.off+s.n }) {
			return nil, nil, errors.New("overlapping fat slices")
		}
		if slices.ContainsFunc(all, func(o slice) bool { return s.cpu == o.cpu && s.sub == o.sub }) {
			return nil, nil, errors.New("duplicate fat architecture")
		}
		all = append(all, s)
		hasX86 = hasX86 || s.cpu == cpuX86
		if s.cpu == cpuX86 && s.sub == 3 {
			x86 = &[2]int64{int64(s.off), int64(s.n)}
		}
	}
	if hasX86 && x86 == nil {
		return nil, nil, errors.New("generic x86_64 slice absent")
	}
	for _, s := range all {
		// capability bits in the slice's own subtype are allowed, but it must be the architecture the table says
		if n, _ := r.ReadAt(b[:12], int64(s.off)); n != 12 || string(b[:4]) != "\xcf\xfa\xed\xfe" ||
			binary.LittleEndian.Uint32(b[4:]) != s.cpu || binary.LittleEndian.Uint32(b[8:])&0xffffff != s.sub {
			return nil, nil, errors.New("fat slice header mismatch")
		}
		arches = append(arches, [2]uint32{s.cpu, s.sub})
	}
	return arches, x86, nil
}
