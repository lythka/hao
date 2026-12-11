package dsc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/macho"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const repository = "../../../.."

func cutSmall(t *testing.T, s *smallCache, o Options) ([]byte, *Report, error) {
	t.Helper()
	c, err := Open(s.write(t, 1), "x86_64h")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return c.Cut(context.Background(), cutPath, o)
}

func TestNumbers(t *testing.T) {
	for _, v := range []uint64{0, 1, 127, 128, 300, 1 << 40} {
		b := uleb(v)
		if got, at, err := readUleb(b, 0); got != v || at != len(b) || err != nil {
			t.Errorf("%d: %d %d %v", v, got, at, err)
		}
	}
	for v, want := range map[int64]string{0: "\x00", -1: "\x7f", 64: "\xc0\x00", 16: "\x10", -65: "\xbf\x7f"} {
		if got := string(sleb(v)); got != want {
			t.Errorf("sleb(%d) = %x", v, got)
		}
	}
}

func TestTrieRoundTrip(t *testing.T) {
	entries := []export{
		{name: "_CWFGetOSLog", value: 0x1234},
		{name: "_CWFGetOSLogX", flags: 4, value: 0x2000},
		{name: "_OBJC_CLASS_$_CWFInterface", value: 0x2405b1b0},
		{name: "_OBJC_METACLASS_$_CWFInterface", value: 0x2405b188},
		{name: "_memcpy_alias", flags: exportReexport, ordinal: 3, from: "_memcpy"},
		{name: "_same_name", flags: exportReexport, ordinal: 1, from: "_same_name"},
		{name: "_resolved", flags: exportStubResolver, value: 0x40, resolver: 0x80},
		{name: "_", value: 7},
	}
	got, err := parseTrie(buildTrie(entries))
	if err != nil {
		t.Fatal(err)
	}
	by := func(e []export) map[string]export {
		m := map[string]export{}
		for _, x := range e {
			m[x.name] = x
		}
		return m
	}
	if !reflect.DeepEqual(by(got), by(entries)) || len(got) != len(entries) {
		t.Errorf("%+v", got)
	}
	if got, err := parseTrie(buildTrie(nil)); err != nil || len(got) != 0 || len(buildTrie(nil)) != 2 {
		t.Errorf("no exports: %v %v", got, err)
	}
	// a trie that leads back into itself, or out of its bytes, ends
	for _, bad := range []string{"\x00\x01a\x00\x00", "\x00\x01a\x00\x40", "\x05\x00", "\x00\x01a"} {
		if _, err := parseTrie([]byte(bad)); err == nil {
			t.Errorf("%q was read", bad)
		}
	}
}

func TestSlideChains(t *testing.T) {
	s := newSmall(2)
	const at = smallData + 0x2800
	s.pointer(at, cutAt+0x800)
	s.pointer(at+0x10, 0)
	s.pointer(at+0x28, smallData+0x1100)
	c, err := Open(s.write(t, 0), "x86_64h")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	got, err := c.rebases(at, at+0x800)
	if want := []rebase{{at, cutAt + 0x800}, {at + 0x10, 0}, {at + 0x28, smallData + 0x1100}}; err != nil || !slices.Equal(got, want) {
		t.Errorf("%x %v", got, err)
	}
	if got, _ := c.rebases(at+8, at+0x20); !slices.Equal(got, []rebase{{at + 0x10, 0}}) {
		t.Errorf("a part: %x", got)
	}
	if p, err := c.pointer(at); p != cutAt+0x800 || err != nil {
		t.Errorf("%x %v", p, err)
	}
	if _, err := c.read(smallData+0x3ff8, 16); err == nil {
		t.Error("read past a mapping")
	}
	if im, _ := c.imageAt(smallData + 0x2000); im == nil || im.Path != cutPath {
		t.Errorf("%v", im)
	}
	if im, _ := c.imageAt(smallData + 0x10); im != nil {
		t.Errorf("the shared GOT belongs to %s", im.Path)
	}
}

