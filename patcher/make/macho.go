// Package make makes patches and packs. It is used when hao or a release is made, never on a user's Mac: it may search,
// parse and run Apple's tools. What it makes it applies with the real patch.Apply before it writes it.
package make

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
)

const (
	cpuX8664      = 0x1000007
	mhMagic64     = 0xfeedfacf
	lcSegment64   = 0x19
	lcSymtab      = 0x2
	lcIDDylib     = 0xd
	lcLoadDylib   = 0xc
	lcLoadWeak    = 0x80000018
	lcCodeSig     = 0x1d
	fatMagic      = 0xcafebabe
	fatMagic64    = 0xcafebabf
	maxFatSlices  = 64
	sectionTypeLo = 0xff
)

var dependencyCommands = []uint32{0xc, 0x80000018, 0x8000001f, 0x80000023, 0x20}
var zerofill = []uint32{0x1, 0xc, 0x12}

var le, be = binary.LittleEndian, binary.BigEndian

// x86Slice is where the x86_64 image is in DATA, thin or universal.
func x86Slice(data []byte) (start, length int, err error) {
	if len(data) < 32 {
		return 0, 0, fmt.Errorf("truncated Mach-O")
	}
	if bytes.Equal(data[:4], []byte{0xcf, 0xfa, 0xed, 0xfe}) {
		if le.Uint32(data[4:]) != cpuX8664 {
			return 0, 0, fmt.Errorf("expected an x86_64 Mach-O")
		}
		return 0, len(data), nil
	}
	magic, count := be.Uint32(data), int(be.Uint32(data[4:]))
	if magic != fatMagic && magic != fatMagic64 {
		return 0, 0, fmt.Errorf("not a Mach-O or universal file")
	}
	wide := magic == fatMagic64
	stride := 20
	if wide {
		stride = 32
	}
	if count == 0 || count > maxFatSlices || 8+count*stride > len(data) {
		return 0, 0, fmt.Errorf("invalid universal slice table")
	}
	tableEnd := uint64(8 + count*stride)
	type span struct{ a, b uint64 }
	var regions []span
	found := 0
	for i := range count {
		at := 8 + i*stride
		cpu := be.Uint32(data[at:])
		var s, l uint64
		if wide {
			s, l = be.Uint64(data[at+8:]), be.Uint64(data[at+16:])
		} else {
			s, l = uint64(be.Uint32(data[at+8:])), uint64(be.Uint32(data[at+12:]))
		}
		if s < tableEnd || l < 32 || s > uint64(len(data)) || l > uint64(len(data))-s {
			return 0, 0, fmt.Errorf("invalid universal slice range")
		}
		for _, r := range regions {
			if s < r.b && r.a < s+l {
				return 0, 0, fmt.Errorf("overlapping universal slices")
			}
		}
		regions = append(regions, span{s, s + l})
		if cpu == cpuX8664 {
			found++
			start, length = int(s), int(l)
		}
	}
	if found != 1 {
		return 0, 0, fmt.Errorf("expected exactly one x86_64 slice")
	}
	return start, length, nil
}

type sliceBounds struct{ start, length int }

// allSlices returns the (start, length) of every 64-bit Mach-O slice in DATA (one for thin, N for universal).
func allSlices(data []byte) ([]sliceBounds, error) {
	if len(data) < 32 {
		return nil, fmt.Errorf("truncated Mach-O")
	}
	if bytes.Equal(data[:4], []byte{0xcf, 0xfa, 0xed, 0xfe}) {
		return []sliceBounds{{0, len(data)}}, nil
	}
	magic, count := be.Uint32(data), int(be.Uint32(data[4:]))
	if magic != fatMagic && magic != fatMagic64 {
		return nil, fmt.Errorf("not a Mach-O or universal file")
	}
	wide := magic == fatMagic64
	stride := 20
	if wide {
		stride = 32
	}
	if count == 0 || count > maxFatSlices || 8+count*stride > len(data) {
		return nil, fmt.Errorf("invalid universal slice table")
	}
	tableEnd := uint64(8 + count*stride)
	out := make([]sliceBounds, 0, count)
	for i := range count {
		at := 8 + i*stride
		var s, l uint64
		if wide {
			s, l = be.Uint64(data[at+8:]), be.Uint64(data[at+16:])
		} else {
			s, l = uint64(be.Uint32(data[at+8:])), uint64(be.Uint32(data[at+12:]))
		}
		if s < tableEnd || l < 32 || s > uint64(len(data)) || l > uint64(len(data))-s {
			return nil, fmt.Errorf("invalid universal slice range")
		}
		for _, r := range out {
			if int(s) < r.start+r.length && r.start < int(s+l) {
				return nil, fmt.Errorf("overlapping universal slices")
			}
		}
		out = append(out, sliceBounds{int(s), int(l)})
	}
	return out, nil
}

