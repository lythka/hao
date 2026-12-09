package codesig

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// The readers of hao_macho.py that the packaging tools use: an image's load commands and imports, a dyld shared
// cache's images, and the slices a file's first bytes name. Its export trie reader is not here: no tool of the
// installer reads exports.

// Dependency kinds, by load command.
var dylibKinds = map[uint32]string{0xC: "load", 0x80000018: "weak", 0x8000001F: "reexport", 0x20: "lazy", 0x80000023: "upward"}

const maxSizeofcmds = 16 << 20 // far above any image's load commands

// fixedSize is the smallest cmdsize that holds the fields Image reads from each command.
var fixedSize = map[uint32]int{LCSegment64: 72, LCIDDylib: 24, LCRpath: 12, 0x80000033: 16, 0x80000034: 16, 0x22: 48,
	0x80000022: 48, LCSymtab: 24, LCDysymtab: 32, LCUUID: 24}

// Dep is one library a Mach-O image names.
type Dep struct{ Kind, Name string }

// Import is one imported symbol: the ordinal of the library it comes from, its name, and whether it is weak.
type Import struct {
	Ordinal int
	Name    string
	Weak    bool
}

// Image is one Mach-O image: a thin slice of a file, or an image inside a dyld shared cache.
type Image struct {
	Path     string
	CPU      uint32
	FileType uint32
	ID       string // LC_ID_DYLIB, "" without one
	Deps     []Dep
	Rpaths   []string
	UUID     string // upper-case hex, "" without one

	read         func(off, n uint64) []byte
	cache        *Cache
	baseOff      uint64
	segs         []segment
	fixups, trie *[2]uint32
	dyldinfo     *[10]uint32
	symtab       *[4]uint32
	dysymtab     *[6]uint32
}

type segment struct {
	name                          string
	vm, vmsize, fileoff, filesize uint64
}

func malformed(err error) error { return fmt.Errorf("malformed or truncated Mach-O data (%w)", err) }

func text(b []byte) (string, error) {
	if !utf8.Valid(b) {
		return "", malformed(errors.New("a name that is not UTF-8"))
	}
	return string(b), nil
}

func rstrip(b []byte) []byte { return bytes.TrimRight(b, "\x00") }

