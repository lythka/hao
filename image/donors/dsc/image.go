package dsc

import (
	"bytes"
	"debug/macho"
	"encoding/binary"
	"errors"
	"fmt"
	"sort"
)

// Load commands debug/macho has no name for.
const (
	lcReqDyld          = 0x80000000
	lcLoadWeakDylib    = 0x18 | lcReqDyld
	lcReexportDylib    = 0x1f | lcReqDyld
	lcLoadUpwardDylib  = 0x23 | lcReqDyld
	lcIDDylib          = 0xd
	lcUUID             = 0x1b
	lcDyldInfo         = 0x22
	lcDyldInfoOnly     = 0x22 | lcReqDyld
	lcFunctionStarts   = 0x26
	lcDataInCode       = 0x29
	lcSourceVersion    = 0x2a
	lcBuildVersion     = 0x32
	lcDyldExportsTrie  = 0x33 | lcReqDyld
	lcCodeSignature    = 0x1d
	exportReexport     = 0x08
	exportStubResolver = 0x10
)

func isDylibCommand(cmd uint32) bool {
	return cmd == uint32(macho.LoadCmdDylib) || cmd == lcLoadWeakDylib || cmd == lcReexportDylib || cmd == lcLoadUpwardDylib
}

// section is a section header, with the reserved fields debug/macho's SectionHeader leaves out.
type section struct{ macho.Section64 }

func (s *section) name() string    { return name16(s.Name) }
func (s *section) segment() string { return name16(s.Seg) }
func (s *section) end() uint64     { return s.Addr + s.Size }

// segment is a segment command with its sections; data is set for a segment of the new file.
type segment struct {
	macho.Segment64
	sections []*section
	data     []byte
}

func (s *segment) name() string { return name16(s.Name) }
func (s *segment) end() uint64  { return s.Addr + s.Memsz }

func name16(b [16]byte) string { return string(bytes.TrimRight(b[:], "\x00")) }

func to16(s string) (b [16]byte) {
	copy(b[:], s)
	return b
}

func newSegment(name string, addr, size uint64, prot uint32) *segment {
	return &segment{Segment64: macho.Segment64{Cmd: macho.LoadCmdSegment64, Name: to16(name), Addr: addr, Memsz: size, Maxprot: prot, Prot: prot}}
}

func parseSegment(raw []byte) (*segment, error) {
	s := &segment{}
	r := bytes.NewReader(raw)
	if err := binary.Read(r, le, &s.Segment64); err != nil {
		return nil, errors.New("a segment command is cut short")
	}
	for i := uint32(0); i < s.Nsect; i++ {
		sect := &section{}
		if err := binary.Read(r, le, &sect.Section64); err != nil {
			return nil, errors.New("a segment command is cut short")
		}
		s.sections = append(s.sections, sect)
	}
	return s, nil
}

// pack is the segment's load command with the sections it has now.
func (s *segment) pack() []byte {
	var b bytes.Buffer
	h := s.Segment64
	h.Cmd, h.Len, h.Nsect = macho.LoadCmdSegment64, uint32(72+80*len(s.sections)), uint32(len(s.sections))
	binary.Write(&b, le, &h)
	for _, sect := range s.sections {
		binary.Write(&b, le, &sect.Section64)
	}
	return b.Bytes()
}

// clone is a copy that shares nothing with S.
func (s *segment) clone() *segment {
	n := &segment{Segment64: s.Segment64}
	for _, sect := range s.sections {
		c := *sect
		n.sections = append(n.sections, &c)
	}
	return n
}

type command struct {
	cmd  uint32
	body []byte
}

type dylib struct {
	cmd  uint32
	path string
}

// export is an entry of a library's export trie.
type export struct {
	name     string
	flags    uint64
	value    uint64 // the address from the library's start; of the stub, for a stub with a resolver
	resolver uint64
	ordinal  uint64 // of a re-export: the dependency, counted from 1
	from     string // and its name there
}

// Image is one library of a cache: its load commands, segments, dependencies and exports.
type Image struct {
	Path    string
	Address uint64

	c               *Cache
	cputype         uint32
	filetype, flags uint32
	commands        []command
	segments        []*segment
	dylibs          []dylib
	exported        []export // in the order the trie is read, which decides between two names for one symbol
	haveExports     bool
	byAddress       map[uint64][]string
	addresses       []uint64
	haveAddresses   bool
}

