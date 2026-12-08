package dsc

import (
	"context"
	"crypto/sha256"
	"debug/macho"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
)

const (
	pageSize       = 0x1000
	cpuX8664       = 0x01000007
	mhDylibInCache = 0x80000000
	sgReadOnly     = 0x10
	sZerofill      = 0x1
	sCstrings      = 0x2
	sSymbolStubs   = 0x8
	indirectAbs    = 0x40000000
	nSect, nExt    = 0xe, 0x1
	nAbs           = 0x2
	protRead       = 1
	protWrite      = 2
	protExecute    = 4

	// method_list_t flags (objc4): relative entries; selectors as offsets from the cache's selector base; uniqued and
	// sorted; and, in macOS 27 caches, method types as offsets from the selector base too.
	methodListRelative        = 0x80000000
	methodListDirectSelectors = 0x40000000
	methodListDirectTypes     = 0x20000000
	methodListFixedUp         = 0x3
	// objc_image_info flags cleared: dyld categories optimized (0), optimized by dyld (3), optimized by the dyld closure
	// (7). With bit 0 left set libobjc skips the library's categories when it is loaded at launch: it takes them for
	// attached by the cache builder.
	imageInfoClear = 1<<0 | 1<<3 | 1<<7
	// protocol_t flags the cache builder sets on its one copy of a protocol: fixed up (30, 31), canonical (29).
	protocolClear = 0xe0000000

	emptyCache = "__objc_empty_cache"
	gotSegment = "__CACHE_GOT"
)

var stringSections = []string{"__objc_methname", "__objc_classname", "__objc_methtype", "__cstring"}

// informational are section headers dyld, libobjc, the unwinder and the crash reporter never look up: their bytes are
// reached through code and pointers. They are dropped in this order when the load commands would not fit. The
// Objective-C string sections are not among them: libobjc reads __objc_methname by name.
var informational = [][2]string{{"__TEXT", "__const"}, {"__TEXT", "__cstring"}, {"__DATA_CONST", "__const"}}

func pageDown(v uint64) uint64 { return v &^ (pageSize - 1) }
func pageUp(v uint64) uint64   { return (v + pageSize - 1) &^ (pageSize - 1) }

// Unsupported is a library the cut refuses: something in it cannot be rebuilt outside the cache.
type Unsupported struct{ Problems string }

func (e *Unsupported) Error() string { return e.Problems }

func refuse(format string, a ...any) error { return &Unsupported{fmt.Sprintf(format, a...)} }

// Options say how a library is cut.
type Options struct {
	// InstallName is the name the file gets; empty: the library's path.
	InstallName string
	// Form is which bytes are written; the zero value is the right one.
	Form Form
}

// Form says how the symbol table of a cut library is written. The code, the data, the fixups and the exports are the
// same in every form; so is what dyld and libobjc do with the file.
type Form int

const (
	// Right: the symbols name their sections by the numbers the file has, and their names start on an 8-byte line.
	Right Form = iota
	// AsRevision9 is the form of the Python tool at its ninth revision (src/host-tools/cache-dylib), which the row
	// tahoe_kc_builder pins. When section headers were dropped for room, its symbols still name sections by the numbers
	// from before: nm and crash reports then give a symbol the wrong section, and llvm-objdump refuses a file in which
	// such a number is greater than the number of sections. dyld does not read them.
	AsRevision9
	// AsRevision3 is the form of the Python tool at its third revision (src/host-tools/tahoe-donors/cache-dylib), which
	// the row tahoe_native_donors pins for CoreWiFi: as AsRevision9, and the symbols' names follow the indirect symbols
	// at once. dyld_info refuses such names when the indirect symbols are an odd number; dyld loads the file.
	AsRevision3
)

// fixup is what dyld does with one pointer of the new file: slide it, or bind it to a dependency's symbol.
type fixup struct {
	bind    bool
	target  uint64 // rebase
	ordinal int    // bind: the dependency, counted from 1
	name    string
	addend  int64
}

type provider struct {
	path, name string // the library that defines the symbol, and its name there
	ordinal    int
	as         string // the name the dependency exports it under
}

type stringKey struct {
	section int
	text    string
}