// NewImage reads the image whose header READ gives at BASEOFF. READ gives up to N bytes at an offset, fewer at the
// end of what it reads. CACHE is the shared cache the image is in, or nil.
func NewImage(read func(off, n uint64) []byte, baseOff uint64, path string, cache *Cache) (*Image, error) {
	im := &Image{Path: path, read: read, cache: cache, baseOff: baseOff}
	h := read(baseOff, 32)
	if len(h) < 32 {
		return nil, errors.New("truncated Mach-O header: " + path)
	}
	im.CPU, im.FileType = le.Uint32(h[4:]), le.Uint32(h[12:])
	sizeofcmds := le.Uint32(h[20:])
	if le.Uint32(h) != Magic64 {
		return nil, errors.New("not a 64-bit Mach-O: " + path)
	}
	if sizeofcmds > maxSizeofcmds {
		return nil, fmt.Errorf("%s: sizeofcmds %#x", path, sizeofcmds)
	}
	// header + commands, so the shared walk checks every cmdsize; p below is the offset into lc
	lc := read(baseOff+32, uint64(sizeofcmds))
	all := append(bytes.Clone(h[:32]), lc...)
	for c, err := range LoadCommands(all, path, 0) {
		if err != nil {
			return nil, err
		}
		p, sz := c.Off-32, c.Size
		_, isDylib := dylibKinds[c.Cmd]
		need, ok := fixedSize[c.Cmd]
		if !ok {
			need = 8
			if isDylib {
				need = 24
			}
		}
		if sz < need {
			return nil, fmt.Errorf("%s: load command %#x of %d bytes", path, c.Cmd, sz)
		}
		b := lc[p : p+sz]
		switch {
		case c.Cmd == LCSegment64:
			name, err := text(rstrip(b[8:24]))
			if err != nil {
				return nil, err
			}
			im.segs = append(im.segs, segment{name, le.Uint64(b[24:]), le.Uint64(b[32:]), le.Uint64(b[40:]), le.Uint64(b[48:])})
			ns := int(le.Uint32(b[64:]))
			if ns > (sz-72)/80 {
				return nil, fmt.Errorf("%s: %d sections in a %d-byte segment command", path, ns, sz)
			}
			for k := range ns {
				q := 72 + 80*k
				if _, err := text(rstrip(b[q : q+16])); err != nil {
					return nil, err
				}
				if _, err := text(rstrip(b[q+16 : q+32])); err != nil {
					return nil, err
				}
			}
		case isDylib || c.Cmd == LCIDDylib:
			name, err := text(CString(sub(b, uint64(le.Uint32(b[8:])), uint64(sz))))
			if err != nil {
				return nil, err
			}
			if c.Cmd == LCIDDylib {
				im.ID = name
			} else {
				im.Deps = append(im.Deps, Dep{dylibKinds[c.Cmd], name})
			}
		case c.Cmd == LCRpath:
			name, err := text(CString(sub(b, uint64(le.Uint32(b[8:])), uint64(sz))))
			if err != nil {
				return nil, err
			}
			im.Rpaths = append(im.Rpaths, name)
		case c.Cmd == 0x80000033:
			im.trie = &[2]uint32{le.Uint32(b[8:]), le.Uint32(b[12:])}
		case c.Cmd == 0x80000034:
			im.fixups = &[2]uint32{le.Uint32(b[8:]), le.Uint32(b[12:])}
		case c.Cmd == 0x22 || c.Cmd == 0x80000022:
			im.dyldinfo = new([10]uint32)
			for i := range 10 {
				im.dyldinfo[i] = le.Uint32(b[8+4*i:])
			}
		case c.Cmd == LCSymtab:
			im.symtab = &[4]uint32{le.Uint32(b[8:]), le.Uint32(b[12:]), le.Uint32(b[16:]), le.Uint32(b[20:])}
		case c.Cmd == LCDysymtab:
			im.dysymtab = new([6]uint32)
			for i := range 6 {
				im.dysymtab[i] = le.Uint32(b[8+4*i:])
			}
		case c.Cmd == LCUUID:
			im.UUID = fmt.Sprintf("%X", b[8:24])
		}
	}
	return im, nil
}

// linkedit gives the bytes of a __LINKEDIT blob named by file offset (in a cache: through the vm address).
func (im *Image) linkedit(off, size uint64) []byte {
	if size == 0 {
		return nil
	}
	if im.cache == nil {
		return im.read(im.baseOff+off, size)
	}
	for _, s := range im.segs {
		if s.name == "__LINKEDIT" && s.fileoff <= off && off < s.fileoff+s.filesize {
			return im.cache.readVM(s.vm+off-s.fileoff, size)
		}
	}
	return nil
}

var errLEB = errors.New("LEB128 number runs past its table or 64 bits")

// leb reads the 7-bit groups of one LEB128 number of at most 64 bits. The value keeps its low 64 bits.
func leb(b []byte, i int) (r uint64, s uint, last byte, next int, err error) {
	for {
		if i < 0 || i >= len(b) || s >= 70 {
			return 0, 0, 0, 0, errLEB
		}
		c := b[i]
		i++
		if s < 64 {
			r |= uint64(c&0x7f) << s
		}
		s += 7
		if c < 0x80 {
			return r, s, c, i, nil
		}
	}
}

func cstr(b []byte, i uint64) (string, int, error) {
	if i >= uint64(len(b)) {
		return "", 0, errors.New("string without a terminator")
	}
	j := bytes.IndexByte(b[i:], 0)
	if j < 0 {
		return "", 0, errors.New("string without a terminator")
	}
	return latin1(b[i : int(i)+j]), int(i) + j + 1, nil
}

func latin1(b []byte) string {
	if bytes.IndexFunc(b, func(r rune) bool { return r >= 0x80 }) < 0 && utf8.Valid(b) {
		return string(b)
	}
	var s strings.Builder
	for _, c := range b {
		s.WriteRune(rune(c))
	}
	return s.String()
}

var errShort = malformed(errors.New("a table is cut short"))

