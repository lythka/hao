package cachefix

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// The Swift metadata references of a cache family (swift_refs.py): every relative pointer of __swift5_types,
// __swift5_proto and __swift5_protos, and every descriptor's name, must land inside the family's mappings. The Swift
// runtime follows the same pointers in every process that loads the image.

type swiftSpan struct {
	start, end int64
	file       *file
	offset     int64
}

type slide struct {
	version   uint32
	mask, add uint64
}

type slideKey struct {
	file  string
	start int64
}

// Family is the mappings of one cache family, main file and subcaches.
type Family struct {
	files  []*file
	spans  []swiftSpan
	slides map[slideKey]slide
	// disjoint says no two mappings overlap
	disjoint bool
	// Images are the family's images in the order of the main file: address and install path.
	Images []Image
}

// Image is one image of a cache.
type Image struct {
	Address int64
	Path    string
}

// OpenFamily maps the family dyld_shared_cache_ARCH in DIR.
func OpenFamily(dir, arch string) (_ *Family, err error) {
	stem := "dyld_shared_cache_" + arch
	names, err := familyFiles(dir, stem)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 || names[0] != stem {
		return nil, fmt.Errorf("%s: no %s", dir, stem)
	}
	f := &Family{slides: map[slideKey]slide{}}
	defer func() {
		if err != nil {
			f.Close()
		}
	}()
	for _, n := range names {
		m, err := mapFile(filepath.Join(dir, n))
		if err != nil {
			return nil, err
		}
		f.files = append(f.files, m)
		head := m.at(0, 0x200)
		if !bytes.HasPrefix(head, []byte("dyld_v1")) || len(head) < 0x140 {
			return nil, fmt.Errorf("%s: not a dyld shared cache", filepath.Join(dir, n))
		}
		off, count := uint64(le.Uint32(head[0x138:])), uint64(le.Uint32(head[0x13c:]))
		table := m.at(off, count*56)
		if uint64(len(table)) != count*56 {
			return nil, fmt.Errorf("%s: truncated mapping table", filepath.Join(dir, n))
		}
		for i := range count {
			row := table[i*56:]
			address, size, at := int64(le.Uint64(row)), int64(le.Uint64(row[8:])), int64(le.Uint64(row[16:]))
			f.spans = append(f.spans, swiftSpan{address, address + size, m, at})
			if le.Uint64(row[32:]) == 0 {
				continue
			}
			info := m.at(le.Uint64(row[24:]), 40)
			if len(info) < 4 {
				return nil, fmt.Errorf("%s: truncated slide info", filepath.Join(dir, n))
			}
			s := slide{version: le.Uint32(info)}
			switch {
			case s.version == 2 && len(info) == 40:
				s.mask, s.add = le.Uint64(info[24:]), le.Uint64(info[32:])
			case (s.version == 3 || s.version == 5) && len(info) >= 24:
				s.add = le.Uint64(info[16:])
			default:
				return nil, fmt.Errorf("%s: slide info v%d not supported", filepath.Join(dir, n), s.version)
			}
			f.slides[slideKey{n, address}] = s
		}
	}
	sort.SliceStable(f.spans, func(i, j int) bool {
		a, b := f.spans[i], f.spans[j]
		if a.start != b.start {
			return a.start < b.start
		}
		if a.end != b.end {
			return a.end < b.end
		}
		return a.file.name < b.file.name
	})
	f.disjoint = true
	for i := 1; i < len(f.spans); i++ {
		f.disjoint = f.disjoint && f.spans[i-1].end <= f.spans[i].start
	}
	main := f.files[0].data
	if len(main) < 0x1c8 {
		return nil, fmt.Errorf("%s: truncated cache header", dir)
	}
	off, count := uint64(le.Uint32(main[0x1c0:])), uint64(le.Uint32(main[0x1c4:]))
	if off > uint64(len(main)) || count*32 > uint64(len(main))-off {
		return nil, fmt.Errorf("%s: truncated image table", dir)
	}
	for i := range count {
		row := main[off+i*32:]
		name := f.files[0].at(uint64(le.Uint32(row[24:])), 1024)
		if k := bytes.IndexByte(name, 0); k >= 0 {
			name = name[:k]
		}
		f.Images = append(f.Images, Image{int64(le.Uint64(row)), string(name)})
	}
	return f, nil
}