type loadCommand struct {
	cmd      uint32
	at, size int // offset in the slice
}

type segment struct {
	name                              string
	vmaddr, vmsize, fileoff, filesize uint64
}

type section struct {
	seg, sect  string
	addr, size uint64
	off, flags uint32
}

// Image is the x86_64 image in a file: load commands, segments, sections and defined symbols. Offsets it gives are
// offsets in the whole file.
type Image struct {
	data          []byte
	start, length int
	headerEnd     int
	commands      []loadCommand
	segments      []segment
	sections      []section
}

func cstr(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return string(bytes.TrimRight(b, "\x00"))
}

// ParseImage reads the x86_64 image of DATA and refuses one whose tables do not fit.
func ParseImage(data []byte) (*Image, error) {
	start, length, err := x86Slice(data)
	if err != nil {
		return nil, err
	}
	m, err := parseSlice(data, start, length)
	if err != nil {
		return nil, err
	}
	if le.Uint32(data[start+4:]) != cpuX8664 {
		return nil, fmt.Errorf("expected a 64-bit x86_64 Mach-O slice")
	}
	return m, nil
}

// parseSlice parses any 64-bit little-endian Mach-O slice at DATA[start:start+length].
func parseSlice(data []byte, start, length int) (*Image, error) {
	m := &Image{data: data, start: start, length: length}
	s := data[start : start+length]
	if len(s) < 32 || le.Uint32(s) != mhMagic64 {
		return nil, fmt.Errorf("expected a 64-bit Mach-O slice")
	}
	ncmds, sizeofcmds := int(le.Uint32(s[16:])), int(le.Uint32(s[20:]))
	m.headerEnd = 32 + sizeofcmds
	if sizeofcmds < 0 || m.headerEnd > length || ncmds > sizeofcmds/8 {
		return nil, fmt.Errorf("invalid load command bounds")
	}
	at := 32
	for range ncmds {
		if at+8 > m.headerEnd {
			return nil, fmt.Errorf("truncated load command")
		}
		cmd, size := le.Uint32(s[at:]), int(le.Uint32(s[at+4:]))
		if size < 8 || size%8 != 0 || at+size > m.headerEnd {
			return nil, fmt.Errorf("invalid load command")
		}
		m.commands = append(m.commands, loadCommand{cmd, at, size})
		at += size
	}
	if at != m.headerEnd {
		return nil, fmt.Errorf("load command size mismatch")
	}
	for _, c := range m.commands {
		if c.cmd != lcSegment64 {
			continue
		}
		if c.size < 72 {
			return nil, fmt.Errorf("truncated segment command")
		}
		b := s[c.at:]
		seg := segment{cstr(b[8:24]), le.Uint64(b[24:]), le.Uint64(b[32:]), le.Uint64(b[40:]), le.Uint64(b[48:])}
		if seg.fileoff > uint64(length) || seg.filesize > uint64(length)-seg.fileoff {
			return nil, fmt.Errorf("segment %s extends past the image", seg.name)
		}
		m.segments = append(m.segments, seg)
		nsects := int(le.Uint32(b[64:]))
		if nsects < 0 || nsects > (c.size-72)/80 {
			return nil, fmt.Errorf("invalid section table in %s", seg.name)
		}
		for i := range nsects {
			row := b[72+i*80:]
			m.sections = append(m.sections, section{cstr(row[16:32]), cstr(row[:16]), le.Uint64(row[32:]), le.Uint64(row[40:]),
				le.Uint32(row[48:]), le.Uint32(row[64:])})
		}
	}
	return m, nil
}

// firstContent is the slice offset of the first segment or section content after the header: the end of the padding.
func (m *Image) firstContent() int {
	first := uint64(m.length)
	for _, g := range m.segments {
		if g.fileoff != 0 && g.filesize != 0 {
			first = min(first, g.fileoff)
		}
	}
	for _, c := range m.sections {
		if c.off != 0 && c.size != 0 && !slices.Contains(zerofill, c.flags&sectionTypeLo) {
			first = min(first, uint64(c.off))
		}
	}
	return int(first)
}

