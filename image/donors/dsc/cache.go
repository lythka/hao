// Package dsc cuts one library out of an x86_64 dyld shared cache and makes it a file dyld loads: every segment stays at
// its cache address, rebase and bind information is rebuilt from the cache's slide info and the dependencies' exports,
// the library gets its own copy of the shared GOT slots it uses, and the cache builder's Objective-C changes are undone.
// What it cannot rebuild it refuses (*Unsupported); it never leaves a cache address behind.
//
// The bytes are those of hao's Python tool (release/host-tools/cache-dylib): hao's rows pin libraries cut with it, so the
// order of every table and each oddity of that tool is kept here, and said where it is one.
//
// debug/macho gives the structures and constants of the format and reads the finished file for the check. It does not
// read a library inside a cache: there the symbol tables and the linkedit offsets belong to the cache's files, not to
// the library, and NewFile fails or reads other libraries' bytes; its SectionHeader also leaves out reserved1 and
// reserved2, which the stub sections need; and it writes nothing. So the load commands are walked and packed here.
package dsc

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"syscall"
)

var le = binary.LittleEndian

// markerSelector is the selector dyld's cache builder puts first at the selector base of a macOS 27 cache.
var markerSelector = []byte("\xf0\x9f\xa4\xaf\x00")

const libobjc = "/usr/lib/libobjc.A.dylib"

// mapping is a range of addresses and the bytes of a cache file that hold it.
type mapping struct {
	start, end uint64
	data       []byte // what the file has of it
	slide      []byte // slide info, version 2; nil: no pointer in it is rebased
}

// listed is an entry of the cache's list of libraries.
type listed struct {
	address uint64
	path    string
}

type span struct {
	start, end uint64
	image      *Image
}

// Cache is a cache family: the main file and its subcaches, read as they are on the disk.
type Cache struct {
	Arch        string
	UUID        [16]byte
	Subcaches   []string // file names, in the main file's order
	ObjCVersion uint32   // of the cache's Objective-C optimization header

	dir          string
	files        []*os.File
	maps         [][]byte
	mappings     []mapping
	base         uint64
	selectorBase uint64
	hasSelectors bool
	list         []listed
	images       map[string]*Image
	spans        []span // every library's segments but __LINKEDIT, by address
}