// Close lets the files go.
func (f *Family) Close() {
	for _, m := range f.files {
		m.close()
	}
}

// locate is the first mapping, in their order, that holds ADDRESS.
func (f *Family) locate(address int64) *swiftSpan {
	if f.disjoint { // the usual family: no two mappings overlap, so a search by end is exact
		i := sort.Search(len(f.spans), func(i int) bool { return f.spans[i].end > address })
		if i < len(f.spans) && f.spans[i].start <= address {
			return &f.spans[i]
		}
		return nil
	}
	for i := range f.spans {
		if s := &f.spans[i]; s.start <= address && address < s.end {
			return s
		}
	}
	return nil
}

func (f *Family) mapped(address, size int64) bool {
	s := f.locate(address)
	return s != nil && address+size <= s.end
}

func (f *Family) read(address, size int64) ([]byte, error) {
	s := f.locate(address)
	if s == nil || address+size > s.end {
		return nil, fmt.Errorf("%s", pyHex(address))
	}
	b := s.file.at(uint64(s.offset+address-s.start), uint64(size))
	if int64(len(b)) != size {
		return nil, fmt.Errorf("%s: the file ends inside its mapping", pyHex(address))
	}
	return b, nil
}

func pyHex(v int64) string {
	if v < 0 {
		return fmt.Sprintf("-%#x", uint64(-v))
	}
	return fmt.Sprintf("%#x", uint64(v))
}

func (f *Family) i32(address int64) (int64, error) {
	b, err := f.read(address, 4)
	if err != nil {
		return 0, err
	}
	return i32(b), nil
}

func (f *Family) u32(address int64) (uint32, error) {
	b, err := f.read(address, 4)
	if err != nil {
		return 0, err
	}
	return le.Uint32(b), nil
}

// pointer is the unslid target of the pointer at ADDRESS (slide info v2, v3 or v5); ok false when it is unmapped.
func (f *Family) pointer(address int64) (value int64, ok bool) {
	s := f.locate(address)
	if s == nil || address+8 > s.end {
		return 0, false
	}
	b := s.file.at(uint64(s.offset+address-s.start), 8)
	if len(b) != 8 {
		return 0, false
	}
	raw := le.Uint64(b)
	if raw == 0 {
		return 0, true
	}
	info, known := f.slides[slideKey{s.file.name, s.start}]
	if !known {
		info = slide{version: 2}
	}
	switch info.version {
	case 2:
		if v := raw &^ info.mask; v != 0 {
			return int64(v + info.add), true
		}
		return 0, true
	case 3:
		if raw>>63 != 0 {
			return int64(info.add + raw&0xFFFFFFFF), true
		}
		return int64(raw&0x7FFFFFFFFFF | (raw>>43&0xFF)<<56), true
	}
	return int64(info.add + raw&0x3FFFFFFFF), true // v5: an offset from the cache's base
}

// cstring says ADDRESS starts a NUL-terminated string inside one mapping.
func (f *Family) cstring(address int64) bool {
	s := f.locate(address)
	if s == nil {
		return false
	}
	b, err := f.read(address, min(4096, s.end-address))
	return err == nil && bytes.IndexByte(b, 0) >= 0
}

type swiftSection struct {
	name            string
	address, length int64
}

var swiftSections = []string{"__swift5_types", "__swift5_proto", "__swift5_protos"}