// loads are the load commands of a cut file, by debug/macho.
func loads(t *testing.T, data []byte) (*macho.File, []string) {
	t.Helper()
	f, err := macho.NewFile(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, l := range f.Loads {
		if s, ok := l.(*macho.Segment); ok {
			names = append(names, fmt.Sprintf("%s@%x+%x", s.Name, s.Addr, s.Memsz))
		}
	}
	return f, names
}

func TestTheSmallCut(t *testing.T) {
	data, rep, err := cutSmall(t, newSmall(2), Options{})
	if err != nil {
		t.Fatal(err)
	}
	again, _, _ := cutSmall(t, newSmall(2), Options{})
	if !bytes.Equal(data, again) {
		t.Fatal("two cuts differ")
	}
	f, segments := loads(t, data)
	if want := []string{"__TEXT@7ff800003000+1000", "__CACHE_GOT@7ff800100000+1000", "__DATA_CONST@7ff800102000+1000", "__DATA@7ff800103000+1000",
		"__LINKEDIT@7ff800104000+1000"}; !slices.Equal(segments, want) {
		t.Errorf("segments %v", segments)
	}
	if f.Type != macho.TypeDylib || f.Cpu != macho.CpuAmd64 || f.SubCpu != 3 || f.Flags&mhDylibInCache != 0 || f.Flags != 0x85 {
		t.Errorf("header %+v", f.FileHeader)
	}
	if libs, _ := f.ImportedLibraries(); !slices.Equal(libs, []string{"/usr/lib/libdep.dylib"}) { // and libobjc, weak
		t.Errorf("dependencies %v", libs)
	}
	var symbols []string
	for _, s := range f.Symtab.Syms {
		symbols = append(symbols, fmt.Sprintf("%s=%x in %d", s.Name, s.Value, s.Sect))
	}
	if want := []string{"_OBJC_CLASS_$_Cut=7ff800103100 in 12", "_cut_function=7ff800003800 in 1", "_cut_table=7ff800102000 in 7"}; !slices.Equal(symbols, want) {
		t.Errorf("symbols %v", symbols)
	}
	im := &checked{data: data}
	var info []byte
	for _, l := range f.Loads {
		if s, ok := l.(*macho.Segment); ok {
			im.segments = append(im.segments, s)
		} else if raw := l.Raw(); le.Uint32(raw) == lcDyldInfoOnly {
			info = raw
		}
	}
	fixed, err := im.fixups(info)
	if err != nil {
		t.Fatal(err)
	}
	const konst, class, meta = smallData + 0x2000, smallData + 0x3100, smallData + 0x3140
	want := map[uint64]string{
		smallData + 0x10: "bind",                                                                  // the GOT slot the code uses
		konst:            "rebase", konst + 8: "bind", konst + 0x18: "bind", konst + 0x28: "bind", // not the pointer to nothing
		konst + 0x48: "rebase", konst + 0x50: "rebase", konst + 0x58: "rebase", // selector references, the class list
		konst + 0xa0: "rebase", // the class's method list
		class:        "rebase", class + 16: "bind", class + 32: "rebase",
		meta: "rebase", meta + 16: "bind", meta + 32: "rebase",
	}
	if !reflect.DeepEqual(fixed, want) {
		t.Errorf("fixups %x", fixed)
	}
	u64 := func(at uint64) uint64 {
		b, err := im.read(at, 8)
		if err != nil {
			t.Fatal(err)
		}
		return le.Uint64(b)
	}
	// rebased pointers hold their target, bound ones nothing; the shared selector became the library's own
	if u64(konst) != cutAt+0x800 || u64(konst+8) != 0 || u64(konst+0x10) != 0 || u64(konst+0x48) != cutAt+0x900 || u64(konst+0x50) != cutAt+0x906 {
		t.Errorf("pointers %x %x %x %x %x", u64(konst), u64(konst+8), u64(konst+0x10), u64(konst+0x48), u64(konst+0x50))
	}
	if u64(class+24) != 0 || u64(meta+24) != 0 {
		t.Error("a method cache made ahead is left")
	}
	b, _ := im.read(konst+0x40, 8)
	if le.Uint32(b[4:]) != 0x40 {
		t.Errorf("image info flags %#x", le.Uint32(b[4:]))
	}
	// the method list names selectors through the selector references and types in the library
	b, _ = im.read(konst+0x180, 32)
	if le.Uint32(b) != methodListRelative|12 {
		t.Errorf("method list flags %#x", le.Uint32(b))
	}
	for i, selref := range []uint64{konst + 0x48, konst + 0x50} {
		entry := uint64(konst + 0x188 + 12*i)
		name, types := entry+uint64(int64(int32(le.Uint32(b[8+12*i:])))), entry+4+uint64(int64(int32(le.Uint32(b[12+12*i:]))))
		if name != selref || types != cutAt+0x920 {
			t.Errorf("method %d: name %x types %x", i, name, types)
		}
	}
	for key, want := range map[string]any{"selector_refs": 2, "classes": 1, "relative_methods": 2, "method_types_ununiqued": 2, "preoptimized_caches_cleared": 2,
		"got_candidates_null": 1, "got_slots_bound": 1, "data_null": 1, "rebases": 9, "binds": 6, "exports": 4,
		"objc_image_info_flags": "0x49 -> 0x40"} {
		if got, _ := rep.Stats.Get(key); got != want {
			t.Errorf("%s: %v, want %v", key, got, want)
		}
	}
	if got := rep.Binds; !reflect.DeepEqual(got, map[string][]string{"/usr/lib/libdep.dylib": {"_dep_function", "_dep_resolved", "_dep_send", "_dep_table"}, libobjc: {"__objc_empty_cache"}}) {
		t.Errorf("binds %v", got)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(data)); got != rep.SHA256Unsigned {
		t.Errorf("the record's checksum %s, the bytes' %s", rep.SHA256Unsigned, got)
	}

	// the names of the symbols start on an 8-byte line, or right after the indirect symbols
	loose, _, err := cutSmall(t, newSmall(2), Options{Form: AsRevision3})
	if err != nil {
		t.Fatal(err)
	}
	lf, _ := loads(t, loose)
	names, looseNames := le.Uint32(f.Symtab.Raw()[16:]), le.Uint32(lf.Symtab.Raw()[16:])
	if names%8 != 0 || looseNames != names-4 || lf.Dysymtab.Indirectsymoff+12 != looseNames || lf.Dysymtab.Nindirectsyms != 3 {
		t.Errorf("names at %#x, loose at %#x", names, looseNames)
	}

	// another install name: another name and another UUID, the same code
	named, rep, err := cutSmall(t, newSmall(2), Options{InstallName: "/usr/lib/libother.dylib"})
	if err != nil || rep.InstallName != "/usr/lib/libother.dylib" || bytes.Equal(named, data) || !bytes.Equal(named[0x800:0x1000], data[0x800:0x1000]) {
		t.Errorf("renamed: %v", err)
	}
}

// TestTheSmallCutIsPythons cuts the made-up cache with both copies of the Python tool: the same bytes and record.
func TestTheSmallCutIsPythons(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	for _, c := range []struct {
		tool    string
		o       Options
		changes []string
	}{{"release/host-tools/cache-dylib", Options{Form: AsRevision9}, nil}, {"release/host-tools/cache-dylib", Options{Form: AsRevision9}, []string{tight}},
		{"release/host-tools/tahoe-donors/cache-dylib", Options{Form: AsRevision3}, []string{noNull}}} {
		tool, o := c.tool, c.o
		dir := newSmall(2, c.changes...).write(t, 1)
		c, err := Open(dir, "x86_64h")
		if err != nil {
			t.Fatal(err)
		}
		data, rep, err := c.Cut(context.Background(), cutPath, o)
		c.Close()
		if err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(t.TempDir(), "out")
		if said, err := exec.Command(python, "-I", "-B", filepath.Join(repository, tool, "cache_dylib.py"), "extract", dir, "x86_64h", cutPath, out, "--report", out+".json").CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", tool, err, said)
		}
		theirs, _ := os.ReadFile(out)
		if !bytes.Equal(data, theirs) {
			t.Errorf("%s: the bytes differ%s", tool, firstDifference(data, theirs))
		}
		rep.Cache.Directory, _ = filepath.EvalSymlinks(dir)
		got, _ := rep.JSON(2)
		if theirs, _ := os.ReadFile(out + ".json"); !bytes.Equal(got, theirs) {
			t.Errorf("%s: the records differ: %s", tool, lineDifference(string(got), string(theirs)))
		}
	}
}

