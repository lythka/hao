package identity

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// The code identity carrier: the Go form of patches/golden-gate-userspace/src/codeid_carrier.py.
//
// hao-runtime's libhao_codeid.a decides, after Security's own validity check, whether a requirement failure of a listed
// code is answered by the Apple-signed reference the lists in /usr/lib/hao name. This links that archive and the hooks
// of carrier.o into unused, zero-filled space of the x86_64 shared cache file that holds Security, and points the two
// validity bodies at the hooks. Calls and data references resolve to Security's own symbols, to Security's stubs and
// otherwise to the defining library's export in the same subcache. Nothing that would need a rebase is accepted. Every
// site is checked by shape; a cache that does not match stops the build. The caller applies the edits and re-signs.
//
// The objects are the two files of the pinned row, checked against the hashes its build.json records; the hooked
// functions and the forwarders are the constants below.

const securityImage = "/System/Library/Frameworks/Security.framework/Versions/A/Security"

// body, its hook, and the name the hook calls for the original
var carrierHooks = [][3]string{
	{"_SecCodeCheckValidityWithErrors", "_hao_carrier_SecCodeCheckValidityWithErrors", "_hao_carrier_original_SecCodeCheckValidityWithErrors"},
	{"_SecStaticCodeCheckValidityWithErrors", "_hao_carrier_SecStaticCodeCheckValidityWithErrors", "_hao_carrier_original_SecStaticCodeCheckValidityWithErrors"},
}

// forwarder and the body it must fall into: push rbp; mov rbp, rsp; xor ecx, ecx; pop rbp; jmp body
var carrierForwarders = [][2]string{{"_SecCodeCheckValidity", "_SecCodeCheckValidityWithErrors"}, {"_SecStaticCodeCheckValidity", "_SecStaticCodeCheckValidityWithErrors"}}

var (
	forwarderShape = []byte{0x55, 0x48, 0x89, 0xe5, 0x31, 0xc9, 0x5d, 0xe9}
	// leads the text blob, so a cache that already has it is recognisable
	carrierMark = []byte("hao-codeid-carrier\x00")
	// position-independent prologue instructions a hooked body may start with
	prologueShapes = func() [][]byte {
		out := [][]byte{{0x55}, {0x48, 0x89, 0xe5}}
		for r := byte(0x50); r < 0x58; r++ {
			out = append(out, []byte{0x41, r})
		}
		return append(out, []byte{0x53}, []byte{0x56}, []byte{0x57})
	}()
)

// Unsupported says the cache or the objects are not what the carrier can be placed in safely. Nothing is planned.
type Unsupported string

func (e Unsupported) Error() string {
	return "MISSING/unsupported: code identity carrier: " + string(e)
}

func unsupported(format string, a ...any) { panic(Unsupported(fmt.Sprintf(format, a...))) }

type cacheMapping struct {
	address, size, fileOffset uint64
	initProt                  uint32
}

type cacheSlide struct{ address, size, fileOffset, slideOffset, slideSize uint64 }

type cacheFile struct {
	name     string
	file     *os.File
	head     []byte
	mappings []cacheMapping
	slides   []cacheSlide
}

type cacheImage struct {
	address uint64
	name    string
}

// carrierCache is the x86_64 cache family in a folder: mappings of every file, reads by address, images of the main file.
type carrierCache struct {
	files  []*cacheFile
	images []cacheImage
}

func readAt(f *os.File, offset uint64, size int) []byte {
	b := make([]byte, size)
	n, err := f.ReadAt(b, int64(offset))
	if err != nil && err != io.EOF {
		unsupported("the cache cannot be read: %v", err)
	}
	return b[:n]
}

func (c *carrierCache) close() {
	for _, f := range c.files {
		f.file.Close()
	}
}