// Imports lists the image's imported symbols: chained fixups, else (a file) bind opcodes, sorted, else the symbol
// table's undefined symbols.
func (im *Image) Imports() ([]Import, error) {
	if im.fixups != nil {
		b := im.linkedit(uint64(im.fixups[0]), uint64(im.fixups[1]))
		if len(b) < 28 {
			return nil, errShort
		}
		io, so, ic, ifmt := uint64(le.Uint32(b[8:])), uint64(le.Uint32(b[12:])), uint64(le.Uint32(b[16:])), le.Uint32(b[20:])
		if ic > uint64(len(b))/4 {
			return nil, fmt.Errorf("%s: %d chained imports in %d bytes", im.Path, ic, len(b))
		}
		var out []Import
		for k := range ic {
			var o int
			var w bool
			var no uint64
			switch ifmt {
			case 1, 2:
				at := io + 4*k
				if ifmt == 2 {
					at = io + 8*k
				}
				if at+4 > uint64(len(b)) {
					return nil, errShort
				}
				v := le.Uint32(b[at:])
				o, w, no = int(v&0xff), v>>8&1 != 0, uint64(v>>9)
				if o > 0xf0 {
					o -= 0x100
				}
			case 3:
				at := io + 16*k
				if at+8 > uint64(len(b)) {
					return nil, errShort
				}
				v := le.Uint64(b[at:])
				o, w, no = int(v&0xffff), v>>16&1 != 0, v>>32
				if o > 0xfff0 {
					o -= 0x10000
				}
			default:
				return out, nil
			}
			name, _, err := cstr(b, so+no)
			if err != nil {
				return nil, err
			}
			out = append(out, Import{o, name, w})
		}
		return out, nil
	}
	if im.dyldinfo != nil && im.cache == nil {
		set := map[Import]bool{}
		for _, r := range [][2]uint32{{im.dyldinfo[2], im.dyldinfo[3]}, {im.dyldinfo[4], im.dyldinfo[5]}, {im.dyldinfo[6], im.dyldinfo[7]}} {
			if err := bindOpcodes(im.linkedit(uint64(r[0]), uint64(r[1])), set); err != nil {
				return nil, err
			}
		}
		out := make([]Import, 0, len(set))
		for i := range set {
			out = append(out, i)
		}
		slices.SortFunc(out, func(a, b Import) int {
			if a.Ordinal != b.Ordinal {
				return a.Ordinal - b.Ordinal
			}
			if c := strings.Compare(a.Name, b.Name); c != 0 {
				return c
			}
			if a.Weak == b.Weak {
				return 0
			}
			if b.Weak {
				return -1
			}
			return 1
		})
		return out, nil
	}
	if im.symtab != nil && im.dysymtab != nil {
		symoff, nsyms, stroff, strsize := uint64(im.symtab[0]), uint64(im.symtab[1]), uint64(im.symtab[2]), uint64(im.symtab[3])
		iu, nu := uint64(im.dysymtab[4]), uint64(im.dysymtab[5])
		if nu == 0 {
			return nil, nil
		}
		if nu > nsyms {
			return nil, fmt.Errorf("%s: %d undefined symbols of %d", im.Path, nu, nsyms)
		}
		st := im.linkedit(symoff+16*iu, 16*nu)
		strs := im.linkedit(stroff, strsize)
		var out []Import
		for k := range nu {
			if 16*k+16 > uint64(len(st)) {
				return nil, errShort
			}
			strx, desc := le.Uint32(st[16*k:]), le.Uint16(st[16*k+6:])
			o := int(desc >> 8 & 0xff)
			if o >= 0xfe {
				o -= 0x100
			} else if o == 0xfd {
				o = -3
			}
			name, _, err := cstr(strs, uint64(strx))
			if err != nil {
				return nil, err
			}
			out = append(out, Import{o, name, desc&0x40 != 0})
		}
		return out, nil
	}
	return nil, nil
}

