package dsc

import (
	"bytes"
	"crypto/sha256"
	"debug/macho"
	"encoding/binary"
	"fmt"
	"sort"
)

// write lays the segments out as a file and gives it the load commands and the linkedit data of a library that was
// never in a cache.
func (x *cut) write() ([]byte, error) {
	im := x.im
	segments := x.segments
	offset := uint64(0)
	for _, seg := range segments { // in address order, each on its own pages
		seg.Offset, seg.Filesz = offset, uint64(len(seg.data))
		offset += seg.Filesz
	}
	exports, err := im.exports()
	if err != nil {
		return nil, err
	}
	// The header ends where the first section begins: the cache gave the library the room its own load commands took.
	// 16 bytes are kept for the signature's load command, which codesign adds. What does not fit loses section headers
	// before the sections are numbered: the symbols name sections by number.
	text := segments[0]
	if len(text.sections) == 0 {
		return nil, refuse("the first segment %s has no sections: where its header ends is not known", text.name())
	}
	first := text.sections[0]
	for _, s := range text.sections {
		if s.Addr < first.Addr {
			first = s
		}
	}
	room := int64(first.Addr-text.Addr) - 32
	var dropped []string
	if x.form == Right {
		dropped = fitHeader(segments, x.commandSizes(), room-16)
	}
	// Sections keep their addresses; their file offsets follow the segment.
	type sectionKey struct {
		seg, sect string
		addr      uint64
	}
	sectionIndex, index := map[sectionKey]uint8{}, 1
	for _, seg := range segments {
		for _, sect := range seg.sections {
			if sect.Flags&0xff == sZerofill {
				sect.Offset = 0
			} else {
				sect.Offset = uint32(seg.Offset + sect.Addr - seg.Addr)
			}
			if sect.name() == "__stubs" || sect.Flags&0xff != sSymbolStubs {
				sect.Reserve1 = 0 // an index into the cache's indirect symbols
			}
			sectionIndex[sectionKey{seg.name(), sect.name(), sect.Addr}] = uint8(index)
			index++
		}
	}
	segIndex := map[*segment]int{}
	for i, s := range segments {
		segIndex[s] = i
	}
	if len(segments) > 16 || index > 256 {
		return nil, refuse("%d segments and %d sections: the fixups written here name at most 16 segments, the symbols 255 sections", len(segments), index-1)
	}
	var linkedit []byte
	align8 := func() { linkedit = append(linkedit, make([]byte, -len(linkedit)&7)...) }

	var rebases, bound []uint64
	for at, f := range x.fixups {
		if f.bind {
			bound = append(bound, at)
		} else {
			rebases = append(rebases, at)
		}
	}
	sort.Slice(rebases, func(i, j int) bool { return rebases[i] < rebases[j] })
	rebase := []byte{0x11} // REBASE_OPCODE_SET_TYPE_IMM | pointer
	for _, at := range rebases {
		seg := x.segmentAt(at)
		if seg == nil {
			return nil, fmt.Errorf("%#x is outside the new image", at)
		}
		rebase = append(append(append(rebase, 0x20|byte(segIndex[seg])), uleb(at-seg.Addr)...), 0x51)
	}
	rebase = append(rebase, 0)
	rebaseOff := len(linkedit)
	linkedit = append(linkedit, rebase...)
	align8()

	sort.Slice(bound, func(i, j int) bool {
		a, b := x.fixups[bound[i]], x.fixups[bound[j]]
		switch {
		case a.ordinal != b.ordinal:
			return a.ordinal < b.ordinal
		case a.name != b.name:
			return a.name < b.name
		case a.addend != b.addend:
			return a.addend < b.addend
		}
		return bound[i] < bound[j]
	})
	bind := []byte{0x51} // BIND_OPCODE_SET_TYPE_IMM | pointer
	var state *fixup
	for _, at := range bound {
		f := x.fixups[at]
		if state == nil || state.ordinal != f.ordinal || state.name != f.name || state.addend != f.addend {
			if f.ordinal > 15 {
				bind = append(append(bind, 0x20), uleb(uint64(f.ordinal))...)
			} else {
				bind = append(bind, 0x10|byte(f.ordinal))
			}
			flags := byte(0x40)
			if x.weakOrdinal(f.ordinal) {
				flags |= 1
			}
			bind = append(append(append(bind, flags), f.name...), 0)
			bind = append(append(bind, 0x60), sleb(f.addend)...)
			state = &f
		}
		seg := x.segmentAt(at)
		if seg == nil {
			return nil, fmt.Errorf("%#x is outside the new image", at)
		}
		bind = append(append(append(bind, 0x70|byte(segIndex[seg])), uleb(at-seg.Addr)...), 0x90)
	}
	bind = append(bind, 0)
	bindOff := len(linkedit)
	linkedit = append(linkedit, bind...)
	align8()

	exportOff := len(linkedit)
	trie := buildTrie(exports)
	linkedit = append(linkedit, trie...)
	align8()

	// function starts and data in code, copied
	type extra struct {
		kind     uint32
		at, size int
	}
	var extras []extra
	for _, kind := range []uint32{lcFunctionStarts, lcDataInCode} {
		body := im.command(kind)
		if body == nil {
			continue
		}
		if len(body) < 16 {
			return nil, fmt.Errorf("%s: a linkedit command is cut short", im.Path)
		}
		off, size := uint64(le.Uint32(body[8:])), uint64(le.Uint32(body[12:]))
		data, err := im.linkedit(off, size)
		if err != nil {
			return nil, err
		}
		extras = append(extras, extra{kind, len(linkedit), int(size)})
		linkedit = append(linkedit, data...)
		align8()
	}

	// symbols: what the library exports at an address of its own, for tools and crash reports
	var regular []export
	for _, e := range exports {
		if e.flags&(exportReexport|exportStubResolver) == 0 {
			regular = append(regular, e)
		}
	}
	sort.SliceStable(regular, func(i, j int) bool { return regular[i].name < regular[j].name })
	var symbols bytes.Buffer
	names := []byte(" \x00")
	nsyms := 0
	for _, e := range regular {
		address := im.Address + e.value
		seg := x.segmentAt(address)
		if seg == nil {
			continue
		}
		var in *section
		for _, s := range seg.sections {
			if s.Addr <= address && address < s.end() {
				in = s
				break
			}
		}
		entry := macho.Nlist64{Name: uint32(len(names)), Type: nSect | nExt, Value: address}
		switch {
		case in != nil:
			entry.Sect = sectionIndex[sectionKey{seg.name(), in.name(), in.Addr}]
		case x.form == Right && len(dropped) > 0:
			// in a section whose header was dropped for room: the symbol stays, without a section to name
			entry.Type = nAbs | nExt
		default:
			continue
		}
		binary.Write(&symbols, le, entry)
		names = append(append(names, e.name...), 0)
		nsyms++
	}
	symOff := len(linkedit)
	linkedit = append(linkedit, symbols.Bytes()...)
	nindirect := 0
	if stubs := im.section("__stubs", ""); stubs != nil {
		nindirect = int(stubs.Size / uint64(max(stubs.Reserve2, 1)))
	}
	indirectOff := len(linkedit)
	for i := 0; i < nindirect; i++ {
		linkedit = le.AppendUint32(linkedit, indirectAbs)
	}
	if x.form != AsRevision3 {
		align8() // dyld_info refuses names that do not start on an 8-byte line
	}
	strOff := len(linkedit)
	linkedit = append(linkedit, names...)
	align8()

	last := segments[len(segments)-1]
	linkStart := pageUp(offset)
	link := newSegment("__LINKEDIT", pageUp(last.Addr+last.Memsz), pageUp(uint64(len(linkedit))), protRead)
	link.Offset, link.Filesz = linkStart, uint64(len(linkedit))
	lo := func(v int) uint32 { return uint32(linkStart) + uint32(v) }

	var commands [][]byte
	for _, s := range segments {
		commands = append(commands, s.pack())
	}
	commands = append(commands, link.pack())
	id := im.command(lcIDDylib)
	uuid := im.command(lcUUID)
	if len(id) < 24 || len(uuid) < 24 {
		return nil, fmt.Errorf("%s: no name or no UUID of its own", im.Path)
	}
	idCmd := words(lcIDDylib, 0, 24, le.Uint32(id[12:]), le.Uint32(id[16:]), le.Uint32(id[20:]))
	idCmd = append(append(idCmd, x.installName...), 0)
	idCmd = append(idCmd, make([]byte, -len(idCmd)&7)...)
	le.PutUint32(idCmd[4:], uint32(len(idCmd)))
	commands = append(commands, idCmd)
	commands = append(commands, words(lcDyldInfoOnly, 48, lo(rebaseOff), uint32(len(rebase)), lo(bindOff), uint32(len(bind)), 0, 0, 0, 0, lo(exportOff), uint32(len(trie))))
	commands = append(commands, words(uint32(macho.LoadCmdSymtab), 24, lo(symOff), uint32(nsyms), lo(strOff), uint32(len(names))))
	indirect := uint32(0)
	if nindirect != 0 {
		indirect = lo(indirectOff)
	}
	commands = append(commands, words(uint32(macho.LoadCmdDysymtab), 80, 0, 0, 0, uint32(nsyms), uint32(nsyms), 0, 0, 0, 0, 0, 0, 0, indirect, uint32(nindirect), 0, 0, 0, 0))
	// a UUID of its own: the cache's library and this file are not the same bytes
	h := sha256.New()
	h.Write([]byte("cache_dylib\x00"))
	h.Write(uuid[8:24])
	h.Write([]byte(x.installName))
	commands = append(commands, append(words(lcUUID, 24), h.Sum(nil)[:16]...))
	for _, c := range im.commands {
		if c.cmd == lcBuildVersion || c.cmd == lcSourceVersion || isDylibCommand(c.cmd) {
			commands = append(commands, c.body)
		}
	}
	for _, e := range extras {
		commands = append(commands, words(e.kind, 16, lo(e.at), uint32(e.size)))
	}

	total := func() (n int64) {
		for _, c := range commands {
			n += int64(len(c))
		}
		return n
	}
	if x.form != Right {
		// the Python tool drops the headers here, after the symbols took the sections' numbers
		dropped = fitHeader(segments, commands, room-16)
	}
	size := total()
	if dropped != nil {
		x.stats.set("informational_section_headers_dropped", dropped)
	}
	x.stats.set("header_room", int(room-size))
	if size+16 > room {
		return nil, refuse("load commands need %d bytes, the header has %d", size+16, room)
	}
	if text.name() != "__TEXT" || text.Addr != im.Address {
		return nil, refuse("__TEXT must come first and start at the Mach-O header")
	}
	header := words(macho.Magic64, im.cputype, 3, im.filetype, uint32(len(commands)), uint32(size), im.flags&^mhDylibInCache, 0)
	for _, c := range commands {
		header = append(header, c...)
	}
	copy(text.data, header)
	clear(text.data[len(header) : room+32])

	var blob bytes.Buffer
	for _, seg := range segments {
		blob.Write(seg.data)
	}
	blob.Write(make([]byte, linkStart-uint64(blob.Len())))
	blob.Write(linkedit)

	x.stats.set("rebases", len(rebases))
	x.stats.set("binds", len(bound))
	x.stats.set("exports", len(exports))
	sizes := ordered{values: map[string]any{}}
	for _, s := range append(append([]*segment{}, segments...), link) {
		k := fmt.Sprintf("%s@%#x", s.name(), s.Addr)
		if _, ok := sizes.values[k]; !ok {
			sizes.keys = append(sizes.keys, k)
		}
		sizes.values[k] = s.Memsz
	}
	x.stats.set("segments", sizes)
	return blob.Bytes(), nil
}

