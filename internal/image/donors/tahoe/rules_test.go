package tahoe

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const repository = "../../../.."

// python runs CODE with today's Python, which the rules must agree with.
func python(t *testing.T, code string, args ...string) string {
	t.Helper()
	p, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	out, err := exec.Command(p, append([]string{"-I", "-B", "-c", code}, args...)...).Output()
	if err != nil {
		t.Fatalf("python: %v %s", err, err.(*exec.ExitError).Stderr)
	}
	return string(out)
}

func put(t *testing.T, name string, b []byte) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return name
}

// programFor is the head of a program for CPUS: thin for one, for several processors otherwise.
func programFor(cpus ...uint32) []byte {
	b := make([]byte, 64)
	if len(cpus) == 1 {
		binary.LittleEndian.PutUint32(b, 0xfeedfacf)
		binary.LittleEndian.PutUint32(b[4:], cpus[0])
		return b
	}
	b = make([]byte, 8+20*len(cpus))
	binary.BigEndian.PutUint32(b, 0xcafebabe)
	binary.BigEndian.PutUint32(b[4:], uint32(len(cpus)))
	for i, c := range cpus {
		binary.BigEndian.PutUint32(b[8+20*i:], c)
	}
	return b
}

const arm = 0x0100000c

func TestChoosingAsThePythonDoes(t *testing.T) {
	target := t.TempDir()
	for name, b := range map[string][]byte{
		"keep/a": programFor(intel), "intel/a": programFor(intel), "intel/b": programFor(arm, intel), "intel/text": []byte("<plist/>"),
		"mixed/a": programFor(intel), "mixed/b": programFor(arm), "arm/a": programFor(arm), "cached/text": []byte("a"),
		"texts/a": []byte("a"), "fewer/a": []byte("a"), "one": programFor(arm, intel), "short": []byte("\xca"),
	} {
		put(t, filepath.Join(target, name), b)
	}
	for link, to := range map[string]string{"intel/link": "a", "texts/folder": ".", "linked": "intel"} {
		if err := os.Symlink(to, filepath.Join(target, link)); err != nil {
			t.Fatal(err)
		}
	}
	r := recipe{KeepRoots: []string{"keep"}, SystemRoots: []string{"keep", "intel", "mixed", "arm", "cached", "texts", "fewer", "lacks", "one", "short", "linked"}}
	images := []string{"cached/lib", "textsandmore/lib"}
	got, err := r.choose(t.Context(), os.DirFS(target), images)
	if err != nil {
		t.Fatal(err)
	}
	var by27 []string
	for _, c := range got {
		if c.from == from27 {
			by27 = append(by27, c.root)
		}
	}
	if want := []string{"intel", "cached", "one", "linked"}; !slices.Equal(by27, want) {
		t.Errorf("from macOS 27: %v, want %v", by27, want)
	}
	req, _ := json.Marshal(map[string]any{"system_roots": r.SystemRoots, "keep_donor_roots": r.KeepRoots})
	out := python(t, `import json,sys
sys.path.insert(0, sys.argv[1])
from selection import target_supplied
print(json.dumps([r for r,_,_ in target_supplied(json.loads(sys.argv[2]), sys.argv[3], json.loads(sys.argv[4]))]))`,
		filepath.Join(repository, "release/host-tools/tahoe-donors"), string(req), target, `["cached/lib", "textsandmore/lib"]`)
	var theirs []string
	if err := json.Unmarshal([]byte(out), &theirs); err != nil || !slices.Equal(theirs, by27) {
		t.Errorf("the Python says %v (%v)", theirs, err)
	}

	// Tahoe's own files decide the rest
	tree := t.TempDir()
	for name, b := range map[string][]byte{"texts/a": []byte("b"), "fewer/a": nil, "fewer/b": nil, "short": programFor(intel)} {
		put(t, filepath.Join(tree, name), b)
	}
	want := map[string]source{"texts": from27, "fewer": fromTahoe, "short": fromTahoe, "lacks": fromTahoe, "mixed": fromTahoe, "arm": fromTahoe, "keep": fromTahoe}
	for _, c := range got {
		if err := c.settle(t.Context(), os.DirFS(tree)); err != nil {
			t.Fatal(err)
		}
		if w, ok := want[c.root]; ok && c.from != w || c.why == "" {
			t.Errorf("%s: %v (%s)", c.root, c.from, c.why)
		}
	}
}

func TestAStrangeProgramIsRefused(t *testing.T) {
	b := programFor(arm, intel)
	b[7] = 200
	if _, _, err := machO(b); err == nil {
		t.Error("200 processors were accepted")
	}
}

// sharedCache is a cache's main file with the libraries NAMES; OLD has the list where caches before 2021 had it.
func sharedCache(old bool, names ...string) []byte {
	b := make([]byte, 512)
	copy(b, "dyld_v1  x86_64h")
	at := 448
	if old {
		at = 0x18
	}
	binary.LittleEndian.PutUint32(b[at:], uint32(len(b)))
	binary.LittleEndian.PutUint32(b[at+4:], uint32(len(names)))
	text := len(b) + 32*len(names)
	var tail []byte
	for _, n := range names {
		row := make([]byte, 32)
		binary.LittleEndian.PutUint32(row[24:], uint32(text+len(tail)))
		b = append(b, row...)
		tail = append(append(tail, n...), 0)
	}
	return append(b, tail...)
}