func (m *Image) vmToOffset(addr uint64) (int, error) {
	for _, g := range m.segments {
		if g.filesize != 0 && g.vmaddr <= addr && addr-g.vmaddr < g.filesize {
			return m.start + int(g.fileoff+addr-g.vmaddr), nil
		}
	}
	return 0, fmt.Errorf("address %#x is not in a file-backed segment", addr)
}

// Section is the file offset and size of SEGMENT,section.
func (m *Image) Section(seg, sect string) (offset, size int, err error) {
	n := 0
	var hit section
	for _, c := range m.sections {
		if c.seg == seg && c.sect == sect {
			n, hit = n+1, c
		}
	}
	if n != 1 {
		return 0, 0, fmt.Errorf("no single section %s,%s", seg, sect)
	}
	if slices.Contains(zerofill, hit.flags&sectionTypeLo) || hit.off == 0 {
		return 0, 0, fmt.Errorf("section %s,%s has no file content", seg, sect)
	}
	if uint64(hit.off) > uint64(m.length) || hit.size > uint64(m.length)-uint64(hit.off) {
		return 0, 0, fmt.Errorf("section %s,%s extends past the image", seg, sect)
	}
	return m.start + int(hit.off), int(hit.size), nil
}

// SymbolOffset is the file offset of the defined symbol NAME; a name defined twice is refused.
func (m *Image) SymbolOffset(name string) (int, error) {
	var tab *loadCommand
	for i, c := range m.commands {
		if c.cmd == lcSymtab {
			if tab != nil {
				return 0, fmt.Errorf("expected one LC_SYMTAB")
			}
			tab = &m.commands[i]
		}
	}
	if tab == nil || tab.size < 24 {
		return 0, fmt.Errorf("expected one LC_SYMTAB")
	}
	s := m.data[m.start : m.start+m.length]
	symoff, nsyms := uint64(le.Uint32(s[tab.at+8:])), uint64(le.Uint32(s[tab.at+12:]))
	stroff, strsize := uint64(le.Uint32(s[tab.at+16:])), uint64(le.Uint32(s[tab.at+20:]))
	if symoff+nsyms*16 > uint64(m.length) || stroff+strsize > uint64(m.length) {
		return 0, fmt.Errorf("symbol table extends past the image")
	}
	strs := s[stroff : stroff+strsize]
	want := []byte(name)
	found, value := 0, uint64(0)
	for i := range nsyms {
		row := s[symoff+i*16:]
		strx, ntype := uint64(le.Uint32(row)), row[4]
		if ntype&0xe0 != 0 || ntype&0x0e != 0x0e || strx >= strsize {
			continue
		}
		end := bytes.IndexByte(strs[strx:], 0)
		if end < 0 {
			return 0, fmt.Errorf("unterminated symbol name")
		}
		if bytes.Equal(strs[strx:strx+uint64(end)], want) {
			found, value = found+1, le.Uint64(row[8:])
		}
	}
	switch found {
	case 0:
		return 0, fmt.Errorf("symbol %s is not defined", name)
	case 1:
		return m.vmToOffset(value)
	}
	return 0, fmt.Errorf("symbol %s is defined more than once", name)
}

type dylibName struct {
	cmd  uint32
	name string
}

func (m *Image) dylibNames(includeID bool) ([]dylibName, error) {
	var out []dylibName
	s := m.data[m.start:]
	for _, c := range m.commands {
		if slices.Contains(dependencyCommands, c.cmd) || (includeID && c.cmd == lcIDDylib) {
			if c.size < 24 {
				return nil, fmt.Errorf("truncated dylib command")
			}
			noff := int(le.Uint32(s[c.at+8:]))
			if noff < 24 || noff >= c.size {
				return nil, fmt.Errorf("invalid dylib name")
			}
			raw := s[c.at+noff : c.at+c.size]
			end := bytes.IndexByte(raw, 0)
			if end < 0 {
				return nil, fmt.Errorf("invalid dylib name")
			}
			out = append(out, dylibName{c.cmd, string(raw[:end])})
		}
	}
	return out, nil
}

// Dylib is a load command AddDylib writes.
type Dylib struct {
	Path                          string
	Weak                          bool
	Timestamp                     uint32
	CurrentVersion, CompatVersion uint32
}