// commandSizes are stand-ins for the load commands write makes, each of its size: the segments first.
func (x *cut) commandSizes() [][]byte {
	var out [][]byte
	for _, s := range x.segments {
		out = append(out, s.pack())
	}
	fixed := 72 + (24+len(x.installName)+1+7)&^7 + 48 + 24 + 80 + 24 // __LINKEDIT, the name, dyld info, the symbol tables, the UUID
	for _, c := range x.im.commands {
		switch {
		case c.cmd == lcBuildVersion || c.cmd == lcSourceVersion || isDylibCommand(c.cmd):
			fixed += len(c.body)
		case c.cmd == lcFunctionStarts || c.cmd == lcDataInCode:
			fixed += 16
		}
	}
	return append(out, make([]byte, fixed))
}

// words packs 32-bit numbers.
func words(v ...uint32) []byte {
	out := make([]byte, 0, 4*len(v))
	for _, w := range v {
		out = le.AppendUint32(out, w)
	}
	return out
}

// fitHeader makes COMMANDS (the segment commands of SEGMENTS first, in order) fit ROOM bytes. A library's own load
// commands took less room than ours can need: rebase and bind information, the symbol tables, the dependencies. Then the
// headers of sections nothing looks up when the library runs are dropped, in the order of informational, until the
// commands fit; their bytes stay where they are, inside the segment. The first section of the first segment, where the
// header room ends, is never dropped. It gives the names of what was dropped.
func fitHeader(segments []*segment, commands [][]byte, room int64) []string {
	var dropped []string
	first := segments[0].sections[0]
	for _, s := range segments[0].sections {
		if s.Addr < first.Addr {
			first = s
		}
	}
	for _, want := range informational {
		total := int64(0)
		for _, c := range commands {
			total += int64(len(c))
		}
		if total <= room {
			break
		}
		for i, seg := range segments {
			var kept []*section
			for _, s := range seg.sections {
				if s.segment() != want[0] || s.name() != want[1] || s == first {
					kept = append(kept, s)
				}
			}
			if len(kept) < len(seg.sections) {
				seg.sections = kept
				commands[i] = seg.pack()
				dropped = append(dropped, want[0]+","+want[1])
			}
		}
	}
	return dropped
}
