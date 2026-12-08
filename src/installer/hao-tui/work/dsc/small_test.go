package dsc

import (
	"bytes"
	"debug/macho"
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A made-up cache, small enough to read in a test: one file (and, when asked, a subcache with nothing in it) with three
// libraries. libcut is the one that is cut. It has what the cut has to deal with: code that reaches a shared GOT slot,
// pointers to itself, to a dependency's symbol, into a dependency's symbol and to nothing, a selector reference that
// the builder pointed at the cache's shared selector, a class with a method cache made ahead and a method list that
// names selectors by their offset from the cache's selector base, and exports of every kind.
const (
	smallBase  = 0x7ff800000000
	smallData  = smallBase + 0x100000 // the mapping with pointers; its first page is the shared GOT
	smallLink  = smallBase + 0x200000
	smallMask  = 0x00ffff0000000000
	objcAt     = smallBase + 0x1000
	depAt      = smallBase + 0x2000
	cutAt      = smallBase + 0x3000
	selectorAt = smallBase + 0x500 // "\0" "alpha\0" "beta:\0" "v16@0:8\0"
	cutPath    = "/usr/lib/libcut.dylib"
)

type smallCache struct {
	text, data, link []byte
	pointers         map[uint64]uint64 // address in data -> target
	linkUsed         uint64
	images           []listed
	version          uint32
}

// Changes to the made-up cache.
const (
	lost   = "a pointer of libcut leads to a string no library holds"
	noNull = "libcut's code uses no GOT slot that holds nothing: the Python tool's third revision ends on one"
	tight  = "libcut's header has less room than the new load commands need, and it exports a string"
)

func (s *smallCache) bytesAt(address uint64) []byte {
	switch {
	case address >= smallLink:
		return s.link[address-smallLink:]
	case address >= smallData:
		return s.data[address-smallData:]
	}
	return s.text[address-smallBase:]
}

func (s *smallCache) put(address uint64, b []byte) { copy(s.bytesAt(address), b) }
func (s *smallCache) pointer(at, target uint64)    { s.pointers[at] = target }
func (s *smallCache) u32(address uint64, v ...uint32) {
	for i, w := range v {
		le.PutUint32(s.bytesAt(address+uint64(4*i)), w)
	}
}

// linkedit adds B to the cache's shared linkedit and gives its file offset there.
func (s *smallCache) linkedit(b []byte) uint32 {
	at := s.linkUsed
	copy(s.link[at:], b)
	s.linkUsed += uint64(len(b)+7) &^ 7
	return uint32(0x6000 + at) // the mapping's place in the file
}

type smallSection struct {
	name       string
	addr, size uint64
	flags      uint32
	reserved2  uint32
}

type smallSegment struct {
	name       string
	addr, size uint64
	sections   []smallSection
}

// image writes a library's header and load commands at ADDRESS.
func (s *smallCache) image(path string, address uint64, segments []smallSegment, deps []dylib, exports []export, more ...[]byte) {
	var cmds [][]byte
	for _, seg := range append(segments, smallSegment{name: "__LINKEDIT", addr: smallLink, size: 0x1000}) {
		n := newSegment(seg.name, seg.addr, seg.size, protRead)
		n.Filesz = seg.size
		if seg.name == "__LINKEDIT" {
			n.Offset = 0x6000
		}
		for _, sect := range seg.sections {
			h := sectionHeader(sect.name, seg.name, sect.addr, sect.size, 0, sect.flags)
			h.Reserve1, h.Reserve2 = 7, sect.reserved2
			n.sections = append(n.sections, &section{h})
		}
		cmds = append(cmds, n.pack())
	}
	id := append(words(lcIDDylib, 0, 24, 2, 0x10000, 0x10000), path...)
	id = append(id, make([]byte, 8-len(id)%8)...)
	le.PutUint32(id[4:], uint32(len(id)))
	cmds = append(cmds, id, append(words(lcUUID, 24), bytes.Repeat([]byte{byte(len(path))}, 16)...))
	for _, d := range deps {
		c := append(words(d.cmd, 0, 24, 2, 0x10000, 0x10000), d.path...)
		c = append(c, make([]byte, 8-len(c)%8)...)
		le.PutUint32(c[4:], uint32(len(c)))
		cmds = append(cmds, c)
	}
	trie := buildTrie(exports)
	cmds = append(cmds, words(lcDyldExportsTrie, 16, s.linkedit(trie), uint32(len(trie))))
	cmds = append(cmds, words(lcBuildVersion, 24, 1, 26<<16, 26<<16, 0), words(lcSourceVersion, 16, 1, 0))
	cmds = append(cmds, more...)
	size := 0
	for _, c := range cmds {
		size += len(c)
	}
	head := words(macho.Magic64, cpuX8664, 8, uint32(macho.TypeDylib), uint32(len(cmds)), uint32(size), mhDylibInCache|0x85, 0)
	s.put(address, bytes.Join(append([][]byte{head}, cmds...), nil))
	s.images = append(s.images, listed{address, path})
}

// newSmall is the made-up cache, with an Objective-C header of VERSION.
func newSmall(version uint32, changes ...string) *smallCache {
	s := &smallCache{text: make([]byte, 0x5000), data: make([]byte, 0x4000), link: make([]byte, 0x1000), pointers: map[uint64]uint64{}, version: version}
	s.put(selectorAt, []byte("\x00alpha\x00beta:\x00v16@0:8\x00"))

	// libobjc: the empty method cache every class points at
	s.image(libobjc, objcAt, []smallSegment{
		{"__TEXT", objcAt, 0x1000, []smallSection{{name: "__text", addr: objcAt + 0x800, size: 0x10}}},
		{"__DATA", smallData + 0x1000, 0x100, []smallSection{{name: "__data", addr: smallData + 0x1000, size: 0x100}}},
	}, nil, []export{{name: "__objc_empty_cache", value: smallData + 0x1000 + 0x40 - objcAt}, {name: "_objc_msgSend", value: 0x800}})

	// libdep: a function, a table, a symbol under two names of which one is another library's, and a resolver
	s.image("/usr/lib/libdep.dylib", depAt, []smallSegment{
		{"__TEXT", depAt, 0x1000, []smallSection{{name: "__text", addr: depAt + 0x800, size: 0x100}}},
		{"__DATA", smallData + 0x1100, 0x100, []smallSection{{name: "__data", addr: smallData + 0x1100, size: 0x100}}},
	}, []dylib{{uint32(macho.LoadCmdDylib), libobjc}}, []export{{name: "_dep_function", value: 0x800}, {name: "_dep_table", value: smallData + 0x1100 - depAt},
		{name: "_dep_send", flags: exportReexport, ordinal: 1, from: "_objc_msgSend"}, {name: "_dep_resolved", flags: exportStubResolver, value: 0x880, resolver: 0x890}})

	// libcut
	const (
		text      = cutAt + 0x800
		methname  = cutAt + 0x900 // "alpha\0beta:\0"
		methtype  = cutAt + 0x920 // "v16@0:8\0"
		cstring   = cutAt + 0x940
		stubs     = cutAt + 0x960
		konst     = smallData + 0x2000
		imageinfo = konst + 0x40
		selrefs   = konst + 0x48
		classlist = konst + 0x58
		ro        = konst + 0x80
		methods   = konst + 0x180
		data      = smallData + 0x3000
		class     = data + 0x100
		meta      = data + 0x140
		got       = smallData + 0x10
	)
	// movq got(%rip), %rax; movq got+8(%rip), %rcx; ret
	code := []byte{0x48, 0x8b, 0x05, 0, 0, 0, 0, 0x48, 0x8b, 0x0d, 0, 0, 0, 0, 0xc3}
	le.PutUint32(code[3:], uint32(int32(int64(got)-int64(text+7))))
	second := uint64(got + 8)
	if slices.Contains(changes, noNull) {
		second = got
	}
	le.PutUint32(code[10:], uint32(int32(int64(second)-int64(text+14))))
	s.put(text, code)
	s.put(methname, []byte("alpha\x00beta:\x00"))
	s.put(methtype, []byte("v16@0:8\x00"))
	s.put(cstring, []byte("a string\x00"))
	s.pointer(got, depAt+0x800)               // _dep_function
	s.pointer(got+8, 0)                       // a weak import that is not there
	s.pointer(got+0x20, depAt+0x800)          // another library's slot
	s.pointer(konst, text)                    // into itself
	s.pointer(konst+8, smallData+0x1100+0x10) // 16 bytes into _dep_table
	s.pointer(konst+0x10, 0)                  // nothing
	s.pointer(konst+0x18, objcAt+0x800)       // _objc_msgSend, which libdep provides as _dep_send
	if slices.Contains(changes, lost) {
		s.pointer(konst+0x20, selectorAt+7) // a string no library holds
	}
	s.pointer(konst+0x28, depAt+0x880) // a symbol with a resolver
	s.u32(imageinfo, 0, 0x49)
	s.pointer(selrefs, selectorAt+1) // the shared "alpha"
	s.pointer(selrefs+8, methname+6) // its own "beta:"
	s.pointer(classlist, class)
	for i, c := range []uint64{class, meta} {
		s.pointer(c, meta)                       // isa
		s.pointer(c+16, smallData+0x1000+0x40)   // the empty cache
		le.PutUint64(s.bytesAt(c+24), 0x1234567) // a method cache made ahead: no pointer
		s.pointer(c+32, ro+uint64(i)*0x80)       // its read-only part
	}
	s.pointer(ro+32, methods) // the class's methods; the metaclass has none
	s.u32(methods, methodListRelative|methodListDirectSelectors|methodListFixedUp|12, 2)
	for i, name := range []uint64{1, 7} { // "alpha" and "beta:" from the selector base
		entry := uint64(methods + 8 + 12*i)
		s.u32(entry, uint32(name), uint32(int32(int64(selectorAt+13)-int64(entry+4))), uint32(int32(int64(text)-int64(entry+8))))
	}
	textAt, exports := uint64(text), []export{{name: "_cut_function", value: 0x800}, {name: "_cut_table", value: konst - cutAt},
		{name: "_cut_again", flags: exportReexport, ordinal: 1, from: "_dep_function"}, {name: "_OBJC_CLASS_$_Cut", value: class - cutAt}}
	if slices.Contains(changes, tight) {
		textAt, exports = cutAt+0x6c0, append(exports, export{name: "_cut_string", value: cstring - cutAt})
	}
	starts := []byte{0x80, 0x10, 0x07, 0}
	s.image(cutPath, cutAt, []smallSegment{
		{"__TEXT", cutAt, 0x1000, []smallSection{{name: "__text", addr: textAt, size: text + 0x100 - textAt}, {name: "__objc_methname", addr: methname, size: 0x20, flags: sCstrings},
			{name: "__objc_methtype", addr: methtype, size: 0x20, flags: sCstrings}, {name: "__cstring", addr: cstring, size: 0x20, flags: sCstrings},
			{name: "__stubs", addr: stubs, size: 18, flags: sSymbolStubs, reserved2: 6}}},
		{"__DATA_CONST", konst, 0x1000, []smallSection{{name: "__const", addr: konst, size: 0x40}, {name: "__objc_imageinfo", addr: imageinfo, size: 8},
			{name: "__objc_selrefs", addr: selrefs, size: 16}, {name: "__objc_classlist", addr: classlist, size: 8}, {name: "__objc_const", addr: ro, size: 0x200}}},
		{"__DATA", data, 0x1000, []smallSection{{name: "__data", addr: data, size: 0x200}}},
	}, []dylib{{uint32(macho.LoadCmdDylib), "/usr/lib/libdep.dylib"}, {lcLoadWeakDylib, libobjc}},
		exports,
		words(lcFunctionStarts, 16, s.linkedit(starts), uint32(len(starts))))
	return s
}

// write puts the cache into a new folder as dyld_shared_cache_x86_64h, with SUBCACHES empty subcaches beside it.
func (s *smallCache) write(t *testing.T, subcaches int) string {
	t.Helper()
	dir := t.TempDir()
	// slide info: each page's pointers in one chain
	pages := len(s.data) / pageSize
	info := make([]byte, 40+2*pages)
	binary.LittleEndian.PutUint32(info, 2)
	le.PutUint32(info[4:], pageSize)
	le.PutUint32(info[8:], 40)
	le.PutUint32(info[12:], uint32(pages))
	le.PutUint32(info[16:], uint32(len(info)))
	le.PutUint64(info[24:], smallMask)
	le.PutUint64(info[32:], smallBase)
	data := bytes.Clone(s.data)
	for page := 0; page < pages; page++ {
		last := -1
		for off := 0; off < pageSize; off += 8 {
			target, ok := s.pointers[smallData+uint64(page*pageSize+off)]
			if !ok {
				continue
			}
			raw := uint64(0)
			if target != 0 {
				raw = target - smallBase
			}
			le.PutUint64(data[page*pageSize+off:], raw)
			if last < 0 {
				le.PutUint16(info[40+2*page:], uint16(off/4))
			} else {
				at := data[page*pageSize+last:]
				le.PutUint64(at, le.Uint64(at)|uint64(off-last)/4<<40)
			}
			last = off
		}
		if last < 0 {
			le.PutUint16(info[40+2*page:], pageNoRebase)
		}
	}
	file := bytes.Clone(s.text)
	copy(file, "dyld_v1 x86_64h\x00")
	le.PutUint32(file[0x10:], 0x200)
	copy(file[0x58:], bytes.Repeat([]byte{0xaa}, 16))
	le.PutUint64(file[0xe0:], smallBase)
	le.PutUint32(file[0x138:], 0x200)
	le.PutUint32(file[0x13c:], 3)
	le.PutUint32(file[0x188:], 0x600)
	le.PutUint32(file[0x18c:], uint32(subcaches))
	le.PutUint32(file[0x1c0:], 0x300)
	le.PutUint32(file[0x1c4:], uint32(len(s.images)))
	le.PutUint64(file[0x1d0:], 0x400)
	le.PutUint64(file[0x1d8:], 64)
	slideAt := uint64(len(s.text) + len(s.data) + len(s.link))
	for i, m := range [][5]uint64{{smallBase, uint64(len(s.text)), 0, 0, 0}, {smallData, uint64(len(s.data)), uint64(len(s.text)), slideAt, uint64(len(info))},
		{smallLink, uint64(len(s.link)), uint64(len(s.text) + len(s.data)), 0, 0}} {
		for j, v := range m {
			le.PutUint64(file[0x200+56*i+8*j:], v)
		}
	}
	names := 0x380
	for i, im := range s.images {
		le.PutUint64(file[0x300+32*i:], im.address)
		le.PutUint32(file[0x300+32*i+24:], uint32(names))
		names += copy(file[names:], im.path) + 1
	}
	le.PutUint32(file[0x400:], s.version)
	le.PutUint64(file[0x400+48:], selectorAt-smallBase)
	for i := 0; i < subcaches; i++ {
		sub := make([]byte, 0x200)
		copy(sub, "dyld_v1 x86_64h\x00")
		copy(sub[0x58:], bytes.Repeat([]byte{byte(i + 1)}, 16))
		copy(file[0x600+56*i:], sub[0x58:0x68])
		copy(file[0x600+56*i+24:], []byte{'.', '0', byte('1' + i)})
		if err := os.WriteFile(filepath.Join(dir, "dyld_shared_cache_x86_64h.0"+string(rune('1'+i))), sub, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	file = append(append(append(file, data...), s.link...), info...)
	if err := os.WriteFile(filepath.Join(dir, "dyld_shared_cache_x86_64h"), file, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}