// cut is one library being cut.
type cut struct {
	ctx         context.Context
	c           *Cache
	im          *Image
	installName string
	form        Form

	segments []*segment // of the new file, by address
	fixups   map[uint64]fixup
	problems []string
	stats    *Stats
	ranges   [][2]uint64 // the library's own segments but __LINKEDIT
	rebased  [][]rebase  // the cache's rebases in each range

	providers  []provider
	providerAt map[[2]string]int
	strings    map[stringKey]uint64
	protocols  map[string]uint64
	haveProtos bool
	seenLists  map[uint64]bool
	got        *[2]uint64
	pool       []byte // macOS 27: the Objective-C strings the builder moved out of the library
	poolAt     map[string]uint64
	poolBase   uint64
	err        error // the first fault that is not the library's: the cache could not be read
}

// Cut makes the library PATH of the cache a file of its own. The bytes are not signed.
func (c *Cache) Cut(ctx context.Context, path string, o Options) ([]byte, *Report, error) {
	im, err := c.Image(path)
	if err != nil {
		return nil, nil, err
	}
	if im.cputype != cpuX8664 {
		return nil, nil, refuse("%s: not an x86_64 image", path)
	}
	if !c.hasSelectors {
		return nil, nil, refuse("ObjC optimization header version %d is not supported", c.ObjCVersion)
	}
	x := &cut{ctx: ctx, c: c, im: im, installName: o.InstallName, form: o.Form, fixups: map[uint64]fixup{}, stats: &Stats{},
		poolAt: map[string]uint64{}, seenLists: map[uint64]bool{}}
	if x.installName == "" {
		x.installName = path
	}
	for _, s := range im.segments {
		if s.name() != "__LINKEDIT" {
			x.ranges = append(x.ranges, [2]uint64{s.Addr, s.end()})
		}
	}
	text := im.segmentNamed("__TEXT")
	if text == nil {
		return nil, nil, fmt.Errorf("%s: no __TEXT", path)
	}
	// macOS 27: the strings the builder moved into libobjc are copied into a new segment right after __TEXT, where the
	// method lists' 32-bit offsets still reach them.
	x.poolBase = pageUp(text.end())
	data, err := x.build()
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return nil, nil, err
	}
	sum := sha256.Sum256(data)
	return data, x.report(hex.EncodeToString(sum[:])), nil
}

// fail keeps the first fault of the cache itself; the cut ends with it.
func (x *cut) fail(err error) {
	if x.err == nil && err != nil {
		x.err = err
	}
}

func (x *cut) own(address uint64) bool {
	for _, r := range x.ranges {
		if r[0] <= address && address < r[1] {
			return true
		}
	}
	return false
}

func (x *cut) problem(format string, a ...any) {
	x.problems = append(x.problems, fmt.Sprintf(format, a...))
}

// The readers below give 0 or "" once the cache could not be read; build ends with that fault.

func (x *cut) ptr(at uint64) uint64 {
	if x.err != nil {
		return 0
	}
	v, err := x.c.pointer(at)
	x.fail(err)
	return v
}

func (x *cut) cstring(at uint64) string {
	if x.err != nil {
		return ""
	}
	s, err := x.c.cstring(at)
	x.fail(err)
	return s
}

func (x *cut) cacheRead(at, size uint64) []byte {
	if x.err == nil {
		b, err := x.c.read(at, size)
		x.fail(err)
		if err == nil {
			return b
		}
	}
	return make([]byte, size)
}

// ----- the new file's memory

func (x *cut) add(s *segment, data []byte) {
	s.data = data
	x.segments = append(x.segments, s)
	sort.SliceStable(x.segments, func(i, j int) bool { return x.segments[i].Addr < x.segments[j].Addr })
}

func (x *cut) segmentAt(address uint64) *segment {
	for _, s := range x.segments {
		if s.Addr <= address && address < s.Addr+uint64(len(s.data)) {
			return s
		}
	}
	return nil
}

// at is SIZE bytes of the new file at ADDRESS, to read or to change.
func (x *cut) at(address, size uint64) []byte {
	if s := x.segmentAt(address); s != nil && address+size <= s.Addr+uint64(len(s.data)) {
		return s.data[address-s.Addr : address-s.Addr+size]
	}
	x.fail(fmt.Errorf("%#x is outside the new image", address))
	return make([]byte, size)
}