// TestSymbolsAfterDroppedHeaders: when section headers go for room, the symbols name sections by the numbers the file
// has, and a symbol in a section without a header stays. The Python tool's form numbers them as before.
func TestSymbolsAfterDroppedHeaders(t *testing.T) {
	sections := func(form Form) (map[string]string, *Report) {
		data, rep, err := cutSmall(t, newSmall(2, tight), Options{Form: form})
		if err != nil {
			t.Fatal(err)
		}
		f, _ := loads(t, data)
		in := map[string]string{}
		for _, s := range f.Symtab.Syms {
			switch {
			case s.Type == nAbs|nExt:
				in[s.Name] = "no section"
			case s.Sect == 0 || int(s.Sect) > len(f.Sections):
				in[s.Name] = fmt.Sprint("a section the file lacks: ", s.Sect)
			default:
				in[s.Name] = f.Sections[s.Sect-1].Seg + "," + f.Sections[s.Sect-1].Name
			}
		}
		return in, rep
	}
	got, rep := sections(Right)
	if want := map[string]string{"_cut_function": "__TEXT,__text", "_cut_string": "no section", "_cut_table": "__DATA_CONST,__const", "_OBJC_CLASS_$_Cut": "__DATA,__data"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the right form: %v", got)
	}
	if v, _ := rep.Stats.Get("informational_section_headers_dropped"); !reflect.DeepEqual(v, []string{"__TEXT,__cstring"}) || rep.Stats.Int("header_room") != 72 {
		t.Errorf("dropped %v, room %d", v, rep.Stats.Int("header_room"))
	}
	got, _ = sections(AsRevision9)
	if want := map[string]string{"_cut_function": "__TEXT,__text", "_cut_string": "__TEXT,__stubs", "_cut_table": "__DATA_CONST,__objc_imageinfo",
		"_OBJC_CLASS_$_Cut": "a section the file lacks: 12"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the Python tool's form: %v", got)
	}
	// with room enough the two forms are one
	a, _, _ := cutSmall(t, newSmall(2), Options{})
	b, _, _ := cutSmall(t, newSmall(2), Options{Form: AsRevision9})
	if !bytes.Equal(a, b) {
		t.Error("the forms differ where no header was dropped")
	}
}

