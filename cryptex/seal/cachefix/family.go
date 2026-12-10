// Package cachefix plans and makes the repairs of the x86_64 dyld shared cache that golden-gate-userspace builds into
// the OS cryptex, and checks the Swift metadata of a cache family. It reads and writes cache files only; nothing here
// needs root. Each planner is the recipe's Python module of the same name (patches/golden-gate-userspace/src), which
// stays the reference: the same sites, the same bytes, the same refusals in the same words.
package cachefix

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
)

// Stem is the name of the x86_64 cache family's main file.
const Stem = "dyld_shared_cache_x86_64"

var le = binary.LittleEndian

// Edit is one change of a cache file: AFTER over BEFORE at OFFSET.
type Edit struct {
	Offset int64
	Before []byte
	After  []byte
	Reason string
}

// Plan is the edits of a family by file name, the files in the order a planner first named them.
type Plan struct {
	names []string
	edits map[string][]Edit
}

// Add appends edits of file NAME; with none the file is still listed. The plan keeps its own copy of the bytes: a
// planner's are those of a mapped file, which is closed before the plan is used.
func (p *Plan) Add(name string, e ...Edit) {
	e = slices.Clone(e)
	for i := range e {
		e[i].Before, e[i].After = bytes.Clone(e[i].Before), bytes.Clone(e[i].After)
	}
	if p.edits == nil {
		p.edits = map[string][]Edit{}
	}
	if _, ok := p.edits[name]; !ok {
		p.names = append(p.names, name)
	}
	p.edits[name] = append(p.edits[name], e...)
}

// Merge appends every edit of Q, file by file in Q's order.
func (p *Plan) Merge(q *Plan) {
	for _, n := range q.Names() {
		p.Add(n, q.edits[n]...)
	}
}

// Names are the files of the plan in their order.
func (p *Plan) Names() []string {
	if p == nil {
		return nil
	}
	return p.names
}

// Has says whether the plan lists file NAME.
func (p *Plan) Has(name string) bool { _, ok := p.edits[name]; return ok }

// Edits are the edits of file NAME.
func (p *Plan) Edits(name string) []Edit { return p.edits[name] }

// file is one cache file, mapped read-only.
type file struct {
	name string
	data []byte
}

func mapFile(path string) (*file, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	m := &file{name: filepath.Base(path)}
	if st.Size() == 0 {
		return m, nil
	}
	if m.data, err = syscall.Mmap(int(f.Fd()), 0, int(st.Size()), syscall.PROT_READ, syscall.MAP_PRIVATE); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return m, nil
}

func (f *file) close() {
	if f.data != nil {
		syscall.Munmap(f.data)
		f.data = nil
	}
}

func (f *file) at(off, n uint64) []byte {
	if off > uint64(len(f.data)) || n > uint64(len(f.data))-off {
		if off > uint64(len(f.data)) {
			return nil
		}
		return f.data[off:]
	}
	return f.data[off : off+n]
}

// familyFiles are the files of the family STEM in DIR that hold mappings: no link, no .map, .atlas or .symbols.
func familyFiles(dir, stem string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		n := e.Name()
		if !strings.HasPrefix(n, stem) || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		if ext := filepath.Ext(n); ext == ".map" || ext == ".atlas" || ext == ".symbols" {
			continue
		}
		names = append(names, n)
	}
	sort.Strings(names)
	return names, nil
}

type span struct {
	base, length, offset uint64
	file                 *file
}

// X86 is the x86_64 family of a folder as the code planners read it (legacy_trackpad.py plan_cache_family, with the
// slide info of tools/metal-fixes/lib/dyld_cache.py).
type X86 struct {
	dir    string
	files  []*file
	spans  []span
	slides []span // the mappings with slide info: offset is where the info is
	// slideErr is a table of mappings with slide info that could not be read; only a planner that follows pointers
	// refuses for it, as only its Python reads the table
	slideErr error
}