func (x *cut) put32(address uint64, v uint32) { le.PutUint32(x.at(address, 4), v) }
func (x *cut) put64(address uint64, v uint64) { le.PutUint64(x.at(address, 8), v) }

// ----- layout

func (x *cut) buildSegments() error {
	for _, seg := range x.im.segments {
		if seg.name() == "__LINKEDIT" {
			continue
		}
		start, end := pageDown(seg.Addr), pageUp(seg.end())
		from, err := x.c.read(seg.Addr, seg.Memsz)
		if err != nil {
			return err
		}
		data := make([]byte, end-start)
		copy(data[seg.Addr-start:], from)
		n := seg.clone()
		n.Addr, n.Memsz = start, end-start
		if x.c.ObjCVersion == 4 {
			// the builder emptied the Objective-C string sections; without them there is room for the load command of
			// the segment that holds the strings now
			var kept []*section
			for _, s := range n.sections {
				if s.Size == 0 && (s.name() == stringSections[0] || s.name() == stringSections[1] || s.name() == stringSections[2]) {
					continue
				}
				kept = append(kept, s)
			}
			x.stats.note("empty_objc_string_sections_dropped", len(n.sections)-len(kept))
			n.sections = kept
		}
		if seg.name() == "__TEXT" {
			n.Prot, n.Maxprot = protRead|protExecute, protRead|protExecute
		} else {
			n.Prot, n.Maxprot = protRead|protWrite, protRead|protWrite
			if seg.name() == "__DATA_CONST" {
				n.Flag |= sgReadOnly
			}
		}
		x.add(n, data)
	}
	for i := 1; i < len(x.segments); i++ {
		a, b := x.segments[i-1], x.segments[i]
		if a.Addr+uint64(len(a.data)) > b.Addr {
			return refuse("segments %s and %s share a page", a.name(), b.name())
		}
	}
	return nil
}

// ----- strings

// ownStrings are the addresses of the NUL-terminated strings in the library's string sections, each at its first place.
func (x *cut) ownStrings() map[stringKey]uint64 {
	if x.strings == nil {
		x.strings = map[stringKey]uint64{}
		for i, name := range stringSections {
			for _, sect := range x.im.sections() {
				if sect.name() != name {
					continue
				}
				data := x.cacheRead(sect.Addr, sect.Size)
				for at := 0; at < len(data); {
					end := strings.IndexByte(string(data[at:]), 0)
					if end < 0 {
						break
					}
					k := stringKey{i, string(data[at : at+end])}
					if _, ok := x.strings[k]; !ok {
						x.strings[k] = sect.Addr + uint64(at)
					}
					at += end + 1
				}
			}
		}
	}
	return x.strings
}

// ownString is the library's own copy of TEXT, from the section PREFER first.
func (x *cut) ownString(text, prefer string) (uint64, bool) {
	table := x.ownStrings()
	for i, name := range stringSections {
		if name == prefer {
			if at, ok := table[stringKey{i, text}]; ok {
				return at, true
			}
		}
	}
	for i, name := range stringSections {
		if name != prefer {
			if at, ok := table[stringKey{i, text}]; ok {
				return at, true
			}
		}
	}
	return 0, false
}

// pooled is the address of TEXT's copy in the new string segment (macOS 27 caches).
func (x *cut) pooled(text string) uint64 {
	at, ok := x.poolAt[text]
	if !ok {
		at = x.poolBase + uint64(len(x.pool))
		x.poolAt[text] = at
		x.pool = append(append(x.pool, text...), 0)
		x.stats.note("objc_strings_pooled", 1)
	}
	return at
}

func inObjCRO(im *Image, target uint64) bool {
	if im == nil || im.Path != libobjc {
		return false
	}
	for _, s := range im.segments {
		if s.name() == "__OBJC_RO" && s.Addr <= target && target < s.end() {
			return true
		}
	}
	return false
}

func (x *cut) imageAt(target uint64) *Image {
	if x.err != nil {
		return nil
	}
	im, err := x.c.imageAt(target)
	x.fail(err)
	return im
}

func (x *cut) inObjCRO(target uint64) bool { return inObjCRO(x.imageAt(target), target) }