func TestWhatIsRefused(t *testing.T) {
	var no *Unsupported
	_, _, err := cutSmall(t, newSmall(2, lost), Options{})
	if !errors.As(err, &no) || !strings.Contains(no.Problems, "pointer at 0x7ff800102020 -> 0x7ff800000507 (no image) unresolved") {
		t.Errorf("a pointer that cannot be rebuilt: %v", err)
	}
	if _, _, err := cutSmall(t, newSmall(3), Options{}); !errors.As(err, &no) || no.Problems != "ObjC optimization header version 3 is not supported" {
		t.Errorf("an Objective-C header hao does not know: %v", err)
	}

	change := func(name string, change func(dir string, main []byte) []byte) error {
		dir := newSmall(2).write(t, 1)
		file := filepath.Join(dir, "dyld_shared_cache_x86_64h")
		b, _ := os.ReadFile(file)
		if b = change(dir, b); b != nil {
			if err := os.WriteFile(file, b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		c, err := Open(dir, "x86_64h")
		if err == nil {
			_, _, err = c.Cut(context.Background(), cutPath, Options{})
			c.Close()
		}
		return err
	}
	for name, c := range map[string]struct {
		change func(dir string, main []byte) []byte
		says   string
	}{
		"another subcache": {func(dir string, _ []byte) []byte {
			sub := filepath.Join(dir, "dyld_shared_cache_x86_64h.01")
			b, _ := os.ReadFile(sub)
			b[0x60] ^= 1
			os.WriteFile(sub, b, 0o644)
			return nil
		}, "UUID does not match"},
		"no subcache": {func(dir string, _ []byte) []byte {
			os.Remove(filepath.Join(dir, "dyld_shared_cache_x86_64h.01"))
			return nil
		}, "no such file"},
		"not a cache":                     {func(_ string, b []byte) []byte { copy(b, "nothing"); return b }, "not a dyld shared cache"},
		"an arm64e slide":                 {func(_ string, b []byte) []byte { b[0x9000+0x1000] = 3; return b }, "slide info v3; only v2 (x86_64) is supported"},
		"macOS 27, no marker":             {func(_ string, b []byte) []byte { b[0x400] = 4; return b }, "does not start with the dyld marker selector"},
		"a library for another processor": {func(_ string, b []byte) []byte { b[0x3004] = 12; return b }, "not an x86_64 image"},
		"not a library":                   {func(_ string, b []byte) []byte { b[0x3000] = 0; return b }, "not a 64-bit Mach-O"},
		"a cut-short cache":               {func(_ string, b []byte) []byte { return b[:0x8000] }, "outside the file"},
	} {
		if err := change(name, c.change); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", name, err)
		}
	}
	dir := newSmall(2).write(t, 0)
	if _, err := Open(dir, "x86_64"); err == nil || !strings.Contains(err.Error(), "no dyld_shared_cache_x86_64") {
		t.Errorf("another family: %v", err)
	}
	c, err := Open(dir, "x86_64h")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, _, err := c.Cut(context.Background(), "/usr/lib/libnone.dylib", Options{}); err == nil || err.Error() != "/usr/lib/libnone.dylib: not in the cache" {
		t.Errorf("a library the cache lacks: %v", err)
	}
	ctx, stop := context.WithCancel(context.Background())
	stop()
	if _, _, err := c.Cut(ctx, cutPath, Options{}); !errors.Is(err, context.Canceled) {
		t.Errorf("a stopped cut: %v", err)
	}
}

// TestListsOfLists: a class list the builder made a relative list of lists points back at the class's own list, and the
// lists of other libraries' categories are dropped.
func TestListsOfLists(t *testing.T) {
	s := newSmall(2)
	const field, lists, own, foreign = smallData + 0x2020, smallData + 0x2400, smallData + 0x2800, smallData + 0x1180
	s.u32(lists, 8, 2)
	for i, target := range []uint64{foreign, own} {
		entry := uint64(lists + 8 + 8*i)
		le.PutUint64(s.bytesAt(entry), uint64((int64(target)-int64(entry))<<16)|uint64(1935-i))
	}
	s.pointer(field, lists+1)
	c, err := Open(s.write(t, 0), "x86_64h")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	x := &cut{ctx: context.Background(), c: c, fixups: map[uint64]fixup{}, stats: &Stats{}, ranges: [][2]uint64{{smallData + 0x2000, smallData + 0x3000}}}
	x.ownList(field)
	if x.err != nil || x.problems != nil || x.fixups[field] != (fixup{target: own}) || x.stats.Int("preattached_foreign_lists_dropped") != 1 {
		t.Errorf("%v %v %+v", x.err, x.problems, x.fixups)
	}
	x.ranges = [][2]uint64{{smallData + 0x3000, smallData + 0x4000}}
	x.ownList(field)
	if len(x.problems) != 1 || !strings.Contains(x.problems[0], "has 0 lists of this image") {
		t.Errorf("no list of its own: %v", x.problems)
	}
}

func layout() ([]*segment, [][]byte) {
	seg := func(name string, base uint64, sections ...smallSection) *segment {
		s := newSegment(name, base, 0x10000, 5)
		for _, sect := range sections {
			s.sections = append(s.sections, &section{sectionHeader(sect.name, name, base+sect.addr, sect.size, 0, 0)})
		}
		return s
	}
	text := seg("__TEXT", 0x1000, smallSection{name: "__text", addr: 0x800, size: 0x100}, smallSection{name: "__const", addr: 0x900, size: 0x10},
		smallSection{name: "__cstring", addr: 0x910, size: 0x10}, smallSection{name: "__unwind_info", addr: 0x920, size: 0x10})
	data := seg("__DATA_CONST", 0x11000, smallSection{name: "__got", size: 8}, smallSection{name: "__const", addr: 8, size: 8})
	return []*segment{text, data}, [][]byte{text.pack(), data.pack(), make([]byte, 200)}
}

func sectionNames(s *segment) (out []string) {
	for _, x := range s.sections {
		out = append(out, x.name())
	}
	return out
}

// TestHeaderRoom: when the load commands need more room than the cache gave the library, the headers of sections
// nothing looks up go, in order, and no others.
func TestHeaderRoom(t *testing.T) {
	size := func(c [][]byte) (n int64) {
		for _, x := range c {
			n += int64(len(x))
		}
		return n
	}
	segments, commands := layout()
	need := size(commands)
	if got := fitHeader(segments, commands, 2000); got != nil || size(commands) != need {
		t.Errorf("fits as it is: %v", got)
	}
	if got := fitHeader(segments, commands, need-80); !slices.Equal(got, []string{"__TEXT,__const"}) || size(commands) != need-80 ||
		!slices.Equal(sectionNames(segments[0]), []string{"__text", "__cstring", "__unwind_info"}) || !bytes.Equal(commands[0], segments[0].pack()) {
		t.Errorf("one header: %v %v", got, sectionNames(segments[0]))
	}
	segments, commands = layout()
	if got := fitHeader(segments, commands, need-240); !slices.Equal(got, []string{"__TEXT,__const", "__TEXT,__cstring", "__DATA_CONST,__const"}) ||
		!slices.Equal(sectionNames(segments[1]), []string{"__got"}) {
		t.Errorf("three headers: %v", got)
	}
	segments, commands = layout()
	fitHeader(segments, commands, 0)
	if got := sectionNames(segments[0]); !slices.Equal(got, []string{"__text", "__unwind_info"}) {
		t.Errorf("sections that are looked up went: %v", got)
	}
	// the first section, where the header room ends, stays
	text := newSegment("__TEXT", 0x1000, 0x10000, 5)
	text.sections = []*section{{sectionHeader("__const", "__TEXT", 0x1800, 0x10, 0, 0)}, {sectionHeader("__text", "__TEXT", 0x1900, 0x100, 0, 0)}}
	fitHeader([]*segment{text}, [][]byte{text.pack()}, 0)
	if got := sectionNames(text); !slices.Equal(got, []string{"__const", "__text"}) {
		t.Errorf("the first section went: %v", got)
	}
}

func TestTheRecordIsPythons(t *testing.T) {
	s := &Stats{}
	s.set("uniqued_got_region", nil)
	s.note("b", 2)
	s.note("a", 1)
	s.note("b", 1)
	s.set("name", "é <&> \U0001f600")
	r := &Report{Image: "/x", InstallName: "/x", Stats: s, Dependencies: []Dependency{}, Binds: map[string][]string{"/b": {"_y"}, "/a": {}}, Cache: CacheInfo{Subcaches: []string{}}}
	got, err := r.JSON(1)
	if err != nil {
		t.Fatal(err)
	}
	want := `{
 "image": "/x",
 "install_name": "/x",
 "stats": {
  "uniqued_got_region": null,
  "b": 3,
  "a": 1,
  "name": "\u00e9 <&> \ud83d\ude00"
 },
 "dependencies": [],
 "binds": {
  "/a": [],
  "/b": [
   "_y"
  ]
 },
 "cache": {
  "directory": "",
  "arch": "",
  "uuid": "",
  "subcaches": []
 },
 "sha256_unsigned": ""
}
`
	if string(got) != want {
		t.Errorf("%s\n%s", got, lineDifference(string(got), want))
	}
}