func TestLibrariesOfASharedCache(t *testing.T) {
	for _, old := range []bool{false, true} {
		b := sharedCache(old, "/usr/lib/b.dylib", "/usr/lib/a.dylib", "/usr/lib/b.dylib")
		got, err := cacheImages(bytes.NewReader(b))
		if want := []string{"usr/lib/a.dylib", "usr/lib/b.dylib"}; err != nil || !slices.Equal(got, want) {
			t.Errorf("old %v: %v %v", old, got, err)
		}
		file := put(t, filepath.Join(t.TempDir(), "cache"), b)
		theirs := python(t, `import runpy,sys
print('\n'.join(runpy.run_path(sys.argv[1])['images'](sys.argv[2])))`, filepath.Join(repository, "release/unpack/cache-images"), file)
		if theirs != strings.Join(got, "\n")+"\n" {
			t.Errorf("the Python says %q", theirs)
		}
	}
	for name, b := range map[string][]byte{"another file": make([]byte, 600), "a cut list": sharedCache(false, "/a", "/b")[:530], "no path": sharedCache(false, "a")} {
		if _, err := cacheImages(bytes.NewReader(b)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// field is one field of an Apple Archive entry.
func field(name string, kind byte, v []byte) []byte { return append(append([]byte(name), kind), v...) }

func archiveEntry(contents []byte, fields ...[]byte) []byte {
	body := bytes.Join(fields, nil)
	head := binary.LittleEndian.AppendUint16([]byte("YAA1"), uint16(len(body)+6))
	return append(append(head, body...), contents...)
}

func named(p string) []byte {
	return field("PAT", 'P', append(binary.LittleEndian.AppendUint16(nil, uint16(len(p))), p...))
}

func xattr(name string, value string) []byte {
	b := append(append([]byte(name), 0), value...)
	return append(binary.LittleEndian.AppendUint32(nil, uint32(len(b)+4)), b...)
}

func TestApplesList(t *testing.T) {
	attrs := append(xattr("com.apple.rootless", ""), xattr("com.apple.provenance", "x")...)
	file := func(p string, mode, flags byte, more ...[]byte) []byte {
		return archiveEntry(nil, append([][]byte{field("TYP", '1', []byte("F")), named(p), field("UID", '1', []byte{0}), field("GID", '1', []byte{80}),
			field("MOD", '2', []byte{mode, 1}), field("FLG", '4', []byte{0x20, 0, flags, 0})}, more...)...)
	}
	list := bytes.Join([][]byte{
		file("a/kext", 0xed, 8),
		archiveEntry(append([]byte("12345"), attrs...), named("a/attrs"), field("UID", '1', []byte{0}), field("GID", '1', []byte{0}), field("MOD", '2', []byte{0, 0}),
			field("DAT", 'B', []byte{5, 0, 0, 0}), field("XAT", 'A', binary.LittleEndian.AppendUint16(nil, uint16(len(attrs)))), field("MTM", 'T', make([]byte, 12))),
		archiveEntry(nil, named("a/alias"), field("HLC", '1', []byte{0}), field("HLO", '1', []byte{1})),
		file("other", 0xed, 8),
	}, nil)
	links := readLinks("=a/kext\n+a/alias\n+other/alias\n=gone\n+a/gone\n")
	got, err := readList(bytes.NewReader(list), paths{"a": true}, links)
	if err != nil {
		t.Fatal(err)
	}
	none := map[string]string{}
	kext := meta{gid: 80, mode: 0o755, flags: 0x80020, xattrs: none}
	alias := kext
	alias.master = "a/kext"
	if want := map[string]meta{"a/kext": kext, "a/alias": alias, "a/attrs": {xattrs: map[string]string{"com.apple.rootless": ""}}}; !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
	if m := got["a/kext"].fileMode(); m != 0o644 { // Apple's own files cannot have their mode here
		t.Errorf("restricted: %o", m)
	}
	if m := got["a/attrs"].fileMode(); m != 0o600 {
		t.Errorf("mode 0: %o", m)
	}
	for name, b := range map[string][]byte{"cut": list[:len(list)-3], "not a list": []byte("pbzx0000"), "a strange field": archiveEntry(nil, field("PAT", '?', nil)),
		"no owner": archiveEntry(nil, named("a/x")), "a length past the end": archiveEntry(nil, field("PAT", 'P', []byte{9, 0}))} {
		if _, err := readList(bytes.NewReader(b), paths{"a": true}, nil); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestTheRecipeOfThisCheckout(t *testing.T) {
	r, err := readRecipe(repository)
	if err != nil {
		t.Fatal(err)
	}
	if r.Arch != "x86_64" || len(r.SystemRoots) < 40 || len(r.rules) < 100 || r.DriverKit.OwnerUID == nil || len(r.CacheImages) == 0 || r.Policy == "" {
		t.Errorf("%+v", r)
	}
	for _, l := range r.rules {
		if l.volume == "preboot" && (strings.Contains(l.to, "KernelCollections") || strings.HasPrefix(l.from, "out/")) {
			t.Errorf("an image makes %s itself", l.to)
		}
	}
	need := r.needed([]string{"usr/lib/x"}, readLinks("=masters/a\n+usr/lib/x/a\n+else/a\n=masters/b\n+else/b\n"))
	if !need.has("masters/a") || need.has("masters/b") || !need.has(versionFile) || !need.has("usr/lib/x/y/z") || need.has("usr/lib/xy") || !need.has(r.BuildTools[0]) {
		t.Errorf("%v", need)
	}
}

func TestPatternsMatchAsFnmatch(t *testing.T) {
	for _, c := range []struct {
		pattern, name string
		want          bool
	}{{"a/*.dmg.x", "a/1.dmg.x", true}, {"a/*.dmg.x", "a/b/1.dmg.x", true}, {"a/*.dmg.x", "a/1.dmg.xy", false}, {"a.b", "a+b", false}, {"", "a", false}} {
		if glob(c.pattern)(c.name) != c.want {
			t.Errorf("%q %q", c.pattern, c.name)
		}
	}
}