func bindOpcodes(b []byte, out map[Import]bool) error {
	i, o, name, weak := 0, 0, "", false
	uleb := func() error {
		_, _, _, next, err := leb(b, i)
		i = next
		return err
	}
	for i < len(b) {
		c := b[i]
		i++
		op, imm := c&0xf0, int(c&0x0f)
		var err error
		switch op {
		case 0x00, 0x50:
		case 0x10:
			o = imm
		case 0x20:
			var r uint64
			r, _, _, i, err = leb(b, i)
			o = int(r)
		case 0x30:
			o = 0
			if imm != 0 {
				o = imm - 16
			}
		case 0x40:
			name, i, err = cstr(b, uint64(i))
			weak = imm&1 != 0
		case 0x60, 0x70, 0x80:
			err = uleb()
		case 0x90, 0xb0:
			out[Import{o, name, weak}] = true
		case 0xa0:
			out[Import{o, name, weak}] = true
			err = uleb()
		case 0xc0:
			out[Import{o, name, weak}] = true
			if err = uleb(); err == nil {
				err = uleb()
			}
		case 0xd0:
			if imm == 0 {
				err = uleb()
			}
		default:
			return nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Cache is a dyld shared cache: its main file and subcaches, with its images by install name.
type Cache struct {
	Path  string
	UUID  string // upper-case hex
	Paths []CachePath

	files  [][]byte
	maps   []mapping
	addrOf map[string]uint64
	images map[string]string
	img    map[string]*Image
}

// CachePath is one image of a cache: its path and its address.
type CachePath struct {
	Path string
	Addr uint64
}

type mapping struct {
	addr, size uint64
	file       int
	fileoff    uint64
}

// OpenCache maps the dyld shared cache at PATH and the subcaches beside it, read only. Close unmaps them.
func OpenCache(path string) (*Cache, error) {
	c := &Cache{Path: path, img: map[string]*Image{}}
	if err := c.add(path, true); err != nil {
		c.Close()
		return nil, err
	}
	sort.SliceStable(c.maps, func(i, j int) bool {
		a, b := c.maps[i], c.maps[j]
		if a.addr != b.addr {
			return a.addr < b.addr
		}
		if a.size != b.size {
			return a.size < b.size
		}
		if a.file != b.file {
			return a.file < b.file
		}
		return a.fileoff < b.fileoff
	})
	return c, nil
}

// Close unmaps the cache's files. Bytes read from it must not be used afterwards.
func (c *Cache) Close() {
	for _, f := range c.files {
		if len(f) > 0 {
			unix.Munmap(f)
		}
	}
	c.files = nil
}

func (c *Cache) add(path string, main bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() == 0 {
		return errors.New("cannot mmap an empty file")
	}
	mm, err := unix.Mmap(int(f.Fd()), 0, int(st.Size()), unix.PROT_READ, unix.MAP_PRIVATE)
	if err != nil {
		return err
	}
	fi := len(c.files)
	c.files = append(c.files, mm)
	n := uint64(len(mm))
	h := sub(mm, 0, 0x200)
	if !bytes.HasPrefix(h, []byte("dyld_v1")) {
		return errors.New("not a dyld shared cache: " + path)
	}
	if len(h) < 0x18 {
		return errShort
	}
	moff, mcount := uint64(le.Uint32(h[0x10:])), uint64(le.Uint32(h[0x14:]))
	if moff+32*mcount > n {
		return errors.New("dyld shared cache mappings past the file: " + path)
	}
	for k := range mcount {
		e := mm[moff+32*k:]
		c.maps = append(c.maps, mapping{le.Uint64(e), le.Uint64(e[8:]), fi, le.Uint64(e[16:])})
	}
	if !main {
		return nil
	}
	c.UUID = fmt.Sprintf("%X", sub(h, 0x58, 0x68))
	if len(h) < 0x190 {
		return errShort
	}
	sco, scn := uint64(le.Uint32(h[0x188:])), uint64(le.Uint32(h[0x18c:]))
	v2 := moff > 0x1c8
	if scn > 4096 || v2 && sco+56*scn > n {
		return errors.New("dyld shared cache subcache table: " + path)
	}
	for k := range scn {
		suffix := fmt.Sprintf(".%d", k+1)
		if v2 {
			suffix, err = text(CString(mm[sco+56*k+24 : sco+56*k+56]))
			if err != nil {
				return err
			}
			if suffix == "" || strings.Contains(suffix, "/") {
				return errors.New("dyld shared cache subcache name: " + path)
			}
		}
		if _, err := os.Stat(path + suffix); err == nil {
			if err := c.add(path+suffix, false); err != nil {
				return err
			}
		}
	}
	if len(h) < 0x1c8 {
		return errShort
	}
	io, ic := uint64(le.Uint32(h[0x1c0:])), uint64(le.Uint32(h[0x1c4:]))
	if ic == 0 {
		io, ic = uint64(le.Uint32(h[0x18:])), uint64(le.Uint32(h[0x1c:]))
	}
	if io+32*ic > n {
		return errors.New("dyld shared cache image table past the file: " + path)
	}
	c.addrOf = map[string]uint64{}
	for k := range ic {
		e := mm[io+32*k:]
		a, po := le.Uint64(e), uint64(le.Uint32(e[24:]))
		end := -1
		if po < n {
			end = bytes.IndexByte(mm[po:], 0)
		}
		if end < 0 {
			return errors.New("dyld shared cache image path: " + path)
		}
		p, err := text(mm[po : po+uint64(end)])
		if err != nil {
			return err
		}
		c.Paths = append(c.Paths, CachePath{p, a})
		c.addrOf[p] = a
	}
	return nil
}

func (c *Cache) readVM(a, n uint64) []byte {
	i := sort.Search(len(c.maps), func(i int) bool { return c.maps[i].addr > a }) - 1
	if i < 0 {
		return nil
	}
	m := c.maps[i]
	if a+n < a || a+n > m.addr+m.size {
		n = 0
		if m.addr+m.size > a {
			n = m.addr + m.size - a
		}
	}
	o := m.fileoff + a - m.addr
	return sub(c.files[m.file], o, o+n)
}

// Image gives the image at PATH of the cache; nil if the cache has none, or an error if it cannot be read.
func (c *Cache) Image(path string) (*Image, error) {
	if im, ok := c.img[path]; ok {
		return im, nil
	}
	a, ok := c.addrOf[path]
	if !ok {
		c.img[path] = nil
		return nil, nil
	}
	im, err := NewImage(c.readVM, a, path, c)
	if err != nil {
		return nil, err
	}
	c.img[path] = im
	return im, nil
}

// IDs maps every image's path and install name (LC_ID_DYLIB) to its path. An image that cannot be read keeps only
// its path.
func (c *Cache) IDs() map[string]string {
	if len(c.images) != 0 {
		return c.images
	}
	c.images = map[string]string{}
	for _, p := range c.Paths {
		c.images[p.Path] = p.Path
	}
	for _, p := range c.Paths {
		if im, err := c.Image(p.Path); err == nil && im != nil && im.ID != "" {
			if _, ok := c.images[im.ID]; !ok {
				c.images[im.ID] = p.Path
			}
		}
	}
	return c.images
}

// HeadSlice is one slice named by the first bytes of a file.
type HeadSlice struct {
	CPU uint32
	Sub uint8
	Off uint64
}

// FileSlices reads the first 4096 bytes of the file at PATH and gives the slices they name; none if it cannot be
// read.
func FileSlices(path string) []HeadSlice {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	h := make([]byte, 4096)
	n, err := f.ReadAt(h, 0)
	if err != nil && err != io.EOF {
		return nil
	}
	return HeaderSlices(h[:n])
}

// HeaderSlices gives the slices the head H of a file names: only whole entries of a fat table that is cut short, and
// at most 40.
func HeaderSlices(h []byte) []HeadSlice {
	if len(h) < 8 {
		return nil
	}
	magic := be.Uint32(h)
	var out []HeadSlice
	if magic == 0xcafebabe || magic == 0xcafebabf {
		n, size := int(be.Uint32(h[4:])), 20
		if magic == 0xcafebabf {
			size = 32
		}
		for k := range min(n, 40, (len(h)-8)/size) {
			e := h[8+size*k:]
			off := uint64(be.Uint32(e[8:]))
			if magic == 0xcafebabf {
				off = be.Uint64(e[8:])
			}
			out = append(out, HeadSlice{be.Uint32(e), uint8(be.Uint32(e[4:])), off})
		}
	} else if len(h) >= 12 && le.Uint32(h) == Magic64 {
		out = append(out, HeadSlice{le.Uint32(h[4:]), uint8(le.Uint32(h[8:])), 0})
	}
	return out
}