func (x *cut) addPool() error {
	if len(x.pool) == 0 {
		return nil
	}
	start, end := x.poolBase, pageUp(x.poolBase+uint64(len(x.pool)))
	seg := newSegment("__OBJC_STRS", start, end-start, protRead)
	seg.sections = []*section{{Section64: sectionHeader("__objc_strs", "__OBJC_STRS", start, uint64(len(x.pool)), 0, sCstrings)}}
	data := make([]byte, end-start)
	copy(data, x.pool)
	if x.segmentAt(start) != nil {
		return refuse("no room for __OBJC_STRS at %#x", start)
	}
	for _, s := range x.segments {
		if start < s.Addr && s.Addr < end {
			return refuse("no room for __OBJC_STRS at %#x", start)
		}
	}
	x.add(seg, data)
	x.stats.set("objc_strings_pool", []any{fmt.Sprintf("%#x", start), len(x.pool)})
	return nil
}

// foreignString is the string TARGET points at when it lies in a string section of another library, and that section.
func (x *cut) foreignString(target uint64) (section, text string, ok bool) {
	im := x.imageAt(target)
	if im == nil {
		return "", "", false
	}
	for _, sect := range im.sections() {
		for _, name := range stringSections {
			if sect.name() == name && sect.Addr <= target && target < sect.end() {
				return name, x.cstring(target), true
			}
		}
	}
	// macOS 13 and 27: the builder moves selector and method-type strings into libobjc's __OBJC_RO segment, which has
	// no sections
	if (x.c.ObjCVersion == 1 || x.c.ObjCVersion == 4) && inObjCRO(im, target) {
		return "__objc_methname", x.cstring(target), true
	}
	return "", "", false
}

// ----- exported symbols

// reach adds what the dependency ORDINAL (PATH) provides: its own exports, or with DEEP everything it re-exports too.
// The first to provide a symbol keeps it.
func (x *cut) reach(ordinal int, path string, deep bool) {
	seen, stack := map[string]bool{}, []string{path}
	add := func(p provider) {
		k := [2]string{p.path, p.name}
		if _, ok := x.providerAt[k]; !ok {
			x.providerAt[k] = len(x.providers)
			x.providers = append(x.providers, p)
		}
	}
	for len(stack) > 0 && x.err == nil {
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[current] {
			continue
		}
		seen[current] = true
		im, err := x.c.Image(current)
		var missing *notInCache
		if errors.As(err, &missing) {
			continue
		}
		if err != nil {
			x.fail(err)
			return
		}
		exports, err := im.exports()
		if err != nil {
			x.fail(err)
			return
		}
		for _, e := range exports {
			if e.flags&exportReexport != 0 {
				if 0 < e.ordinal && e.ordinal <= uint64(len(im.dylibs)) {
					add(provider{im.dylibs[e.ordinal-1].path, e.from, ordinal, e.name})
				}
			} else {
				add(provider{current, e.name, ordinal, e.name})
			}
		}
		if deep {
			for _, d := range im.dylibs {
				if d.cmd == lcReexportDylib {
					stack = append(stack, d.path)
				}
			}
		}
	}
}

// provide lists, once, what the dependencies provide.
func (x *cut) provide() {
	if x.providerAt != nil {
		return
	}
	x.providerAt = map[[2]string]int{}
	for _, deep := range []bool{false, true} {
		for i, d := range x.im.dylibs {
			x.reach(i+1, d.path, deep)
		}
	}
}

// provided finds the dependency through which NAME of the library PATH is reached. A dependency's own exports come
// first, so a symbol binds to the library that defines it when that is a direct dependency, and only then the libraries
// reached through re-exports.
func (x *cut) provided(path, name string) (provider, bool) {
	x.provide()
	i, ok := x.providerAt[[2]string{path, name}]
	if !ok {
		return provider{}, false
	}
	return x.providers[i], true
}