// AddDylib appends LC_LOAD_DYLIB (or the weak one) in the zero padding after the load commands. It gives the new file
// and the range that changed besides the two counts in the header; the signature is left for signing to replace.
func AddDylib(data []byte, d Dylib) (out []byte, from, to int, err error) {
	if len(d.Path) == 0 || d.Path[0] != '/' || bytes.IndexByte([]byte(d.Path), 0) >= 0 {
		return nil, 0, 0, fmt.Errorf("dylib path must be absolute")
	}
	m, err := ParseImage(data)
	if err != nil {
		return nil, 0, 0, err
	}
	all, err := m.dylibNames(true)
	if err != nil {
		return nil, 0, 0, err
	}
	for _, n := range all {
		if n.name == d.Path {
			return nil, 0, 0, fmt.Errorf("%s is already referenced", d.Path)
		}
	}
	before, _ := m.dylibNames(false)
	size := (24 + len(d.Path) + 1 + 7) &^ 7
	end, first, s := m.headerEnd, m.firstContent(), m.start
	if end+size > first {
		return nil, 0, 0, fmt.Errorf("header padding too small: %d bytes free, %d needed", first-end, size)
	}
	for _, c := range data[s+end : s+end+size] {
		if c != 0 {
			return nil, 0, 0, fmt.Errorf("header padding is not zero")
		}
	}
	cmd := uint32(lcLoadDylib)
	if d.Weak {
		cmd = lcLoadWeak
	}
	out = slices.Clone(data)
	c := out[s+end : s+end+size]
	for i, v := range []uint32{cmd, uint32(size), 24, d.Timestamp, d.CurrentVersion, d.CompatVersion} {
		le.PutUint32(c[4*i:], v)
	}
	copy(c[24:], d.Path)
	le.PutUint32(out[s+16:], le.Uint32(data[s+16:])+1)
	le.PutUint32(out[s+20:], le.Uint32(data[s+20:])+uint32(size))
	again, err := ParseImage(out)
	if err != nil {
		return nil, 0, 0, err
	}
	after, err := again.dylibNames(false)
	if err != nil || !slices.Equal(after, append(before, dylibName{cmd, d.Path})) {
		return nil, 0, 0, fmt.Errorf("dependency order not preserved")
	}
	return out, s + end, s + end + size, nil
}

// SetInstallName rewrites the x86_64 image's LC_ID_DYLIB path to NEWPATH, shifting subsequent load commands
// into zero header padding when the name grows (or zero-filling vacated tail padding when it shrinks).
// Returns the modified binary, header sizeofcmds offset, and the load-command range [from, to) that changed.
func SetInstallName(data []byte, newPath string) (out []byte, sizeOff, from, to int, err error) {
	if len(newPath) == 0 || newPath[0] != '/' || bytes.IndexByte([]byte(newPath), 0) >= 0 {
		return nil, 0, 0, 0, fmt.Errorf("install name must be an absolute path")
	}
	m, err := ParseImage(data)
	if err != nil {
		return nil, 0, 0, 0, err
	}
	beforeDeps, err := m.dylibNames(false)
	if err != nil {
		return nil, 0, 0, 0, err
	}
	var idCmd *loadCommand
	for i := range m.commands {
		if m.commands[i].cmd == lcIDDylib {
			if idCmd != nil {
				return nil, 0, 0, 0, fmt.Errorf("expected a single LC_ID_DYLIB")
			}
			idCmd = &m.commands[i]
		}
	}
	if idCmd == nil || idCmd.size < 24 {
		return nil, 0, 0, 0, fmt.Errorf("expected a single LC_ID_DYLIB")
	}
	s := m.start
	if noff := int(le.Uint32(data[s+idCmd.at+8:])); noff != 24 {
		return nil, 0, 0, 0, fmt.Errorf("unexpected LC_ID_DYLIB name offset %d", noff)
	}
	newSize := (24 + len(newPath) + 1 + 7) &^ 7
	delta := newSize - idCmd.size
	if delta > 0 {
		if m.headerEnd+delta > m.firstContent() {
			return nil, 0, 0, 0, fmt.Errorf("header padding too small: %d bytes free, %d needed", m.firstContent()-m.headerEnd, delta)
		}
		for _, b := range data[s+m.headerEnd : s+m.headerEnd+delta] {
			if b != 0 {
				return nil, 0, 0, 0, fmt.Errorf("header padding is not zero")
			}
		}
	}
	out = slices.Clone(data)
	// Write updated LC_ID_DYLIB preserving timestamp, current_version, compat_version (bytes 8..24).
	newCmd := make([]byte, newSize)
	copy(newCmd[:24], data[s+idCmd.at:s+idCmd.at+24])
	le.PutUint32(newCmd[4:], uint32(newSize))
	copy(newCmd[24:], newPath)
	copy(out[s+idCmd.at:], newCmd)
	// Shift all load commands after LC_ID_DYLIB by delta.
	tailSrc := data[s+idCmd.at+idCmd.size : s+m.headerEnd]
	copy(out[s+idCmd.at+newSize:], tailSrc)
	if delta < 0 {
		clear(out[s+m.headerEnd+delta : s+m.headerEnd])
	}
	le.PutUint32(out[s+20:], uint32(int(le.Uint32(data[s+20:]))+delta))

	again, err := ParseImage(out)
	if err != nil {
		return nil, 0, 0, 0, err
	}
	afterDeps, err := again.dylibNames(false)
	if err != nil || !slices.Equal(afterDeps, beforeDeps) {
		return nil, 0, 0, 0, fmt.Errorf("dependency order not preserved")
	}
	allAfter, err := again.dylibNames(true)
	if err != nil || !slices.Contains(allAfter, dylibName{lcIDDylib, newPath}) {
		return nil, 0, 0, 0, fmt.Errorf("updated LC_ID_DYLIB not found")
	}
	spanEnd := max(m.headerEnd, m.headerEnd+delta)
	return out, s + 20, s + idCmd.at, s + spanEnd, nil
}