// Open reads the cache family dyld_shared_cache_ARCH in DIR. The main file names each subcache by its UUID, which is
// checked: the main file's checksum pins the family.
func Open(dir, arch string) (_ *Cache, err error) {
	stem := "dyld_shared_cache_" + arch
	c := &Cache{Arch: arch, dir: dir, images: map[string]*Image{}}
	defer func() {
		if err != nil {
			c.Close()
		}
	}()
	if st, err := os.Stat(filepath.Join(dir, stem)); err != nil || !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: no %s", dir, stem)
	}
	main, err := c.open(stem)
	if err != nil {
		return nil, err
	}
	if len(main) < 0x1e0 {
		return nil, fmt.Errorf("%s: the cache header is cut short", filepath.Join(dir, stem))
	}
	copy(c.UUID[:], main[0x58:0x68])
	mappingOffset := le.Uint32(main[0x10:])
	subOffset, subCount := uint64(le.Uint32(main[0x188:])), uint64(le.Uint32(main[0x18c:]))
	entry := uint64(24) // before macOS 13 a subcache has no name of its own
	if mappingOffset > 0x1c8 {
		entry = 56
	}
	table, ok := part(main, subOffset, subCount*entry)
	if !ok {
		return nil, fmt.Errorf("%s: the table of subcaches is outside the file", filepath.Join(dir, stem))
	}
	for i := uint64(0); i < subCount; i++ {
		raw := table[i*entry : (i+1)*entry]
		suffix := fmt.Sprintf(".%02d", i+1)
		if entry == 56 {
			suffix = cstr(raw[24:56])
		}
		name := stem + suffix
		if filepath.Base(name) != name {
			return nil, fmt.Errorf("%s: the subcache name %q is not a file name", filepath.Join(dir, stem), name)
		}
		head, err := c.open(name)
		if err != nil {
			return nil, err
		}
		if len(head) < 0x68 || !bytes.Equal(head[0x58:0x68], raw[:16]) {
			return nil, fmt.Errorf("%s: UUID does not match the main cache's subcache table", filepath.Join(dir, name))
		}
		c.Subcaches = append(c.Subcaches, name)
	}
	sort.SliceStable(c.mappings, func(i, j int) bool { return c.mappings[i].start < c.mappings[j].start })

	objcOffset, objcSize := le.Uint64(main[0x1d0:]), le.Uint64(main[0x1d8:])
	c.base = le.Uint64(main[0xe0:])
	objc, err := c.read(c.base+objcOffset, objcSize)
	if err != nil {
		return nil, err
	}
	if len(objc) < 4 {
		return nil, fmt.Errorf("%s: no Objective-C optimization header", filepath.Join(dir, stem))
	}
	c.ObjCVersion = le.Uint32(objc)
	// version 2 (macOS 26): the selector base is the sixth offset. Version 4 (macOS 27) has the same first seven fields.
	if c.ObjCVersion == 2 || c.ObjCVersion == 4 {
		if len(objc) < 56 {
			return nil, fmt.Errorf("%s: the Objective-C optimization header is cut short", filepath.Join(dir, stem))
		}
		c.selectorBase, c.hasSelectors = c.base+le.Uint64(objc[48:]), true
	}
	if c.ObjCVersion == 4 {
		if b, err := c.read(c.selectorBase, 5); err != nil || !bytes.Equal(b, markerSelector) {
			return nil, fmt.Errorf("%s: ObjC header v4 selector base does not start with the dyld marker selector", filepath.Join(dir, stem))
		}
	}
	imagesOffset, imagesCount := uint64(le.Uint32(main[0x1c0:])), uint64(le.Uint32(main[0x1c4:]))
	table, ok = part(main, imagesOffset, imagesCount*32)
	if !ok {
		return nil, fmt.Errorf("%s: the list of libraries is outside the file", filepath.Join(dir, stem))
	}
	for i := uint64(0); i < imagesCount; i++ {
		at := uint64(le.Uint32(table[i*32+24:]))
		if at >= uint64(len(main)) {
			return nil, fmt.Errorf("%s: a library's name is outside the file", filepath.Join(dir, stem))
		}
		c.list = append(c.list, listed{le.Uint64(table[i*32:]), cstr(main[at:min(at+1024, uint64(len(main)))])})
	}
	if c.ObjCVersion == 1 {
		// version 1 (macOS 13): a header without the selector base. libobjc's own objc_opt_t (__TEXT,__objc_opt_ro,
		// version 16) holds it, as a signed offset from that header at byte 40.
		objc, err := c.Image(libobjc)
		if err != nil {
			return nil, err
		}
		opt := objc.section("__objc_opt_ro", "__TEXT")
		if opt == nil {
			return nil, fmt.Errorf("%s: ObjC header v1 and no __TEXT,__objc_opt_ro in libobjc", filepath.Join(dir, stem))
		}
		version, err := c.u32(opt.Addr)
		if err != nil {
			return nil, err
		}
		if version != 16 {
			return nil, fmt.Errorf("%s: libobjc objc_opt_t version %d; only 16 is supported with header v1", filepath.Join(dir, stem), version)
		}
		off, err := c.u64(opt.Addr + 40)
		if err != nil {
			return nil, err
		}
		c.selectorBase, c.hasSelectors = opt.Addr+off, true
	}
	return c, nil
}

// open maps the cache file NAME and adds its mappings. The files are several gigabytes of which a cut reads a small
// part, wherever its pointers lead: the system pages in what is touched.
func (c *Cache) open(name string) ([]byte, error) {
	path := filepath.Join(c.dir, name)
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	c.files = append(c.files, f)
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() < 0x140 || int64(int(st.Size())) != st.Size() {
		return nil, fmt.Errorf("%s: not a dyld shared cache", path)
	}
	data, err := syscall.Mmap(int(f.Fd()), 0, int(st.Size()), syscall.PROT_READ, syscall.MAP_PRIVATE)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	c.maps = append(c.maps, data)
	if !bytes.HasPrefix(data, []byte("dyld_v1")) {
		return nil, fmt.Errorf("%s: not a dyld shared cache", path)
	}
	offset, count := uint64(le.Uint32(data[0x138:])), uint64(le.Uint32(data[0x13c:]))
	table, ok := part(data, offset, count*56)
	if !ok {
		return nil, fmt.Errorf("%s: the table of mappings is outside the file", path)
	}
	for i := uint64(0); i < count; i++ {
		e := table[i*56:]
		address, size, fileOffset := le.Uint64(e), le.Uint64(e[8:]), le.Uint64(e[16:])
		slideOffset, slideSize := le.Uint64(e[24:]), le.Uint64(e[32:])
		m := mapping{start: address, end: address + size}
		if m.end < m.start {
			return nil, fmt.Errorf("%s: a mapping wraps around", path)
		}
		if slideSize != 0 {
			info, ok := part(data, slideOffset, slideSize)
			if !ok || len(info) < 40 {
				return nil, fmt.Errorf("%s: slide info is outside the file", path)
			}
			if v := le.Uint32(info); v != 2 {
				return nil, fmt.Errorf("%s: slide info v%d; only v2 (x86_64) is supported", path, v)
			}
			m.slide = info
		}
		if fileOffset < uint64(len(data)) {
			m.data = data[fileOffset:min(fileOffset+size, uint64(len(data)))]
		}
		c.mappings = append(c.mappings, m)
	}
	return data, nil
}