// OpenX86 maps the x86_64 cache family in DIR.
func OpenX86(dir string) (_ *X86, err error) {
	names, err := familyFiles(dir, Stem)
	if err != nil {
		return nil, err
	}
	x := &X86{dir: dir}
	defer func() {
		if err != nil {
			x.Close()
		}
	}()
	for _, n := range names {
		f, err := mapFile(filepath.Join(dir, n))
		if err != nil {
			return nil, err
		}
		x.files = append(x.files, f)
		head := f.at(0, 512)
		if !bytes.HasPrefix(head, []byte("dyld_v1  x86_64")) || len(head) < 24 {
			return nil, fmt.Errorf("legacy trackpad: unexpected cache file %s", filepath.Join(dir, n))
		}
		off, count := uint64(le.Uint32(head[16:])), uint64(le.Uint32(head[20:]))
		table := f.at(off, count*32)
		if uint64(len(table)) != count*32 {
			return nil, errors.New("legacy trackpad: truncated cache")
		}
		for i := range count {
			row := table[i*32:]
			x.spans = append(x.spans, span{le.Uint64(row), le.Uint64(row[8:]), le.Uint64(row[16:]), f})
		}
		// dyld_cache_header.mappingWithSlideOffset/Count
		if len(head) < 0x140 {
			x.slideErr = errors.New("dyld cache: truncated header")
			continue
		}
		off, count = uint64(le.Uint32(head[0x138:])), uint64(le.Uint32(head[0x13c:]))
		if table = f.at(off, count*56); uint64(len(table)) != count*56 {
			x.slideErr = errors.New("dyld cache: truncated slide info table")
			continue
		}
		for i := range count {
			if row := table[i*56:]; le.Uint64(row[32:]) != 0 {
				x.slides = append(x.slides, span{le.Uint64(row), le.Uint64(row[8:]), le.Uint64(row[24:]), f})
			}
		}
	}
	return x, nil
}

// pointer is the unslid target of the pointer at ADDRESS: slide info v2 of the one mapping with slide info that
// holds it, or the raw value when none or more than one does (dyld_cache.py pointer).
func (x *X86) pointer(address uint64) (uint64, error) {
	b, err := x.read(address, 8)
	if err != nil || x.slideErr != nil {
		return 0, errors.Join(err, x.slideErr)
	}
	raw := le.Uint64(b)
	var found *span
	n := 0
	for i := range x.slides {
		if s := &x.slides[i]; s.base <= address && address+8 <= s.base+s.length {
			found, n = s, n+1
		}
	}
	if n != 1 {
		return raw, nil
	}
	info := found.file.at(found.offset, 40)
	if len(info) < 4 {
		return 0, errors.New("dyld cache: truncated slide info")
	}
	if v := le.Uint32(info); v != 2 {
		return 0, fmt.Errorf("dyld cache: unsupported slide info v%d", v)
	}
	if len(info) < 40 {
		return 0, errors.New("dyld cache: truncated slide info")
	}
	if v := raw &^ le.Uint64(info[24:]); v != 0 {
		return v + le.Uint64(info[32:]), nil
	}
	return 0, nil
}

// Close lets the files go.
func (x *X86) Close() {
	for _, f := range x.files {
		f.close()
	}
}

func (x *X86) locate(address, size uint64) (*file, uint64, error) {
	var found *span
	n := 0
	for i := range x.spans {
		s := &x.spans[i]
		if s.base <= address && address+size <= s.base+s.length {
			found = s
			n++
		}
	}
	if n != 1 {
		return nil, 0, fmt.Errorf("legacy trackpad: ambiguous/unmapped address %#x", address)
	}
	return found.file, found.offset + address - found.base, nil
}

func (x *X86) read(address, size uint64) ([]byte, error) {
	f, off, err := x.locate(address, size)
	if err != nil {
		return nil, err
	}
	b := f.at(off, size)
	if uint64(len(b)) != size {
		return nil, errors.New("legacy trackpad: truncated cache")
	}
	return b, nil
}

// imageTable is the main file's list of images: each address and install path.
func imageTable(main []byte) (addresses []uint64, names [][]byte, err error) {
	if len(main) < 456 {
		return nil, nil, errors.New("truncated cache header")
	}
	off, count := uint64(le.Uint32(main[448:])), uint64(le.Uint32(main[452:]))
	if off > uint64(len(main)) || count*32 > uint64(len(main))-off {
		return nil, nil, errors.New("truncated cache image table")
	}
	for i := range count {
		row := main[off+i*32:]
		at := uint64(le.Uint32(row[24:]))
		var name []byte
		if at < uint64(len(main)) {
			name = main[at:]
		}
		addresses, names = append(addresses, le.Uint64(row)), append(names, name)
	}
	return addresses, names, nil
}