// WeakenDylib converts a single LC_LOAD_DYLIB for PATH in the x86_64 slice to LC_LOAD_WEAK_DYLIB.
func WeakenDylib(data []byte, path string) (out []byte, at int, err error) {
	if len(path) == 0 || path[0] != '/' || bytes.IndexByte([]byte(path), 0) >= 0 {
		return nil, 0, fmt.Errorf("dylib path must be absolute")
	}
	m, err := ParseImage(data)
	if err != nil {
		return nil, 0, err
	}
	s := m.start
	hits := 0
	hitAt := 0
	for _, c := range m.commands {
		if c.cmd != lcLoadDylib {
			continue
		}
		if c.size < 24 {
			continue
		}
		noff := int(le.Uint32(data[s+c.at+8:]))
		if noff < 24 || noff >= c.size {
			continue
		}
		raw := data[s+c.at+noff : s+c.at+c.size]
		end := bytes.IndexByte(raw, 0)
		if end >= 0 && string(raw[:end]) == path {
			hits++
			hitAt = s + c.at
		}
	}
	if hits != 1 {
		return nil, 0, fmt.Errorf("expected one LC_LOAD_DYLIB for %s, found %d", path, hits)
	}
	out = slices.Clone(data)
	le.PutUint32(out[hitAt:], lcLoadWeak)
	if _, err := ParseImage(out); err != nil {
		return nil, 0, err
	}
	return out, hitAt, nil
}

// SetInfoPlist replaces the __TEXT,__info_plist section in every 64-bit Mach-O slice (thin or universal)
// with XML, padding remaining section bytes with newlines to keep section sizes and layout unchanged.
func SetInfoPlist(data []byte, xml string) (out []byte, ranges [][2]int, err error) {
	if xml == "" || (!strings.HasPrefix(xml, "<?xml") && !strings.HasPrefix(xml, "<!DOCTYPE") && !strings.HasPrefix(xml, "<plist")) {
		return nil, nil, fmt.Errorf("info plist must be XML plist text")
	}
	sliceList, err := allSlices(data)
	if err != nil {
		return nil, nil, err
	}
	out = slices.Clone(data)
	for _, sb := range sliceList {
		m, err := parseSlice(out, sb.start, sb.length)
		if err != nil {
			return nil, nil, err
		}
		off, size, err := m.Section("__TEXT", "__info_plist")
		if err != nil {
			return nil, nil, err
		}
		if len(xml) > size {
			return nil, nil, fmt.Errorf("info plist of %d bytes does not fit in __TEXT,__info_plist (%d bytes)", len(xml), size)
		}
		copy(out[off:], xml)
		for i := len(xml); i < size; i++ {
			out[off+i] = '\n'
		}
		ranges = append(ranges, [2]int{off, off + size})
	}
	return out, ranges, nil
}