// resolve is the bind for a pointer to another library's exported symbol, or to at most 64 bytes behind one.
func (x *cut) resolve(target uint64) (fixup, bool) {
	im := x.imageAt(target)
	if im == nil {
		return fixup{}, false
	}
	table, sorted, err := im.symbolsAt()
	x.provide()
	if x.fail(err); x.err != nil {
		return fixup{}, false
	}
	type candidate struct {
		address uint64
		addend  int64
	}
	candidates := []candidate{{target, 0}}
	if _, ok := table[target]; !ok {
		i := sort.Search(len(sorted), func(i int) bool { return sorted[i] > target }) - 1
		if i >= 0 && target-sorted[i] <= 0x40 {
			candidates = append(candidates, candidate{sorted[i], int64(target - sorted[i])})
		}
	}
	for _, c := range candidates {
		names := append([]string(nil), table[c.address]...)
		sort.Strings(names)
		for _, name := range names {
			if p, ok := x.provided(im.Path, name); ok {
				return fixup{bind: true, ordinal: p.ordinal, name: p.as, addend: c.addend}, true
			}
		}
	}
	return fixup{}, false
}

func (x *cut) weakOrdinal(ordinal int) bool { return x.im.dylibs[ordinal-1].cmd == lcLoadWeakDylib }

// ----- pointers

// pointers gives every pointer the cache rebases inside the library's own segments its fixup: a rebase, a bind, or the
// library's own copy of a string the builder shared.
func (x *cut) pointers() {
	for _, list := range x.rebased {
		for i, r := range list {
			if i&0xfff == 0 && x.ctx.Err() != nil {
				return
			}
			if _, ok := x.fixups[r.at]; ok {
				continue
			}
			x.pointerFixup(r.at, r.target, "data")
		}
	}
}

func (x *cut) pointerFixup(at, target uint64, where string) bool {
	if target == 0 {
		x.put64(at, 0)
		x.stats.note(where+"_null", 1)
		return true
	}
	if x.own(target) || (x.got != nil && x.got[0] <= target && target < x.got[1]) {
		x.fixups[at] = fixup{target: target}
		x.stats.note(where+"_rebases", 1)
		return true
	}
	if bind, ok := x.resolve(target); ok {
		x.fixups[at] = bind
		x.stats.note(where+"_binds", 1)
		return true
	}
	if section, text, ok := x.foreignString(target); ok {
		own, found := x.ownString(text, section)
		if !found && x.c.ObjCVersion == 4 && x.inObjCRO(target) {
			own, found = x.pooled(text), true
		}
		if found {
			x.fixups[at] = fixup{target: own}
			x.stats.note(where+"_strings_ununiqued", 1)
			return true
		}
	}
	return false
}

// ----- the shared GOT

// gotRegion is where the cache keeps the GOT slots its libraries share, in the mapping that holds this library's
// constant data: the bytes of that mapping no library owns, before its first one. nil: the library keeps its own GOT
// (macOS 13 caches), and the check still sees that every reference of its code lands inside the file.
func (x *cut) gotRegion() *[2]uint64 {
	dataConst := x.im.segmentNamed("__DATA_CONST")
	if dataConst == nil {
		return nil
	}
	m := x.c.locate(dataConst.Addr)
	if m == nil {
		x.fail(fmt.Errorf("%#x is not mapped", dataConst.Addr))
		return nil
	}
	first, found := uint64(0), false
	for _, l := range x.c.list {
		im, err := x.c.Image(l.path)
		if err != nil {
			x.fail(err)
			return nil
		}
		for _, s := range im.segments {
			if s.name() != "__LINKEDIT" && m.start <= s.Addr && s.Addr < m.end && (!found || s.Addr < first) {
				first, found = s.Addr, true
			}
		}
	}
	return &[2]uint64{m.start, first}
}