func newImage(c *Cache, address uint64, path string) (*Image, error) {
	head, err := c.read(address, 32)
	if err != nil {
		return nil, err
	}
	if le.Uint32(head) != macho.Magic64 {
		return nil, fmt.Errorf("%s: not a 64-bit Mach-O at %#x", path, address)
	}
	im := &Image{Path: path, Address: address, c: c, cputype: le.Uint32(head[4:]), filetype: le.Uint32(head[12:]), flags: le.Uint32(head[24:])}
	ncmds, size := le.Uint32(head[16:]), le.Uint32(head[20:])
	raw, err := c.read(address+32, uint64(size))
	if err != nil {
		return nil, err
	}
	at := uint64(0)
	for i := uint32(0); i < ncmds; i++ {
		if at+8 > uint64(len(raw)) {
			return nil, fmt.Errorf("%s: the load commands are cut short", path)
		}
		cmd, n := le.Uint32(raw[at:]), uint64(le.Uint32(raw[at+4:]))
		body, ok := part(raw, at, n)
		if !ok || n < 8 {
			return nil, fmt.Errorf("%s: the load commands are cut short", path)
		}
		im.commands = append(im.commands, command{cmd, body})
		switch {
		case cmd == uint32(macho.LoadCmdSegment64):
			seg, err := parseSegment(body)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", path, err)
			}
			im.segments = append(im.segments, seg)
		case isDylibCommand(cmd):
			if len(body) < 12 || uint64(le.Uint32(body[8:])) > uint64(len(body)) {
				return nil, fmt.Errorf("%s: a dependency has no name", path)
			}
			im.dylibs = append(im.dylibs, dylib{cmd, cstr(body[le.Uint32(body[8:]):])})
		}
		at += n
	}
	return im, nil
}

// command is the body of the first load command of KIND, or nil.
func (im *Image) command(kind uint32) []byte {
	for _, c := range im.commands {
		if c.cmd == kind {
			return c.body
		}
	}
	return nil
}

// section is the first section NAME, of SEGMENT when one is given.
func (im *Image) section(name, segment string) *section {
	for _, seg := range im.segments {
		for _, s := range seg.sections {
			if s.name() == name && (segment == "" || s.segment() == segment) {
				return s
			}
		}
	}
	return nil
}

func (im *Image) sections() []*section {
	var out []*section
	for _, seg := range im.segments {
		out = append(out, seg.sections...)
	}
	return out
}

func (im *Image) segmentNamed(name string) *segment {
	for _, s := range im.segments {
		if s.name() == name {
			return s
		}
	}
	return nil
}

// linkedit is SIZE bytes at the linkedit file OFFSET, found through the library's __LINKEDIT segment.
func (im *Image) linkedit(offset, size uint64) ([]byte, error) {
	seg := im.segmentNamed("__LINKEDIT")
	if seg == nil {
		return nil, fmt.Errorf("%s: no __LINKEDIT", im.Path)
	}
	return im.c.read(seg.Addr+offset-seg.Offset, size)
}

// exports are the entries of the library's export trie.
func (im *Image) exports() ([]export, error) {
	if im.haveExports {
		return im.exported, nil
	}
	var off, size uint64
	if body := im.command(lcDyldExportsTrie); body != nil {
		if len(body) < 16 {
			return nil, fmt.Errorf("%s: the export command is cut short", im.Path)
		}
		off, size = uint64(le.Uint32(body[8:])), uint64(le.Uint32(body[12:]))
	} else {
		if body = im.command(lcDyldInfoOnly); body == nil {
			body = im.command(lcDyldInfo)
		}
		if body != nil {
			if len(body) < 48 {
				return nil, fmt.Errorf("%s: the dyld info command is cut short", im.Path)
			}
			off, size = uint64(le.Uint32(body[40:])), uint64(le.Uint32(body[44:]))
		}
	}
	if size != 0 {
		data, err := im.linkedit(off, size)
		if err != nil {
			return nil, err
		}
		if im.exported, err = parseTrie(data); err != nil {
			return nil, fmt.Errorf("%s: %w", im.Path, err)
		}
	}
	im.haveExports = true
	return im.exported, nil
}

// symbolsAt are the names the library exports at each address (a stub's, for one with a resolver), and the addresses in
// order.
func (im *Image) symbolsAt() (map[uint64][]string, []uint64, error) {
	if !im.haveAddresses {
		exports, err := im.exports()
		if err != nil {
			return nil, nil, err
		}
		im.byAddress = map[uint64][]string{}
		for _, e := range exports {
			if e.flags&exportReexport != 0 && e.flags&exportStubResolver == 0 {
				continue
			}
			at := im.Address + e.value
			if e.flags&exportReexport != 0 { // both flags: the Python tool takes the first number of the entry
				at = im.Address + e.ordinal
			}
			if _, ok := im.byAddress[at]; !ok {
				im.addresses = append(im.addresses, at)
			}
			im.byAddress[at] = append(im.byAddress[at], e.name)
		}
		sort.Slice(im.addresses, func(i, j int) bool { return im.addresses[i] < im.addresses[j] })
		im.haveAddresses = true
	}
	return im.byAddress, im.addresses, nil
}