// sections are the Swift sections of the image at HEADER, in the order of its load commands.
func (f *Family) sections(header int64) ([]swiftSection, error) {
	head, err := f.read(header, 24)
	if err != nil {
		return nil, err
	}
	if le.Uint32(head) != 0xFEEDFACF {
		return nil, fmt.Errorf("%s: not a 64-bit Mach-O", pyHex(header))
	}
	ncmds, size := le.Uint32(head[16:]), int64(le.Uint32(head[20:]))
	commands, err := f.read(header+32, size)
	if err != nil {
		return nil, err
	}
	var out []swiftSection
	at := int64(0)
	for range ncmds {
		if at+8 > size {
			return nil, fmt.Errorf("%s: truncated load commands", pyHex(header))
		}
		cmd, length := le.Uint32(commands[at:]), int64(le.Uint32(commands[at+4:]))
		if cmd == 0x19 && at+72 <= size {
			for i := range int64(le.Uint32(commands[at+64:])) {
				sect := at + 72 + i*80
				if sect+80 > size {
					return nil, fmt.Errorf("%s: truncated section table", pyHex(header))
				}
				name := name16(commands[sect : sect+16])
				if name16(commands[sect+16:sect+32]) == "__TEXT" && (name == swiftSections[0] || name == swiftSections[1] || name == swiftSections[2]) {
					out = append(out, swiftSection{name, int64(le.Uint64(commands[sect+32:])), int64(le.Uint64(commands[sect+40:]))})
				}
			}
		}
		at += length
	}
	return out, nil
}

// relative resolves the 32-bit relative pointer at ADDRESS; PROBLEM is empty when it lands in the family.
func (f *Family) relative(address int64, indirectable bool) (target int64, problem string, err error) {
	offset, err := f.i32(address)
	if err != nil {
		return 0, "", err
	}
	indirect := indirectable && offset&1 != 0
	if indirectable {
		offset &^= 1
	}
	target = address + offset
	need := int64(1)
	if indirect {
		need = 8
	}
	if !f.mapped(target, need) {
		return target, fmt.Sprintf("target %s unmapped", pyHex(target)), nil
	}
	if indirect {
		value, _ := f.pointer(target)
		if value == 0 {
			return 0, "", nil // a weak reference, resolved when the program runs
		}
		if !f.mapped(value, 1) {
			return value, fmt.Sprintf("indirect %s -> %s unmapped", pyHex(target), pyHex(value)), nil
		}
		return value, "", nil
	}
	return target, "", nil
}

// context checks a type or protocol context descriptor: its flags and its name.
func (f *Family) context(descriptor int64, issues *[]string, where string) error {
	if !f.mapped(descriptor, 12) {
		*issues = append(*issues, fmt.Sprintf("%s: descriptor %s unmapped", where, pyHex(descriptor)))
		return nil
	}
	flags, err := f.u32(descriptor)
	if err != nil {
		return err
	}
	kind := flags & 0x1F
	if kind != 3 && kind != 4 && kind != 16 && kind != 17 && kind != 18 { // protocol, opaque type, class, struct, enum
		*issues = append(*issues, fmt.Sprintf("%s: descriptor %s has kind %d (flags %#x)", where, pyHex(descriptor), kind, flags))
		return nil
	}
	if kind == 4 {
		return nil // an opaque type descriptor has no name
	}
	name, problem, err := f.relative(descriptor+8, false)
	if err != nil {
		return err
	}
	if problem != "" {
		*issues = append(*issues, fmt.Sprintf("%s: descriptor %s name %s", where, pyHex(descriptor), problem))
	} else if !f.cstring(name) {
		*issues = append(*issues, fmt.Sprintf("%s: descriptor %s name %s not terminated in its mapping", where, pyHex(descriptor), pyHex(name)))
	}
	return nil
}

// Totals counts the entries of the three Swift sections.
type Totals struct{ Types, Proto, Protos int64 }