// scanRelative finds the slots the library may use: every 4 bytes of its code and data that, read as the displacement
// of an instruction (which ends 4 to 8 bytes before the next one) or as a 32-bit relative pointer, land on an 8-byte
// slot of the shared GOT.
func (x *cut) scanRelative() []uint64 {
	lo, hi := x.got[0], x.got[1]
	size := int64(hi - lo)
	found := map[uint64]bool{}
	hit := func(target uint64) {
		if lo <= target && target < hi && (target-lo)%8 == 0 {
			found[target] = true
		}
	}
	for _, seg := range x.im.segments {
		if seg.name() == "__LINKEDIT" {
			continue
		}
		if x.ctx.Err() != nil {
			return nil
		}
		data := x.cacheRead(seg.Addr, seg.Memsz)
		code := seg.name() == "__TEXT"
		for i := 0; i+3 < len(data); i++ {
			base := seg.Addr + uint64(i) + uint64(int64(int32(le.Uint32(data[i:]))))
			if d := int64(base - lo); d < -8 || d > size { // nowhere near the slots: nearly all of the bytes
				continue
			}
			if code {
				hit(base + 4)
				hit(base + 5)
				hit(base + 6)
				hit(base + 8)
			} else {
				hit(base)
			}
			hit(base &^ 1)
		}
	}
	out := make([]uint64, 0, len(found))
	for slot := range found {
		out = append(out, slot)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func (x *cut) gotSlots() {
	x.got = x.gotRegion()
	if x.got == nil {
		x.stats.set("uniqued_got_region", nil)
		return
	}
	x.stats.set("uniqued_got_region", []any{fmt.Sprintf("%#x", x.got[0]), fmt.Sprintf("%#x", x.got[1])})
	candidates := x.scanRelative()
	var bound []uint64
	for _, slot := range candidates {
		target := x.ptr(slot)
		if x.err != nil {
			return
		}
		if target == 0 {
			// a slot that holds nothing (the scan took other bytes for a reference, or a weak import is not there) is
			// bound to nothing: inside the pages chosen below it stays zero, outside them the check reports any real
			// use of it
			x.stats.note("got_candidates_null", 1)
			continue
		}
		if x.pointerFixup(slot, target, "got") {
			bound = append(bound, slot)
		}
	}
	x.stats.set("got_candidates", len(candidates))
	x.stats.set("got_slots_bound", len(bound))
	if len(bound) > 0 {
		start, end := pageDown(bound[0]), pageUp(bound[len(bound)-1]+8)
		seg := newSegment(gotSegment, start, end-start, protRead|protWrite)
		seg.Flag = sgReadOnly
		// one section over the whole segment: dyld_info and llvm-objdump want every fixup inside a section
		seg.sections = []*section{{Section64: sectionHeader("__got", gotSegment, start, end-start, 3, 0)}}
		x.add(seg, make([]byte, end-start))
		x.got = &[2]uint64{start, end}
	}
	// slots outside the pages chosen, or not resolved, stay unbound
	for _, slot := range candidates {
		if _, ok := x.fixups[slot]; !ok {
			x.stats.note("got_candidates_unresolved", 1)
		}
	}
}

// ----- all of it

func (x *cut) build() ([]byte, error) {
	if err := x.buildSegments(); err != nil {
		return nil, err
	}
	for _, r := range x.ranges {
		list, err := x.c.rebases(r[0], r[1])
		if err != nil {
			return nil, err
		}
		x.rebased = append(x.rebased, list)
	}
	x.objc()
	if x.err == nil {
		x.gotSlots()
	}
	if x.err == nil {
		x.pointers()
	}
	if x.err != nil {
		return nil, x.err
	}
	if err := x.ctx.Err(); err != nil {
		return nil, err
	}
	if err := x.addPool(); err != nil {
		return nil, err
	}
	for at, f := range x.fixups {
		if f.bind {
			x.put64(at, 0)
		} else {
			x.put64(at, f.target)
		}
	}
	for _, list := range x.rebased {
		for _, r := range list {
			if _, ok := x.fixups[r.at]; ok || r.target == 0 {
				continue
			}
			where := "no image"
			if im := x.imageAt(r.target); im != nil {
				where = im.Path
			}
			x.problem("pointer at %#x -> %#x (%s) unresolved", r.at, r.target, where)
		}
	}
	if x.err != nil {
		return nil, x.err
	}
	if n := len(x.problems); n > 0 {
		text := strings.Join(x.problems[:min(n, 200)], "\n")
		if n > 200 {
			text += fmt.Sprintf("\n... %d problems", n)
		}
		return nil, &Unsupported{text}
	}
	return x.write()
}

func sectionHeader(name, seg string, addr, size uint64, align, flags uint32) macho.Section64 {
	return macho.Section64{Name: to16(name), Seg: to16(seg), Addr: addr, Size: size, Align: align, Flags: flags}
}