// image is the address of the one cached image with install path IMAGE.
func (x *X86) image(image string) (uint64, error) {
	i := slices.IndexFunc(x.files, func(f *file) bool { return f.name == Stem })
	if i < 0 {
		return 0, fmt.Errorf("%s: no such file", filepath.Join(x.dir, Stem))
	}
	addresses, names, err := imageTable(x.files[i].data)
	if err != nil {
		return 0, err
	}
	want := append([]byte(image), 0)
	var found []uint64
	for k, n := range names {
		if bytes.HasPrefix(n, want) {
			found = append(found, addresses[k])
		}
	}
	if len(found) != 1 {
		return 0, errors.New("expected one cached image: " + image)
	}
	return found[0], nil
}

// site is one checked change by address, before it is placed in a file.
type site struct {
	address uint64
	before  []byte
	after   []byte
	reason  string
}

// plan gives CHECK the one image IMAGE and places the changes it returns in their files.
func (x *X86) plan(image string, check func(address uint64) ([]site, error)) (*Plan, error) {
	address, err := x.image(image)
	if err != nil {
		return nil, err
	}
	sites, err := check(address)
	if err != nil {
		return nil, err
	}
	p := &Plan{}
	for _, s := range sites {
		f, off, err := x.locate(s.address, uint64(len(s.before)))
		if err != nil {
			return nil, err
		}
		p.Add(f.name, Edit{int64(off), s.before, s.after, s.reason})
	}
	return p, nil
}

// layout is image_layout: the end of the load commands, the sections of __TEXT by name and the last LC_UUID's bytes
// (nil without one; audio_no_console.py's image_layout names the image by it).
func (x *X86) layout(base uint64) (headerEnd uint64, sections map[string][2]uint64, uuid []byte, err error) {
	header, err := x.read(base, 32)
	if err != nil {
		return 0, nil, nil, err
	}
	if le.Uint32(header) != 0xfeedfacf || le.Uint32(header[4:]) != 0x1000007 {
		return 0, nil, nil, errors.New("MISSING/unsupported: native x86_64 Mach-O")
	}
	count, size := le.Uint32(header[16:]), uint64(le.Uint32(header[20:]))
	commands, err := x.read(base+32, size)
	if err != nil {
		return 0, nil, nil, err
	}
	sections = map[string][2]uint64{}
	at, text, haveText := uint64(0), uint64(0), false
	for range count {
		if at+8 > size {
			return 0, nil, nil, errors.New("MISSING/unsupported: truncated load commands")
		}
		command, length := le.Uint32(commands[at:]), uint64(le.Uint32(commands[at+4:]))
		if length < 8 || at+length > size {
			return 0, nil, nil, errors.New("MISSING/unsupported: invalid load command")
		}
		if command == 0x1b {
			uuid = commands[at+8 : min(at+24, size)]
		}
		if command == 0x19 && length >= 72 && name16(commands[at+8:at+24]) == "__TEXT" {
			text, haveText = le.Uint64(commands[at+24:]), true
			for i := range uint64(le.Uint32(commands[at+64:])) {
				row := at + 72 + i*80
				if row+80 > at+length {
					return 0, nil, nil, errors.New("MISSING/unsupported: invalid section table")
				}
				sections[name16(commands[row:row+16])] = [2]uint64{le.Uint64(commands[row+32:]), le.Uint64(commands[row+40:])}
			}
		}
		at += length
	}
	if _, ok := sections["__text"]; !haveText || text != base || !ok {
		return 0, nil, nil, errors.New("MISSING/unsupported: __TEXT/__text layout")
	}
	return size + 32, sections, uuid, nil
}

func name16(b []byte) string { return string(bytes.TrimRight(b, "\x00")) }

// Apply writes a file's checked edits; it refuses, before the first write, a file that changed after planning.
func Apply(path string, edits []Edit) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	for _, e := range edits {
		got := make([]byte, len(e.Before))
		if _, err := f.ReadAt(got, e.Offset); err != nil || !bytes.Equal(got, e.Before) {
			return errors.New("legacy trackpad: cache changed after planning")
		}
	}
	for _, e := range edits {
		if _, err := f.WriteAt(e.After, e.Offset); err != nil {
			return err
		}
	}
	return f.Close()
}