func (f *Family) checkImage(header int64, path string, totals *Totals, issues *[]string) error {
	sections, err := f.sections(header)
	if err != nil {
		return err
	}
	say := func(format string, a ...any) { *issues = append(*issues, fmt.Sprintf(format, a...)) }
	for _, s := range sections {
		if !f.mapped(s.address, max(s.length, 1)) {
			say("%s: %s %s+%s unmapped", path, s.name, pyHex(s.address), pyHex(s.length))
			continue
		}
		for entry := s.address; entry < s.address+s.length-s.length%4; entry += 4 {
			where := fmt.Sprintf("%s %s[%d]", path, s.name, (entry-s.address)/4)
			switch s.name {
			case "__swift5_types":
				totals.Types++
				raw, err := f.i32(entry)
				if err != nil {
					return err
				}
				kind, target := raw&3, entry+raw&^3
				if kind == 1 {
					if !f.mapped(target, 8) {
						say("%s: indirect slot %s unmapped", where, pyHex(target))
						continue
					}
					if target, _ = f.pointer(target); target == 0 {
						continue
					}
				}
				if kind > 1 {
					say("%s: reference kind %d", where, kind)
					continue
				}
				if err := f.context(target, issues, where); err != nil {
					return err
				}
			case "__swift5_protos":
				totals.Protos++
				target, problem, err := f.relative(entry, true)
				if err != nil {
					return err
				}
				if problem != "" {
					say("%s: %s", where, problem)
				} else if target != 0 {
					if err := f.context(target, issues, where); err != nil {
						return err
					}
				}
			default:
				totals.Proto++
				if err := f.checkConformance(entry, where, issues); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (f *Family) checkConformance(entry int64, where string, issues *[]string) error {
	say := func(format string, a ...any) { *issues = append(*issues, fmt.Sprintf(format, a...)) }
	record, problem, err := f.relative(entry, true)
	if err != nil {
		return err
	}
	if problem != "" {
		say("%s: %s", where, problem)
		return nil
	}
	if !f.mapped(record, 16) {
		say("%s: conformance %s unmapped", where, pyHex(record))
		return nil
	}
	flags, err := f.u32(record + 12)
	if err != nil {
		return err
	}
	protocol, problem, err := f.relative(record, true)
	if err != nil {
		return err
	}
	if problem != "" {
		say("%s: conformance %s protocol %s", where, pyHex(record), problem)
	} else if protocol != 0 {
		if err := f.context(protocol, issues, where+" protocol"); err != nil {
			return err
		}
	}
	table, err := f.i32(record + 8)
	if err != nil {
		return err
	}
	if table != 0 {
		slot := record + 8 + table
		if !f.mapped(slot, 8) {
			say("%s: conformance %s witness table %s unmapped", where, pyHex(record), pyHex(slot))
		} else if names, _ := f.pointer(slot); names != record {
			say("%s: conformance %s witness table %s names %s", where, pyHex(record), pyHex(slot), pyHex(names))
		}
	}
	kind := flags >> 3 & 7
	target, problem, err := f.relative(record+4, false)
	if err != nil {
		return err
	}
	if problem != "" {
		say("%s: conformance %s type %s", where, pyHex(record), problem)
		return nil
	}
	switch kind {
	case 0:
		return f.context(target, issues, where+" type")
	case 1:
		if !f.mapped(target, 8) {
			say("%s: conformance %s type slot %s unmapped", where, pyHex(record), pyHex(target))
		} else if value, _ := f.pointer(target); value != 0 {
			return f.context(value, issues, where+" type")
		}
	case 2:
		if !f.cstring(target) {
			say("%s: conformance %s ObjC name %s bad", where, pyHex(record), pyHex(target))
		}
	case 3:
		if !f.mapped(target, 8) {
			say("%s: conformance %s ObjC class slot %s unmapped", where, pyHex(record), pyHex(target))
		}
	default:
		say("%s: conformance %s type reference kind %d", where, pyHex(record), kind)
	}
	return nil
}

// VerifySwift checks every Swift metadata reference of the family ARCH in DIR: the number of images, the entries
// counted, and what is wrong.
func VerifySwift(dir, arch string) (images int, totals Totals, issues []string, err error) {
	f, err := OpenFamily(dir, arch)
	if err != nil {
		return 0, totals, nil, err
	}
	defer f.Close()
	for _, im := range f.Images {
		if err := f.checkImage(im.Address, im.Path, &totals, &issues); err != nil {
			return 0, totals, nil, err
		}
	}
	return len(f.Images), totals, issues, nil
}

// ImagePaths are the install paths of the x86_64 family's images in DIR.
func ImagePaths(dir string) ([]string, error) {
	f, err := OpenFamily(dir, "x86_64")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := make([]string, len(f.Images))
	for i, im := range f.Images {
		out[i] = im.Path
	}
	return out, nil
}

// step is one context of a descriptor's path: its kind and, where the kind has one, its name.
type step struct {
	kind  uint32
	name  []byte
	named bool
}

// contextPath is the kind and name of a descriptor and each parent, innermost first; nil when it cannot be read to
// its module.
func (f *Family) contextPath(descriptor int64) ([]step, error) {
	var path []step
	seen := map[int64]bool{}
	for descriptor != 0 && !seen[descriptor] && len(path) < 32 {
		seen[descriptor] = true
		if !f.mapped(descriptor, 12) {
			return nil, nil
		}
		flags, err := f.u32(descriptor)
		if err != nil {
			return nil, err
		}
		st := step{kind: flags & 0x1F}
		if k := st.kind; k == 0 || k == 3 || k == 16 || k == 17 || k == 18 {
			target, problem, err := f.relative(descriptor+8, false)
			if err != nil {
				return nil, err
			}
			if problem != "" || !f.cstring(target) {
				return nil, nil
			}
			b, err := f.read(target, min(4096, f.locate(target).end-target))
			if err != nil {
				return nil, err
			}
			st.name, st.named = b[:bytes.IndexByte(b, 0)], true
		}
		path = append(path, st)
		if st.kind == 0 {
			return path, nil
		}
		var problem string
		var err2 error
		if descriptor, problem, err2 = f.relative(descriptor+4, true); err2 != nil {
			return nil, err2
		} else if problem != "" {
			return nil, nil
		}
	}
	return nil, nil
}

func pathKey(path []step) string {
	var b strings.Builder
	for _, s := range path {
		fmt.Fprintf(&b, "%d %t %q;", s.kind, s.named, s.name)
	}
	return b.String()
}

// pyPath writes a path as Python prints the reference's tuple of (kind, name).
func pyPath(path []step) string {
	if path == nil {
		return "None"
	}
	var parts []string
	for _, s := range path {
		name := "None"
		if s.named {
			name = "b'" + strings.Trim(strconv.QuoteToASCII(string(s.name)), `"`) + "'"
		}
		parts = append(parts, fmt.Sprintf("(%d, %s)", s.kind, name))
	}
	if len(parts) == 1 {
		return "(" + parts[0] + ",)"
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

// dotted is a path's names from the module inwards, joined by dots.
func dotted(path []step) string {
	var names []string
	for i := len(path) - 1; i >= 0; i-- {
		if len(path[i].name) > 0 {
			names = append(names, string(path[i].name))
		}
	}
	return strings.Join(names, ".")
}

type conformance struct {
	record int64
	flags  uint32
}

// conformances are the records of an image's __swift5_proto, in the section's order.
func (f *Family) conformances(header int64) ([]conformance, error) {
	sections, err := f.sections(header)
	if err != nil {
		return nil, err
	}
	var address, length int64
	for _, s := range sections { // the last section of a name counts, as in a dictionary
		if s.name == "__swift5_proto" {
			address, length = s.address, s.length
		}
	}
	var out []conformance
	for entry := address; entry < address+length-length%4; entry += 4 {
		record, problem, err := f.relative(entry, true)
		if err != nil || problem != "" || !f.mapped(record, 16) {
			return nil, fmt.Errorf("%s: conformance record unreadable", pyHex(entry))
		}
		flags, err := f.u32(record + 12)
		if err != nil {
			return nil, err
		}
		out = append(out, conformance{record, flags})
	}
	return out, nil
}

// conformanceType is the type descriptor a direct or indirect conformance names; ok false for an ObjC class.
func (f *Family) conformanceType(c conformance) (int64, bool, error) {
	target, _, err := f.relative(c.record+4, false)
	if err != nil {
		return 0, false, err
	}
	switch c.flags >> 3 & 7 {
	case 0:
		return target, true, nil
	case 1:
		if f.mapped(target, 8) {
			v, _ := f.pointer(target)
			return v, true, nil
		}
	}
	return 0, false, nil
}

// typeDescriptors are the descriptors of the image's __swift5_types by their context path.
func (f *Family) typeDescriptors(header int64) (map[string][]int64, error) {
	sections, err := f.sections(header)
	if err != nil {
		return nil, err
	}
	var address, length int64
	for _, s := range sections {
		if s.name == "__swift5_types" {
			address, length = s.address, s.length
		}
	}
	out := map[string][]int64{}
	for entry := address; entry < address+length-length%4; entry += 4 {
		raw, err := f.i32(entry)
		if err != nil {
			return nil, err
		}
		target := entry + raw&^3
		if raw&3 == 1 {
			if !f.mapped(target, 8) {
				continue
			}
			target, _ = f.pointer(target)
		} else if raw&3 != 0 {
			continue
		}
		if target == 0 {
			continue
		}
		path, err := f.contextPath(target)
		if err != nil {
			return nil, err
		}
		if path != nil {
			out[pathKey(path)] = append(out[pathKey(path)], target)
		}
	}
	return out, nil
}

// PlanSwift is the edits that point the broken x86_64 conformance type references of DIR's family at their
// descriptors. Apple's x86_64 cache leaves some direct references unadjusted; the arm64e cache of the same build, in
// REFERENCE (DIR when empty), names the type each conformance means. A reference that does not match exactly one of
// the image's own x86_64 descriptors by its full context path is refused.
func PlanSwift(dir, reference string) (*Plan, error) {
	if reference == "" {
		reference = dir
	}
	x86, err := OpenFamily(dir, "x86_64")
	if err != nil {
		return nil, err
	}
	defer x86.Close()
	arm, err := OpenFamily(reference, "arm64e")
	if err != nil {
		return nil, err
	}
	defer arm.Close()
	armImages := map[string]int64{}
	for _, im := range arm.Images {
		armImages[im.Path] = im.Address
	}
	plan := &Plan{}
	unsupported := func(format string, a ...any) error {
		return errors.New("MISSING/unsupported: " + fmt.Sprintf(format, a...))
	}
	for _, im := range x86.Images {
		records, err := x86.conformances(im.Address)
		if err != nil {
			return nil, err
		}
		var broken []int
		for i, c := range records {
			if c.flags>>3&7 != 0 {
				continue
			}
			target, _, err := x86.conformanceType(c)
			if err != nil {
				return nil, err
			}
			var issues []string
			if err := x86.context(target, &issues, im.Path); err != nil {
				return nil, err
			}
			if len(issues) > 0 {
				broken = append(broken, i)
			}
		}
		if len(broken) == 0 {
			continue
		}
		header, ok := armImages[im.Path]
		if !ok {
			return nil, unsupported("%s has no arm64e counterpart", im.Path)
		}
		references, err := arm.conformances(header)
		if err != nil {
			return nil, err
		}
		if len(references) != len(records) {
			return nil, unsupported("%s conformance counts differ (%d x86_64, %d arm64e)", im.Path, len(records), len(references))
		}
		candidates, err := x86.typeDescriptors(im.Address)
		if err != nil {
			return nil, err
		}
		for _, i := range broken {
			c, r := records[i], references[i]
			protocol, err := protocolPath(x86, c)
			if err != nil {
				return nil, err
			}
			armProtocol, err := protocolPath(arm, r)
			if err != nil {
				return nil, err
			}
			if r.flags != c.flags || protocol == nil || pathKey(protocol) != pathKey(armProtocol) || armProtocol == nil {
				return nil, unsupported("%s conformance %d differs from arm64e", im.Path, i)
			}
			var wanted []step
			if target, ok, err := arm.conformanceType(r); err != nil {
				return nil, err
			} else if ok {
				if wanted, err = arm.contextPath(target); err != nil {
					return nil, err
				}
			}
			var matches []int64
			if wanted != nil {
				matches = candidates[pathKey(wanted)]
			}
			if len(matches) != 1 {
				return nil, unsupported("%s conformance %d: %d x86_64 descriptors match %s", im.Path, i, len(matches), pyPath(wanted))
			}
			field := c.record + 4
			s := x86.locate(field)
			before, err := x86.read(field, 4)
			if err != nil {
				return nil, err
			}
			after, err := packI32(matches[0] - field)
			if err != nil {
				return nil, err
			}
			leaf := im.Path[strings.LastIndexByte(im.Path, '/')+1:]
			plan.Add(s.file.name, Edit{s.offset + field - s.start, before, after,
				fmt.Sprintf("%s %s: %s type reference", leaf, dotted(wanted), dotted(protocol))})
		}
	}
	return plan, nil
}

func protocolPath(f *Family, c conformance) ([]step, error) {
	target, _, err := f.relative(c.record, true)
	if err != nil {
		return nil, err
	}
	return f.contextPath(target)
}