// Close lets the files go. Bytes a cut returned are its own and stay.
func (c *Cache) Close() error {
	var errs []error
	for _, m := range c.maps {
		errs = append(errs, syscall.Munmap(m))
	}
	for _, f := range c.files {
		errs = append(errs, f.Close())
	}
	c.maps, c.files, c.mappings, c.images, c.spans = nil, nil, nil, nil, nil
	return errors.Join(errs...)
}

// Paths are the libraries in the cache, in its order.
func (c *Cache) Paths() []string {
	out := make([]string, len(c.list))
	for i, l := range c.list {
		out[i] = l.path
	}
	return out
}

// uuid is the cache's UUID as the reports write it.
func (c *Cache) uuid() string { return hex.EncodeToString(c.UUID[:]) }

func part(b []byte, off, n uint64) ([]byte, bool) {
	if off > uint64(len(b)) || n > uint64(len(b))-off {
		return nil, false
	}
	return b[off : off+n], true
}

// cstr is the text of B up to its first NUL.
func cstr(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}

func (c *Cache) locate(address uint64) *mapping {
	i := sort.Search(len(c.mappings), func(i int) bool { return c.mappings[i].start > address }) - 1
	if i >= 0 && address < c.mappings[i].end {
		return &c.mappings[i]
	}
	return nil
}

// read is SIZE bytes at ADDRESS, inside one mapping. The bytes are the file's: not to be changed.
func (c *Cache) read(address, size uint64) ([]byte, error) {
	m := c.locate(address)
	if m == nil || size > m.end-address {
		return nil, fmt.Errorf("%#x+%#x is not mapped", address, size)
	}
	b, ok := part(m.data, address-m.start, size)
	if !ok {
		return nil, fmt.Errorf("%#x+%#x is not in the cache's file", address, size)
	}
	return b, nil
}

func (c *Cache) u32(address uint64) (uint32, error) {
	b, err := c.read(address, 4)
	if err != nil {
		return 0, err
	}
	return le.Uint32(b), nil
}

func (c *Cache) u64(address uint64) (uint64, error) {
	b, err := c.read(address, 8)
	if err != nil {
		return 0, err
	}
	return le.Uint64(b), nil
}

// cstring is the NUL-terminated string at ADDRESS, at most 64 KiB long.
func (c *Cache) cstring(address uint64) (string, error) {
	m := c.locate(address)
	if m == nil {
		return "", fmt.Errorf("%#x is not mapped", address)
	}
	data, err := c.read(address, min(1<<16, m.end-address))
	if err != nil {
		return "", err
	}
	end := bytes.IndexByte(data, 0)
	if end < 0 {
		return "", fmt.Errorf("%#x: no NUL-terminated string", address)
	}
	return string(data[:end]), nil
}

// slideInfo is the head of a mapping's slide info, version 2.
type slideInfo struct {
	pageSize, startsOff, startsCount, extrasOff uint64
	mask, add                                   uint64
}

func (m *mapping) info() slideInfo {
	s := m.slide
	return slideInfo{uint64(le.Uint32(s[4:])), uint64(le.Uint32(s[8:])), uint64(le.Uint32(s[12:])), uint64(le.Uint32(s[16:])),
		le.Uint64(s[24:]), le.Uint64(s[32:])}
}

// pointer is where the pointer stored at ADDRESS points, without the bits the cache keeps in it for its own use.
func (c *Cache) pointer(address uint64) (uint64, error) {
	raw, err := c.u64(address)
	if err != nil {
		return 0, err
	}
	m := c.locate(address)
	if m.slide == nil {
		return raw, nil
	}
	s := m.info()
	if v := raw &^ s.mask; v != 0 {
		return v + s.add, nil
	}
	return 0, nil
}