func openCarrierCache(dir *os.Root) *carrierCache {
	c := &carrierCache{}
	d, err := dir.Open(".")
	if err != nil {
		unsupported("no dyld_shared_cache_x86_64")
	}
	entries, _ := d.ReadDir(-1)
	d.Close()
	var names []string
	for _, e := range entries {
		ext := path.Ext(e.Name())
		if strings.HasPrefix(e.Name(), "dyld_shared_cache_x86_64") && e.Type()&os.ModeSymlink == 0 && ext != ".map" && ext != ".atlas" && ext != ".symbols" {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	for _, name := range names {
		f, err := dir.Open(name)
		if err != nil {
			unsupported("the cache cannot be read: %v", err)
		}
		file := &cacheFile{name: name, file: f, head: readAt(f, 0, 0x400)}
		c.files = append(c.files, file)
		if !bytes.HasPrefix(file.head, []byte("dyld_v1  x86_64")) {
			unsupported("unexpected cache file %s", name)
		}
		offset, count := le.Uint32(file.head[16:]), le.Uint32(file.head[20:])
		table := readAt(f, uint64(offset), int(count)*32)
		for k := range int(count) {
			m := table[32*k : 32*k+32]
			file.mappings = append(file.mappings, cacheMapping{le.Uint64(m), le.Uint64(m[8:]), le.Uint64(m[16:]), le.Uint32(m[28:])})
		}
		offset, count = le.Uint32(file.head[0x138:]), le.Uint32(file.head[0x13c:])
		table = readAt(f, uint64(offset), int(count)*56)
		for k := range int(count) {
			s := table[56*k : 56*k+56]
			file.slides = append(file.slides, cacheSlide{le.Uint64(s), le.Uint64(s[8:]), le.Uint64(s[16:]), le.Uint64(s[24:]), le.Uint64(s[32:])})
		}
	}
	if len(c.files) == 0 || c.files[0].name != "dyld_shared_cache_x86_64" {
		unsupported("no dyld_shared_cache_x86_64")
	}
	main := c.files[0].file
	at := readAt(main, 448, 8) // dyld_cache_header.imagesOffset/imagesCount
	offset, count := le.Uint32(at), int(le.Uint32(at[4:]))
	table := readAt(main, uint64(offset), count*32)
	for row := range count {
		name := readAt(main, uint64(le.Uint32(table[row*32+24:])), 1024)
		if i := bytes.IndexByte(name, 0); i >= 0 {
			name = name[:i]
		}
		c.images = append(c.images, cacheImage{le.Uint64(table[row*32:]), string(name)})
	}
	return c
}

func (c *carrierCache) locate(address, size uint64) (*cacheFile, uint64) {
	var file *cacheFile
	var offset uint64
	n := 0
	for _, f := range c.files {
		for _, m := range f.mappings {
			if m.address <= address && address+size <= m.address+m.size {
				file, offset = f, m.fileOffset+address-m.address
				n++
			}
		}
	}
	if n != 1 {
		unsupported("unmapped address %#x", address)
	}
	return file, offset
}

func (c *carrierCache) read(address, size uint64) []byte {
	f, offset := c.locate(address, size)
	data := readAt(f.file, offset, int(size))
	if uint64(len(data)) != size {
		unsupported("truncated cache")
	}
	return data
}

func (c *carrierCache) mappingOf(address uint64) (*cacheFile, cacheMapping) {
	for _, f := range c.files {
		for _, m := range f.mappings {
			if m.address <= address && address < m.address+m.size {
				return f, m
			}
		}
	}
	unsupported("unmapped address %#x", address)
	return nil, cacheMapping{}
}

type imageSection struct {
	segment, section string
	address, size    uint64
	flags, reserved1 uint32
}

type carrierImage struct {
	cache    *carrierCache
	base     uint64
	segments map[string][4]uint64 // vmaddr, vmsize, fileoff, filesize
	names    []string
	sections []imageSection // in load-command order, a name twice keeps its first place and its last values
	symtab   []uint32
	dysymtab []uint32
	trie     []uint32
}

func (c *carrierCache) image(name string) *carrierImage {
	var found []uint64
	for _, im := range c.images {
		if im.name == name {
			found = append(found, im.address)
		}
	}
	if len(found) != 1 {
		unsupported("expected one cached image %s", name)
	}
	return c.imageAt(found[0], name)
}

func words(b []byte, n int) []uint32 {
	out := make([]uint32, n)
	for i := range out {
		out[i] = le.Uint32(b[4*i:])
	}
	return out
}

func (c *carrierCache) imageAt(base uint64, name string) *carrierImage {
	im := &carrierImage{cache: c, base: base, segments: map[string][4]uint64{}}
	header := c.read(base, 32)
	if le.Uint32(header) != 0xfeedfacf || le.Uint32(header[4:]) != 0x01000007 {
		unsupported("%s: not an x86_64 Mach-O", name)
	}
	count := le.Uint32(header[16:])
	cmds := c.read(base+32, uint64(le.Uint32(header[20:])))
	at := 0
	for range count {
		command, length := le.Uint32(cmds[at:]), int(le.Uint32(cmds[at+4:]))
		switch command {
		case 0x19:
			segment := trimmed(cmds[at+8 : at+24])
			if _, ok := im.segments[segment]; !ok {
				im.names = append(im.names, segment)
			}
			im.segments[segment] = [4]uint64{le.Uint64(cmds[at+24:]), le.Uint64(cmds[at+32:]), le.Uint64(cmds[at+40:]), le.Uint64(cmds[at+48:])}
			for i := range int(le.Uint32(cmds[at+64:])) {
				row := cmds[at+72+i*80:]
				s := imageSection{segment, trimmed(row[:16]), le.Uint64(row[32:]), le.Uint64(row[40:]), le.Uint32(row[64:]), le.Uint32(row[68:])}
				if k := slices.IndexFunc(im.sections, func(o imageSection) bool { return o.segment == s.segment && o.section == s.section }); k >= 0 {
					im.sections[k] = s
				} else {
					im.sections = append(im.sections, s)
				}
			}
		case 0x2:
			im.symtab = words(cmds[at+8:], 4)
		case 0xb:
			im.dysymtab = words(cmds[at+8:], 18)
		case 0x80000033:
			im.trie = words(cmds[at+8:], 2)
		}
		at += length
	}
	return im
}

func (im *carrierImage) segment(name string) [4]uint64 {
	s, ok := im.segments[name]
	if !ok {
		unsupported("an image has no %s", name)
	}
	return s
}

func (im *carrierImage) linkedit(offset, size uint64) []byte {
	s := im.segment("__LINKEDIT")
	return im.cache.read(s[0]+offset-s[2], size)
}

func (im *carrierImage) strings() (table, strs []byte) {
	if im.symtab == nil {
		unsupported("an image has no symbol table")
	}
	return im.linkedit(uint64(im.symtab[0]), uint64(im.symtab[1])*16), im.linkedit(uint64(im.symtab[2]), uint64(im.symtab[3]))
}

func cstring(b []byte, at uint32) string {
	end := bytes.IndexByte(b[at:], 0)
	if end < 0 {
		unsupported("a name does not end")
	}
	return string(b[at:][:end])
}

// defined gives the external symbols the image defines in a section, by name.
func (im *carrierImage) defined() map[string]uint64 {
	table, strs := im.strings()
	out := map[string]uint64{}
	for i := 0; i+16 <= len(table); i += 16 {
		kind, sect := table[i+4], table[i+5]
		if kind&0xe0 == 0 && kind&0x0e == 0x0e && kind&1 != 0 && sect != 0 {
			out[cstring(strs, le.Uint32(table[i:]))] = le.Uint64(table[i+8:])
		}
	}
	return out
}

// stubs gives the image's live symbol stubs named by the indirect symbol table, by name. A cached image's own __got is
// left empty by the cache builder (its stubs jump through the subcache's shared GOT instead), so only stubs are used:
// each must be jmp *slot(%rip) with a bound slot.
func (im *carrierImage) stubs() map[string]uint64 {
	table, strs := im.strings()
	if im.dysymtab == nil {
		unsupported("an image has no indirect symbols")
	}
	indirect := im.linkedit(uint64(im.dysymtab[12]), uint64(im.dysymtab[13])*4)
	out := map[string]uint64{}
	for _, s := range im.sections {
		if s.flags&0xff != 8 { // S_SYMBOL_STUBS
			continue
		}
		code := im.cache.read(s.address, s.size)
		for k := range s.size / 6 {
			index := uint64(le.Uint32(indirect[(uint64(s.reserved1)+k)*4:]))
			if index&0xc0000000 != 0 || index*16 >= uint64(len(table)) || code[6*k] != 0xff || code[6*k+1] != 0x25 {
				continue
			}
			slot := uint64(int64(s.address+6*k+6) + int64(int32(le.Uint32(code[6*k+2:]))))
			if bytes.Equal(im.cache.read(slot, 8), make([]byte, 8)) {
				continue
			}
			name := cstring(strs, le.Uint32(table[index*16:]))
			if _, ok := out[name]; !ok {
				out[name] = s.address + 6*k
			}
		}
	}
	return out
}

func uleb(data []byte, at int) (uint64, int) {
	var value uint64
	for shift := uint(0); ; shift += 7 {
		b := data[at]
		at++
		if shift < 64 {
			value |= uint64(b&0x7f) << shift
		}
		if b < 0x80 {
			return value, at
		}
	}
}

// export gives the address of a regular export of the image; ok is false if it has none (re-exports, resolvers: none).
func (im *carrierImage) export(name string) (uint64, bool) {
	if im.trie == nil || im.trie[0] == 0 && im.trie[1] == 0 {
		return 0, false
	}
	data := im.linkedit(uint64(im.trie[0]), uint64(im.trie[1]))
	target, node := []byte(name), 0
	for {
		size, at := uleb(data, node)
		if len(target) == 0 {
			if size == 0 {
				return 0, false
			}
			flags, at := uleb(data, at)
			if flags&^0x4 != 0 || flags&0x3 != 0 { // only regular exports (0 or 4)
				return 0, false
			}
			offset, _ := uleb(data, at)
			return im.base + offset, true
		}
		at += int(size)
		children := int(data[at])
		at++
		next := -1
		for range children {
			end := at + bytes.IndexByte(data[at:], 0)
			if end < at {
				unsupported("an export trie edge does not end")
			}
			edge := data[at:end]
			child, after := uleb(data, end+1)
			at = after
			if bytes.HasPrefix(target, edge) {
				target, next = target[len(edge):], int(child)
				break
			}
		}
		if next < 0 {
			return 0, false
		}
		node = next
	}
}

type member struct {
	name string
	body []byte
}

// readArchive lists the members of a BSD ar archive, without its symbol table.
func readArchive(data []byte) []member {
	if !bytes.HasPrefix(data, []byte("!<arch>\n")) {
		unsupported("not an ar archive")
	}
	var out []member
	for at := 8; at+60 <= len(data); {
		name := strings.TrimSpace(string(data[at : at+16]))
		size, err := strconv.Atoi(strings.TrimSpace(string(data[at+48 : at+58])))
		if err != nil || size < 0 {
			unsupported("not an ar archive")
		}
		body := sub(data, uint64(at+60), uint64(at+60+size))
		if rest, ok := strings.CutPrefix(name, "#1/"); ok {
			length, err := strconv.Atoi(rest)
			if err != nil || length < 0 || length > len(body) {
				unsupported("not an ar archive")
			}
			long := body[:length]
			if i := bytes.IndexByte(long, 0); i >= 0 {
				long = long[:i]
			}
			name, body = string(long), body[length:]
		}
		if !strings.HasPrefix(name, "__.SYMDEF") {
			out = append(out, member{name, body})
		}
		at += 60 + size + size&1
	}
	return out
}

type objectSection struct {
	segment, section    string
	address, size       uint64
	align               uint64
	flags               uint32
	relocs              [][2]uint32 // address (signed), info
	data                []byte
	placed              bool
	at                  int64
	skipped, dwarf, own bool
}

type objectSymbol struct {
	name  string
	kind  byte
	sect  byte
	value uint64
}

// object is an x86_64 MH_OBJECT: sections, symbols, relocations.
type object struct {
	name     string
	sections []*objectSection
	symbols  []objectSymbol
}

func readObject(name string, data []byte) *object {
	if len(data) < 32 || le.Uint32(data) != 0xfeedfacf || le.Uint32(data[4:]) != 0x01000007 || le.Uint32(data[12:]) != 1 {
		unsupported("%s: not an x86_64 object", name)
	}
	o := &object{name: name}
	at := 32
	for range le.Uint32(data[16:]) {
		command, length := le.Uint32(data[at:]), int(le.Uint32(data[at+4:]))
		switch command {
		case 0x19:
			for i := range int(le.Uint32(data[at+64:])) {
				row := data[at+72+i*80:]
				s := &objectSection{section: trimmed(row[:16]), segment: trimmed(row[16:32]), address: le.Uint64(row[32:]), size: le.Uint64(row[40:]), flags: le.Uint32(row[64:])}
				offset, align, reloff, nreloc := uint64(le.Uint32(row[48:])), le.Uint32(row[52:]), int(le.Uint32(row[56:])), int(le.Uint32(row[60:]))
				if align > 30 || s.size > 1<<30 {
					unsupported("%s: section %s", name, s.section)
				}
				s.align = 1 << align
				for k := range nreloc {
					s.relocs = append(s.relocs, [2]uint32{le.Uint32(data[reloff+8*k:]), le.Uint32(data[reloff+8*k+4:])})
				}
				if kind := s.flags & 0xff; kind == 1 || kind == 0xc {
					s.data = make([]byte, s.size)
				} else {
					s.data = sub(data, offset, offset+s.size)
				}
				o.sections = append(o.sections, s)
			}
		case 0x2:
			symoff, nsyms, stroff := int(le.Uint32(data[at+8:])), int(le.Uint32(data[at+12:])), le.Uint32(data[at+16:])
			for k := range nsyms {
				row := data[symoff+16*k:]
				strx, kind, sect, value := le.Uint32(row), row[4], row[5], le.Uint64(row[8:])
				if kind&0xef == 0x01 && value != 0 { // undefined, external, with a size: a common symbol
					unsupported("%s: common symbol (build with -fno-common)", name)
				}
				o.symbols = append(o.symbols, objectSymbol{cstring(data, stroff+strx), kind, sect, value})
			}
		}
		at += length
	}
	return o
}

func (o *object) sectionAt(address uint64) int {
	for index, s := range o.sections {
		if s.address <= address && address < s.address+max(s.size, 1) {
			return index
		}
	}
	unsupported("%s: no section holds %#x", o.name, address)
	return 0
}

func alignUp(value, alignment uint64) uint64 { return (value + alignment - 1) / alignment * alignment }

// region gives the free tail of the subcache mapping that holds the image's __TEXT (text) or __DATA: after the last
// image segment, zero-filled, no rebase in it, and named by no field of the file's header.
func (c *carrierCache) region(im *carrierImage, text bool) (start, end uint64) {
	kind, anchor, want := "data", "__DATA", uint32(3)
	if text {
		kind, anchor, want = "text", "__TEXT", 5
	}
	record, mapping := c.mappingOf(im.segment(anchor)[0])
	if mapping.initProt != want {
		unsupported("%s mapping protection %d", kind, mapping.initProt)
	}
	lo, hi := mapping.address, mapping.address+mapping.size
	last := lo
	for _, each := range c.images {
		other := c.imageAt(each.address, "")
		for name, s := range other.segments {
			if name != "__LINKEDIT" && s[0] < hi && s[0]+s[1] > lo {
				last = max(last, s[0]+s[1])
			}
		}
	}
	if hi < last || hi-last < 0x400 {
		unsupported("no free %s tail (%#x bytes)", kind, int64(hi)-int64(last))
	}
	if !bytes.Equal(c.read(last, hi-last), make([]byte, hi-last)) {
		unsupported("%s tail at %#x is not zero-filled", kind, last)
	}
	fileLo, fileHi := mapping.fileOffset+last-lo, mapping.fileOffset+mapping.size
	head := record.head[:min(int(le.Uint32(record.head[16:])), len(record.head))]
	for k := 16; k < len(head)-7; k += 8 {
		value := le.Uint64(head[k:])
		if last <= value && value < hi || value != 0 && fileLo <= value && value < fileHi {
			unsupported("%s tail is named by the cache header (+%#x)", kind, k)
		}
	}
	if !text {
		c.noRebase(record, mapping, last, hi)
	}
	return alignUp(last+0x10, 0x40), hi
}

func (c *carrierCache) noRebase(record *cacheFile, mapping cacheMapping, lo, hi uint64) {
	for _, s := range record.slides {
		if s.address != mapping.address {
			continue
		}
		if s.slideSize == 0 {
			return
		}
		info := readAt(record.file, s.slideOffset, int(s.slideSize))
		version, pageSize, startsOffset, startsCount := le.Uint32(info), uint64(le.Uint32(info[4:])), uint64(le.Uint32(info[8:])), uint64(le.Uint32(info[12:]))
		if version != 2 {
			unsupported("slide info v%d", version)
		}
		mask := le.Uint64(info[24:])
		if mask == 0 || pageSize == 0 {
			unsupported("slide info without a delta mask or page size")
		}
		shift := 0
		for mask>>shift&1 == 0 {
			shift++
		}
		shift -= 2
		if shift < 0 {
			unsupported("slide info delta mask %#x", mask)
		}
		for page := (lo - s.address) / pageSize; page < min(startsCount, (hi-s.address+pageSize-1)/pageSize); page++ {
			start := le.Uint16(info[startsOffset+2*page:])
			if start == 0x4000 {
				continue
			}
			if start&0x8000 != 0 {
				unsupported("slide info page extras in the data tail")
			}
			for offset := uint64(start) * 4; ; {
				where := s.address + page*pageSize + offset
				if lo <= where && where < hi {
					unsupported("rebase at %#x in the data tail", where)
				}
				delta := le.Uint64(c.read(where, 8)) & mask >> shift
				if delta == 0 {
					break
				}
				offset += delta
			}
		}
		return
	}
	unsupported("no slide info for the data mapping")
}

// prologue gives the length of whole position-independent prologue instructions covering at least 5 bytes.
func prologue(code []byte) int {
	at := 0
	for at < 5 {
		found := false
		for _, shape := range prologueShapes {
			if bytes.HasPrefix(code[min(at, len(code)):], shape) {
				at += len(shape)
				found = true
				break
			}
		}
		if !found {
			unsupported("hooked body prologue %s", hex.EncodeToString(code[:min(8, len(code))]))
		}
	}
	return at
}

// noBranchInto refuses a rel32 call or jump in the image's __text that lands inside the bytes the entry jump replaces.
func (c *carrierCache) noBranchInto(im *carrierImage, start, size uint64) {
	k := slices.IndexFunc(im.sections, func(s imageSection) bool { return s.segment == "__TEXT" && s.section == "__text" })
	if k < 0 {
		unsupported("Security has no __text")
	}
	address := im.sections[k].address
	code := c.read(address, im.sections[k].size)
	for i := 0; i < len(code); {
		end := 0
		switch {
		case code[i] == 0xe8 || code[i] == 0xe9:
			end = i + 1
		case code[i] == 0x0f && i+1 < len(code) && code[i+1] >= 0x80 && code[i+1] <= 0x8f:
			end = i + 2
		default:
			i++
			continue
		}
		if end+4 <= len(code) {
			target := uint64(int64(address) + int64(end) + 4 + int64(int32(le.Uint32(code[end:]))))
			if start < target && target < start+size {
				unsupported("a branch at %#x lands inside the hooked prologue", address+uint64(i))
			}
		}
		i = end
	}
}

type carrierEntry struct {
	address       uint64
	before, after []byte
	reason        string
}

type hookRecord struct{ body, hook uint64 }

type linked struct {
	textAt, dataAt uint64
	text, data     []byte
	entries        []carrierEntry
	hooks          []hookRecord // in the order of carrierHooks
	stubs          int
}

// link lays out and relocates the objects for the cache, the text at TEXT (start, end) and the data in the free tail.
func (c *carrierCache) link(objects []*object, text [2]uint64) *linked {
	security := c.image(securityImage)
	defined, stubs := security.defined(), security.stubs()
	var data [2]uint64
	data[0], data[1] = c.region(security, false)
	var libraries []*carrierImage
	home, _ := c.mappingOf(security.base)
	for _, im := range c.images {
		if strings.HasPrefix(im.name, "/usr/lib/system/") || im.name == "/System/Library/Frameworks/CoreFoundation.framework/Versions/A/CoreFoundation" || im.name == "/usr/lib/libSystem.B.dylib" {
			if f, _ := c.mappingOf(im.address); f == home {
				libraries = append(libraries, c.image(im.name))
			}
		}
	}

	// layout: text blob = mark, object text and constants, trampolines; data blob = writable sections
	type global struct {
		object, section int
		value           uint64
	}
	globals := map[string]global{}
	blobText, blobData := bytes.Clone(carrierMark), []byte{}
	textAt, dataAt := text[0]+uint64(len(carrierMark)), data[0]
	pad := func(blob []byte, n uint64, fill byte) []byte {
		if n > 1<<30 {
			unsupported("a section's alignment leaves the cache")
		}
		return append(blob, bytes.Repeat([]byte{fill}, int(n))...)
	}
	for objIndex, obj := range objects {
		for _, s := range obj.sections {
			s.skipped = s.segment == "__LD" && s.section == "__compact_unwind" || s.segment == "__TEXT" && s.section == "__eh_frame"
			s.dwarf = strings.HasPrefix(s.segment, "__DWARF")
			if s.skipped || s.dwarf {
				continue
			}
			writable := s.segment == "__DATA"
			if !writable && s.segment != "__TEXT" {
				unsupported("%s: section ('%s', '%s')", obj.name, s.segment, s.section)
			}
			if writable {
				address := alignUp(dataAt, s.align)
				blobData = append(pad(blobData, address-dataAt, 0), s.data...)
				dataAt, s.at = address+s.size, int64(address)
			} else {
				address := alignUp(textAt, s.align)
				blobText = append(pad(blobText, address-textAt, 0xcc), s.data...)
				textAt, s.at = address+s.size, int64(address)
			}
			s.placed = true
		}
		for _, symbol := range obj.symbols {
			if symbol.kind&0xe0 != 0 || symbol.kind&0x0e != 0x0e {
				continue
			}
			index := int(symbol.sect) - 1
			if index < 0 || index >= len(obj.sections) || !obj.sections[index].placed {
				continue
			}
			if symbol.kind&1 != 0 {
				if _, twice := globals[symbol.name]; twice {
					unsupported("duplicate symbol %s", symbol.name)
				}
				globals[symbol.name] = global{objIndex, index, symbol.value}
			}
		}
	}
	addressOf := func(obj *object, original uint64) int64 {
		s := obj.sections[obj.sectionAt(original)]
		if !s.placed {
			unsupported("%s: reference into a dropped section at %#x", obj.name, original)
		}
		return s.at + int64(original) - int64(s.address)
	}
	globalAt := func(g global) int64 {
		s := objects[g.object].sections[g.section]
		return s.at + int64(g.value) - int64(s.address)
	}

	// hooks: trampolines (relocated prologue, jump back) and entry jumps
	trampolines := map[string]int64{}
	out := &linked{textAt: text[0], dataAt: data[0]}
	var prologues [][]byte
	for _, h := range carrierHooks {
		start, ok := defined[h[0]]
		if !ok {
			unsupported("Security does not define %s", h[0])
		}
		code := c.read(start, 16)
		size := prologue(code)
		c.noBranchInto(security, start, uint64(size))
		address := alignUp(textAt, 16)
		blobText = pad(blobText, address-textAt, 0xcc)
		blobText = append(append(blobText, code[:size]...), 0xe9)
		blobText = le.AppendUint32(blobText, uint32(int32(int64(start)+int64(size)-(int64(address)+int64(size)+5))))
		textAt = address + uint64(size) + 5
		trampolines[h[2]] = int64(address)
		out.hooks = append(out.hooks, hookRecord{body: start})
		prologues = append(prologues, code[:size])
	}
	for _, f := range carrierForwarders {
		start, ok := defined[f[0]]
		var code []byte
		if ok && start != 0 {
			code = c.read(start, 12)
		}
		body, hasBody := defined[f[1]]
		if !hasBody {
			unsupported("Security does not define %s", f[1])
		}
		if !bytes.HasPrefix(code, forwarderShape) || uint64(int64(start)+12+int64(int32(le.Uint32(code[8:])))) != body {
			unsupported("%s is not the forwarder into %s", f[0], f[1])
		}
	}

	used := map[string]bool{}
	// external gives the address a reference to NAME resolves to: a trampoline, Security's own symbol, Security's stub
	// for an imported function (it follows dyld's binding and root patching as Security's calls do), else the regular
	// export of a system library in the same subcache.
	external := func(name string, function bool) int64 {
		if at, ok := trampolines[name]; ok {
			return at
		}
		if at, ok := defined[name]; ok {
			return int64(at)
		}
		if at, ok := stubs[name]; ok && function {
			used[name] = true
			return int64(at)
		}
		found := map[uint64]bool{}
		for _, l := range libraries {
			if at, ok := l.export(name); ok {
				found[at] = true
			}
		}
		if len(found) != 1 {
			unsupported("%s: %d definitions in the subcache", name, len(found))
		}
		for at := range found {
			return int64(at)
		}
		return 0
	}

	// relocate
	type patch struct{ where, value int64 }
	var patches []patch
	var opcodes []int64
	for _, obj := range objects {
		// localOriginal gives the object address of a symbol or section this object defines.
		localOriginal := func(symbolnum uint32, extern bool) uint64 {
			if !extern {
				return obj.sections[symbolnum-1].address
			}
			symbol := obj.symbols[symbolnum]
			if symbol.kind&0x0e != 0x0e {
				unsupported("%s: difference with %s", obj.name, symbol.name)
			}
			return symbol.value
		}
		// targetOf resolves an external relocation's symbol: an address here, or a name to find outside.
		targetOf := func(symbolnum uint32) (local bool, at int64, name string) {
			symbol := obj.symbols[symbolnum]
			if symbol.kind&0x0e == 0x0e {
				return true, addressOf(obj, symbol.value), ""
			}
			if g, ok := globals[symbol.name]; ok {
				return true, globalAt(g), ""
			}
			return false, 0, symbol.name
		}
		for _, s := range obj.sections {
			if !s.placed {
				if len(s.relocs) > 0 && !s.skipped && !s.dwarf {
					unsupported("%s: relocations in dropped %s", obj.name, s.section)
				}
				continue
			}
			for k := 0; k < len(s.relocs); k++ {
				offset, info := int64(int32(s.relocs[k][0])), s.relocs[k][1]
				symbolnum, pcrel, length, extern, kind := info&0xffffff, info>>24&1, info>>25&3, info>>27&1 != 0, info>>28
				where := s.at + offset
				var field int64
				if length == 2 {
					field = int64(int32(le.Uint32(s.data[offset:])))
				}
				switch kind {
				case 1, 2, 6, 7, 8: // SIGNED, BRANCH, SIGNED_1/2/4
					if pcrel == 0 || length != 2 {
						unsupported("%s: relocation shape %d", obj.name, kind)
					}
					bias := map[uint32]int64{1: 0, 2: 0, 6: 1, 7: 2, 8: 4}[kind]
					var target int64
					if extern {
						local, value, name := targetOf(symbolnum)
						if !local {
							value = external(name, kind == 2)
						}
						target = value + field + bias
					} else {
						target = addressOf(obj, uint64(int64(s.address)+offset+4+bias+field))
					}
					patches = append(patches, patch{where, target - (where + 4 + bias)})
				case 3, 4: // GOT_LOAD, GOT: the address itself, by leaq
					local, value, name := targetOf(symbolnum)
					if !local {
						value = external(name, false)
					}
					if kind != 3 || length != 2 || s.data[offset-2] != 0x8b {
						unsupported("%s: GOT reference other than movq x@GOTPCREL(%%rip)", obj.name)
					}
					opcodes = append(opcodes, where-2) // movq x@GOTPCREL(%rip) -> leaq x(%rip)
					patches = append(patches, patch{where, value + field - (where + 4)})
				case 5: // SUBTRACTOR + UNSIGNED, 32 bit: T - S
					if length != 2 || k+1 >= len(s.relocs) {
						unsupported("%s: 64-bit difference", obj.name)
					}
					offset2, info2 := int64(int32(s.relocs[k+1][0])), s.relocs[k+1][1]
					if offset2 != offset || info2>>28 != 0 {
						unsupported("%s: unpaired SUBTRACTOR", obj.name)
					}
					subOriginal := localOriginal(symbolnum, extern)
					subAddress := addressOf(obj, subOriginal)
					var result int64
					if info2>>27&1 != 0 { // the field is the addend: T + A - S
						result = addressOf(obj, localOriginal(info2&0xffffff, true)) + field - subAddress
					} else { // the field is the difference itself
						result = addressOf(obj, uint64(int64(subOriginal)+field)) - subAddress
					}
					patches = append(patches, patch{where, result})
					k++
				default:
					unsupported("%s: relocation type %d (an absolute pointer needs a rebase)", obj.name, kind)
				}
			}
		}
	}
	blobOf := func(where int64) ([]byte, int64) {
		if int64(text[0]) <= where && where < int64(text[1]) {
			return blobText, int64(text[0])
		}
		return blobData, int64(data[0])
	}
	for _, p := range patches {
		if p.value < -(1<<31) || p.value >= 1<<31 {
			unsupported("reference at %#x out of range", p.where)
		}
		blob, base := blobOf(p.where)
		le.PutUint32(blob[p.where-base:], uint32(int32(p.value)))
	}
	for _, where := range opcodes {
		blob, base := blobOf(where)
		blob[where-base] = 0x8d
	}
	if text[0]+uint64(len(blobText)) > text[1] || data[0]+uint64(len(blobData)) > data[1] {
		unsupported("carrier does not fit (%d text, %d data bytes)", len(blobText), len(blobData))
	}
	for i, h := range carrierHooks {
		g, ok := globals[h[1]]
		if !ok {
			unsupported("objects do not define %s", h[1])
		}
		start, size := out.hooks[i].body, len(prologues[i])
		after := le.AppendUint32([]byte{0xe9}, uint32(int32(globalAt(g)-(int64(start)+5))))
		after = append(after, bytes.Repeat([]byte{0xcc}, size-5)...)
		out.entries = append(out.entries, carrierEntry{start, c.read(start, uint64(size)), after, h[0][1:] + " -> " + h[1][1:]})
		out.hooks[i].hook = uint64(globalAt(g))
	}
	out.text, out.data, out.stubs = blobText, blobData, len(used)
	return out
}

// loadObjects reads carrier.o and the members of libhao_codeid.a from the artifact folder (row codeid_carrier), checked
// against the hashes its build.json records (the row names a folder, which carries no hash of its own).
func loadObjects(folder *os.Root) []*object {
	read := func(name string) []byte {
		b, err := folder.ReadFile(name)
		if err != nil {
			unsupported("%s cannot be read: %v", name, err)
		}
		return b
	}
	var record struct {
		Carrier string `json:"carrier_o"`
		Runtime struct {
			Archive string `json:"libhao_codeid_a"`
		} `json:"hao_runtime"`
	}
	if err := json.Unmarshal(read("build.json"), &record); err != nil || record.Carrier == "" || record.Runtime.Archive == "" {
		unsupported("build.json does not record the objects' hashes")
	}
	carrier, archive := read("carrier.o"), read("libhao_codeid.a")
	for _, c := range []struct {
		name, want string
		data       []byte
	}{{"carrier.o", record.Carrier, carrier}, {"libhao_codeid.a", record.Runtime.Archive, archive}} {
		if work.SHA256(c.data) != c.want {
			unsupported("%s is not the %s its build.json records", under(folder.Name(), c.name), c.name)
		}
	}
	objects := []*object{readObject("carrier.o", carrier)}
	for _, m := range readArchive(archive) {
		objects = append(objects, readObject(m.name, m.body))
	}
	return objects
}

// CacheEdit is one change of a cache file: AFTER in place of BEFORE at OFFSET.
type CacheEdit struct {
	Offset        uint64
	Before, After []byte
	Reason        string
}

// CacheFileEdits are the edits of one file of the cache, in the order they were planned.
type CacheFileEdits struct {
	Name  string // the file's name in the cache folder
	Edits []CacheEdit
}

// CarrierPlan is where the carrier goes in a cache: the edits by file, and what the Python's summary says.
type CarrierPlan struct {
	Files      []CacheFileEdits
	Text, Data string      // "address+size" of the two blobs
	Hooks      [][2]string // the hooked function and "body -> hook"
	Stubs      int         // how many of Security's stubs the carrier calls through
}

// Carrier plans the code identity carrier for the x86_64 shared cache in the folder DYLD (System/Library/dyld of the
// OS cryptex), from the objects of the row codeid_carrier in ARTIFACT. It reads only; the caller applies the edits and
// re-signs the file. A cache or an object that does not fit is Unsupported.
func Carrier(dyld, artifact *os.Root) (plan *CarrierPlan, err error) {
	return carrier(dyld, func() []*object { return loadObjects(artifact) })
}

func carrier(dyld *os.Root, objects func() []*object) (plan *CarrierPlan, err error) {
	var cache *carrierCache
	defer func() {
		if cache != nil {
			cache.close()
		}
		switch r := recover().(type) {
		case nil:
		case Unsupported:
			plan, err = nil, r
		case runtime.Error: // a table or an offset that leaves its file
			plan, err = nil, Unsupported("malformed cache or object ("+r.Error()+")")
		default:
			panic(r)
		}
	}()
	cache = openCarrierCache(dyld)
	security := cache.image(securityImage)
	var text [2]uint64
	text[0], text[1] = cache.region(security, true)
	result := cache.link(objects(), text)
	plan = &CarrierPlan{Text: fmt.Sprintf("%#x+%#x", result.textAt, len(result.text)), Data: fmt.Sprintf("%#x+%#x", result.dataAt, len(result.data)), Stubs: result.stubs}
	all := append([]carrierEntry{{result.textAt, make([]byte, len(result.text)), result.text, "code identity carrier text"},
		{result.dataAt, make([]byte, len(result.data)), result.data, "code identity carrier data"}}, result.entries...)
	for _, e := range all {
		if len(e.after) == 0 {
			continue
		}
		file, offset := cache.locate(e.address, uint64(len(e.after)))
		if !bytes.Equal(cache.read(e.address, uint64(len(e.before))), e.before) {
			unsupported("%s: bytes changed", e.reason)
		}
		k := slices.IndexFunc(plan.Files, func(f CacheFileEdits) bool { return f.Name == file.name })
		if k < 0 {
			plan.Files, k = append(plan.Files, CacheFileEdits{Name: file.name}), len(plan.Files)
		}
		plan.Files[k].Edits = append(plan.Files[k].Edits, CacheEdit{offset, e.before, e.after, e.reason})
	}
	for i, h := range carrierHooks {
		plan.Hooks = append(plan.Hooks, [2]string{h[0][1:], fmt.Sprintf("%#x -> %#x", result.hooks[i].body, result.hooks[i].hook)})
	}
	return plan, nil
}