// rebase is a pointer the cache's slide info names, and where it points.
type rebase struct{ at, target uint64 }

const (
	pageNoRebase = 0x4000
	pageExtra    = 0x8000
	pageEnd      = 0x8000
)

// rebases are the pointers slide info rebases in [START, END), by address. Only the mapping START is in is read.
func (c *Cache) rebases(start, end uint64) ([]rebase, error) {
	m := c.locate(start)
	if m == nil || m.slide == nil || end <= start {
		return nil, nil
	}
	s := m.info()
	if s.mask == 0 || s.pageSize == 0 {
		return nil, errors.New("slide info without a pointer mask or a page size")
	}
	shift := 0
	for s.mask>>shift&1 == 0 {
		shift++
	}
	shift -= 2 // the distance to the next pointer counts 4-byte units
	if shift < 0 {
		return nil, errors.New("slide info with a pointer mask hao does not know")
	}
	u16 := func(off uint64) (uint16, error) {
		b, ok := part(m.slide, off, 2)
		if !ok {
			return 0, errors.New("slide info is cut short")
		}
		return le.Uint16(b), nil
	}
	var found []rebase
	first, last := (start-m.start)/s.pageSize, (min(end, m.end)-1-m.start)/s.pageSize
	for page := first; page < min(last+1, s.startsCount); page++ {
		entry, err := u16(s.startsOff + page*2)
		if err != nil {
			return nil, err
		}
		if entry == pageNoRebase {
			continue
		}
		var chains []uint64
		if entry&pageExtra != 0 {
			for index := uint64(entry & 0x3fff); ; index++ {
				extra, err := u16(s.extrasOff + index*2)
				if err != nil {
					return nil, err
				}
				chains = append(chains, uint64(extra&0x3fff)*4)
				if extra&pageEnd != 0 {
					break
				}
			}
		} else {
			chains = append(chains, uint64(entry)*4)
		}
		address := m.start + page*s.pageSize
		data, ok := part(m.data, page*s.pageSize, s.pageSize)
		if !ok {
			return nil, fmt.Errorf("the page at %#x is not in the cache's file", address)
		}
		for _, offset := range chains {
			for delta := uint64(1); delta != 0; offset += delta {
				if offset+8 > uint64(len(data)) {
					return nil, fmt.Errorf("a pointer chain leaves the page at %#x", address)
				}
				raw := le.Uint64(data[offset:])
				delta = (raw & s.mask) >> shift
				if where := address + offset; start <= where && where < end {
					target := raw &^ s.mask
					if target != 0 {
						target += s.add
					}
					found = append(found, rebase{where, target})
				}
			}
		}
	}
	// a pointer two chains name is kept once, with what the later chain says
	sort.SliceStable(found, func(i, j int) bool { return found[i].at < found[j].at })
	out := found[:0]
	for i, r := range found {
		if i+1 < len(found) && found[i+1].at == r.at {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

// Image is the library PATH of the cache.
func (c *Cache) Image(path string) (*Image, error) {
	if im, ok := c.images[path]; ok {
		return im, nil
	}
	for _, l := range c.list {
		if l.path == path {
			im, err := newImage(c, l.address, path)
			if err != nil {
				return nil, err
			}
			c.images[path] = im
			return im, nil
		}
	}
	return nil, &notInCache{path}
}

type notInCache struct{ path string }

func (e *notInCache) Error() string { return e.path + ": not in the cache" }

// imageAt is the library with a segment other than __LINKEDIT that holds ADDRESS, or nil.
func (c *Cache) imageAt(address uint64) (*Image, error) {
	if c.spans == nil {
		for _, l := range c.list {
			im, err := c.Image(l.path)
			if err != nil {
				return nil, err
			}
			for _, s := range im.segments {
				if s.name() != "__LINKEDIT" {
					c.spans = append(c.spans, span{s.Addr, s.end(), im})
				}
			}
		}
		sort.SliceStable(c.spans, func(i, j int) bool {
			a, b := c.spans[i], c.spans[j]
			if a.start != b.start {
				return a.start < b.start
			}
			if a.end != b.end {
				return a.end < b.end
			}
			return a.image.Path < b.image.Path
		})
	}
	i := sort.Search(len(c.spans), func(i int) bool { return c.spans[i].start > address }) - 1
	if i >= 0 && address < c.spans[i].end {
		return c.spans[i].image, nil
	}
	return nil, nil
}
