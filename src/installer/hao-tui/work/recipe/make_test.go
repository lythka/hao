package recipe

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// fakeEdits stands for work/patch: it writes the input and, for each spec, " +recipe/spec".
type fakeEdits struct {
	calls []Change
	fail  string
	read  FileRef // a file it asks for
	got   []byte
}

func (e *fakeEdits) Apply(_ context.Context, c Change, w io.Writer) error {
	e.calls = append(e.calls, c)
	if e.fail != "" {
		return errors.New(e.fail)
	}
	if e.read != (FileRef{}) {
		b, err := c.File(e.read)
		if err != nil {
			return err
		}
		e.got = b
	}
	in := make([]byte, c.Size)
	if _, err := c.Input.ReadAt(in, 0); err != nil && err != io.EOF {
		return err
	}
	for _, s := range c.Specs {
		in = append(in, []byte(" +"+s.Recipe+"/"+s.Spec)...)
	}
	_, err := w.Write(in)
	return err
}

// folderRow writes a folder row from FILES (path: content) and returns its folder in the store.
func (f *fixture) folderRow(name string, files map[string]string, comment string) string {
	f.t.Helper()
	dir := f.path("store/" + name)
	for rel, text := range files {
		f.write("store/"+name+"/"+rel, text)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	f.sealRow(name, dir, comment)
	return dir
}

// sealRow writes the row NAME for what DIR holds now.
func (f *fixture) sealRow(name, dir, comment string) {
	f.t.Helper()
	file := f.write("pipeline/inputs/common/"+name, comment+strings.Repeat("0", 64)+" "+dir+"\n")
	rows, err := f.tree.lock(filepath.Dir(file))
	if err != nil {
		f.t.Fatal(err)
	}
	sum, err := rows[name].Hash(context.Background(), dir, func(int64) {})
	if err != nil {
		f.t.Fatal(err)
	}
	f.write("pipeline/inputs/common/"+name, comment+sum+" "+dir+"\n")
}

type made_ struct {
	*Result
	out string
	f   *fixture
}

// make makes the overlays of SET (recipe names) into a new folder.
func (f *fixture) make(c Config, set ...string) made_ {
	f.t.Helper()
	m, err := f.tryMake(c, set...)
	if err != nil {
		f.t.Fatal(err)
	}
	return m
}

func (f *fixture) tryMake(c Config, set ...string) (made_, error) {
	f.t.Helper()
	if !isFile(f.path("packs/base.json")) {
		f.pack("base", map[string]any{"detect": map[string]any{"any_intel": true}})
	}
	c.Tree, c.Set, c.Target, c.Donor = f.tree, f.write("set.txt", strings.Join(set, "\n")+"\n"), f.path("pipeline/targets/m.json"), "25G342"
	if c.Out == "" {
		c.Out = filepath.Join(f.t.TempDir(), "out")
	}
	res, err := Make(context.Background(), nil, c)
	return made_{res, c.Out, f}, err
}

func (m made_) manifest(pack string) map[string]any {
	m.f.t.Helper()
	b, err := os.ReadFile(filepath.Join(m.out, pack, "manifest.json"))
	var v map[string]any
	if err == nil {
		err = json.Unmarshal(b, &v)
	}
	if err != nil {
		m.f.t.Fatal(err)
	}
	return v
}

func (m made_) file(pack, path string) string {
	m.f.t.Helper()
	b, err := os.ReadFile(filepath.Join(m.out, pack, "files", path))
	if err != nil {
		m.f.t.Fatal(err)
	}
	return string(b)
}

func (m made_) outcome(path string) Outcome {
	for _, o := range m.Report {
		if o.Path == path {
			return o
		}
	}
	m.f.t.Fatalf("no outcome for %s", path)
	return Outcome{}
}

// entry is a path's entry of report.json as JSON text.
func (m made_) entry(path string) string {
	text, _ := encodeLine(m.outcome(path).JSON())
	return text
}

func rowOrigin(row string) map[string]any { return map[string]any{"kind": "hao", "row": row} }

func base(more map[string]any) map[string]any {
	out := map[string]any{"pack": "base"}
	for k, v := range more {
		out[k] = v
	}
	return out
}

func TestWholeFilesTheirAttributesAndTheManifest(t *testing.T) {
	f := newFixture(t)
	f.row("one", "\xcf\xfa\xed\xfe one", "")
	f.folderRow("framework", map[string]string{"runtime/Lib.dylib": "lib in a folder", "usr/lib/there.txt": "by its path", "root/usr/lib/rooted": "under root"}, "")
	f.write("patches/a/files/own.plist", "<plist/>")
	f.files("a", []any{
		map[string]any{"path": "usr/lib/one.dylib", "origin": rowOrigin("one")},
		map[string]any{"path": "usr/lib/Lib.dylib", "origin": rowOrigin("framework"), "source": "runtime/Lib.dylib",
			"install": map[string]any{"mode": "0444", "owner": "root:admin", "flags": []string{"restricted"}}},
		map[string]any{"path": "usr/lib/there.txt", "origin": rowOrigin("framework")},
		map[string]any{"path": "usr/lib/rooted", "origin": rowOrigin("framework"), "content": "seed", "reason": "macOS rewrites it"},
		map[string]any{"path": "Library/own.plist", "origin": map[string]any{"kind": "hao", "file": "files/own.plist"}},
		map[string]any{"path": "Library/Empty", "origin": map[string]any{"kind": "hao", "folder": true}, "install": map[string]any{"mode": "0700", "owner": "root:admin"}},
		map[string]any{"path": "Library/Plain", "origin": map[string]any{"kind": "hao", "folder": true}},
		map[string]any{"path": "usr/lib/gone", "origin": rowOrigin("framework")},
		map[string]any{"path": "usr/lib/norow", "origin": rowOrigin("nosuchrow")},
		map[string]any{"path": "usr/lib/made-there", "origin": map[string]any{"kind": "hao"}, "after": []string{"overlays"}},
		map[string]any{"path": "<volume group>/boot", "origin": rowOrigin("one")},
	}, nil, base(nil))
	m := f.make(Config{}, "a")
	want := map[string]any{"format": 1.0, "pack": "base", "phase": "installer",
		"dirs": map[string]any{"Library/Empty": map[string]any{"mode": "0700", "owner": "root:admin"}, "Library/Plain": map[string]any{"mode": "0755", "owner": "root:wheel"}},
		"files": map[string]any{
			"usr/lib/one.dylib": map[string]any{"sha256": sum("\xcf\xfa\xed\xfe one"), "mode": "0755", "owner": "root:wheel", "flags": []any{}},
			"usr/lib/Lib.dylib": map[string]any{"sha256": sum("lib in a folder"), "mode": "0444", "owner": "root:admin", "flags": []any{"restricted"}},
			"usr/lib/there.txt": map[string]any{"sha256": sum("by its path"), "mode": "0644", "owner": "root:wheel", "flags": []any{}},
			"usr/lib/rooted":    map[string]any{"sha256": sum("under root"), "mode": "0644", "owner": "root:wheel", "flags": []any{}, "content": "seed", "reason": "macOS rewrites it"},
			"Library/own.plist": map[string]any{"sha256": sum("<plist/>"), "mode": "0644", "owner": "root:wheel", "flags": []any{}},
		}}
	if got := m.manifest("base"); !reflect.DeepEqual(got, want) {
		t.Errorf("manifest:\n%v\nwant:\n%v", got, want)
	}
	if got := m.file("base", "usr/lib/Lib.dylib"); got != "lib in a folder" {
		t.Errorf("the file holds %q", got)
	}
	for path, want := range map[string]string{
		"usr/lib/one.dylib":   `{"path": "usr/lib/one.dylib", "outcome": "made", "files": 1, "pack": "base", "recipe": "a", "writers": ["a"], "paths": ["usr/lib/one.dylib"]}`,
		"Library/Empty":       `{"path": "Library/Empty", "outcome": "made", "files": 0, "pack": "base", "recipe": "a", "writers": ["a"], "paths": [], "dirs": ["Library/Empty"], "folder": true}`,
		"usr/lib/gone":        `{"path": "usr/lib/gone", "outcome": "unresolved", "reason": "row framework (a folder) has no usr/lib/gone; declare \"source\" for it", "pack": "base"}`,
		"usr/lib/norow":       `{"path": "usr/lib/norow", "outcome": "unresolved", "reason": "row nosuchrow is not resolved", "pack": "base"}`,
		"usr/lib/made-there":  `{"path": "usr/lib/made-there", "outcome": "deferred", "reason": "a generates usr/lib/made-there on the target", "pack": "base", "recipe": "a", "after": ["overlays"]}`,
		"<volume group>/boot": `{"path": "<volume group>/boot", "outcome": "deferred", "reason": "<volume group>/boot: its folder is named on the target", "pack": "base", "recipe": "a", "after": []}`,
	} {
		if got := m.entry(path); got != want {
			t.Errorf("report:\n%s\nwant:\n%s", got, want)
		}
	}
	if want := map[string]int{"made": 7, "unresolved": 2, "deferred": 2}; !reflect.DeepEqual(m.Counts, want) {
		t.Errorf("counts %v", m.Counts)
	}
	if err := m.Refused("the files could not be made"); why(err) != "usr/lib/gone: row framework (a folder) has no usr/lib/gone; declare \"source\" for it" {
		t.Errorf("refused: %v", err)
	}
	b, _ := os.ReadFile(filepath.Join(m.out, "deferred.json"))
	wantDeferred := "[\n {\n  \"path\": \"<volume group>/boot\",\n  \"recipe\": \"a\",\n  \"pack\": \"base\",\n  \"reason\": \"<volume group>/boot: its folder is named on the target\",\n  \"after\": []\n },\n {\n  \"path\": \"usr/lib/made-there\",\n  \"recipe\": \"a\",\n  \"pack\": \"base\",\n  \"reason\": \"a generates usr/lib/made-there on the target\",\n  \"after\": [\n   \"overlays\"\n  ]\n }\n]\n"
	if string(b) != wantDeferred {
		t.Errorf("deferred.json:\n%s", b)
	}
	if left, _ := filepath.Glob(filepath.Join(m.out, ".stage-*")); left != nil {
		t.Errorf("the row copies were left: %v", left)
	}
}

func TestATreeIsItsOwnFolderWithItsLinks(t *testing.T) {
	f := newFixture(t)
	dir := f.folderRow("kit", map[string]string{"Kit.framework/Versions/A/Kit": "kit", "Kit.framework/Versions/A/Resources/Info.plist": "info", "other/x": "not the tree"}, "")
	if err := os.Symlink("A", filepath.Join(dir, "Kit.framework/Versions/Current")); err != nil {
		t.Fatal(err)
	}
	f.sealRow("kit", dir, "")
	f.folderRow("runtime", map[string]string{"root/usr/lib/hao/libhao.dylib": "hao"}, "# hash: without root/usr/lib/hao/aot  # made later\n")
	const fw = "System/Library/Frameworks/Kit.framework"
	f.files("a", []any{
		map[string]any{"path": fw, "origin": rowOrigin("kit"), "tree": true},
		map[string]any{"path": fw + "/Versions/A/Resources/Info.plist", "origin": rowOrigin("kit"), "source": "other/x"},
		map[string]any{"path": "usr/lib/hao/aot", "origin": rowOrigin("runtime"), "tree": true},
		map[string]any{"path": "usr/lib/hao/if", "origin": rowOrigin("runtime"), "tree": true},
	}, nil, base(nil))
	m := f.make(Config{}, "a")
	man := m.manifest("base")
	files := man["files"].(map[string]any)
	if len(files) != 2 || files[fw+"/Versions/A/Kit"] == nil || m.file("base", fw+"/Versions/A/Resources/Info.plist") != "not the tree" {
		t.Errorf("files %v", files)
	}
	if want := map[string]any{fw + "/Versions/Current": map[string]any{"target": "A", "mode": "0755", "owner": "root:wheel"}}; !reflect.DeepEqual(man["links"], want) {
		t.Errorf("links %v", man["links"])
	}
	want := `{"path": "` + fw + `", "outcome": "made", "files": 1, "pack": "base", "recipe": "a", "writers": ["a"], "paths": ["` + fw + `/Versions/A/Kit"], "declared_separately": ["` + fw + `/Versions/A/Resources/Info.plist"]}`
	if got := m.entry(fw); got != want {
		t.Errorf("report:\n%s\nwant:\n%s", got, want)
	}
	// a tree the row's sha256 leaves out is made later: installed empty; any other missing tree is unresolved
	if o := m.outcome("usr/lib/hao/aot"); o.Outcome != "made" || len(o.Paths) != 0 {
		t.Errorf("%+v", o)
	}
	if o := m.outcome("usr/lib/hao/if"); o.Outcome != "unresolved" || o.Reason != "row runtime has no folder for usr/lib/hao/if" {
		t.Errorf("%+v", o)
	}
}

type tarEntry struct {
	name, body, link string
	mode             int64
	uid, gid         int
	mtime            int64
	dir              bool
	pax              map[string]string
}

func tarBytes(t *testing.T, zip bool, entries ...tarEntry) string {
	t.Helper()
	var b bytes.Buffer
	var w io.Writer = &b
	var z *gzip.Writer
	if zip {
		z = gzip.NewWriter(&b)
		w = z
	}
	tw := tar.NewWriter(w)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: e.mode, Uid: e.uid, Gid: e.gid, ModTime: unixTime(e.mtime), Size: int64(len(e.body)), Typeflag: tar.TypeReg,
			PAXRecords: e.pax, Format: tar.FormatPAX}
		switch {
		case e.dir:
			h.Typeflag, h.Name = tar.TypeDir, e.name+"/"
		case e.link != "":
			h.Typeflag, h.Linkname = tar.TypeSymlink, e.link
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if z != nil {
		z.Close()
	}
	return b.String()
}

func TestTarMembersKeepTheirModeOwnerTimeAndFolders(t *testing.T) {
	f := newFixture(t)
	f.folderRow("caches", map[string]string{"data.tar": tarBytes(t, false,
		tarEntry{name: "./Library", dir: true, mode: 0o755, mtime: 100},
		tarEntry{name: "./Library/Caches", dir: true, mode: 0o1777, uid: 0, gid: 80, mtime: 200},
		tarEntry{name: "./Library/Caches/empty", dir: true, mode: 0o700, uid: 501, gid: 20, mtime: 300},
		tarEntry{name: "./Library/Caches/a.cache", body: "cache a", mode: 0o600, uid: 501, gid: 20, mtime: 1700000000},
		tarEntry{name: "./Library/Caches/b.cache", body: "cache b", mode: 0o644, uid: 0, gid: 0, mtime: 1700000001},
	)}, "")
	member := func(name string, more map[string]any) map[string]any {
		d := map[string]any{"path": "Library/Caches/" + name, "origin": rowOrigin("caches"), "source": "data.tar!Library/Caches/" + name}
		for k, v := range more {
			d[k] = v
		}
		return d
	}
	f.files("a", []any{member("a.cache", nil), member("b.cache", map[string]any{"install": map[string]any{"mode": "0444"}}), member("c.cache", nil)}, nil, base(nil))
	m := f.make(Config{}, "a")
	man := m.manifest("base")
	wantFiles := map[string]any{
		"Library/Caches/a.cache": map[string]any{"sha256": sum("cache a"), "mode": "0600", "owner": "501:20", "flags": []any{}, "mtime": 1700000000.0},
		"Library/Caches/b.cache": map[string]any{"sha256": sum("cache b"), "mode": "0444", "owner": "0:0", "flags": []any{}},
	}
	wantDirs := map[string]any{"Library": map[string]any{"mode": "0755", "owner": "0:0", "mtime": 100.0},
		"Library/Caches":       map[string]any{"mode": "1777", "owner": "0:80", "mtime": 200.0},
		"Library/Caches/empty": map[string]any{"mode": "0700", "owner": "501:20", "mtime": 300.0}}
	if !reflect.DeepEqual(man["files"], wantFiles) || !reflect.DeepEqual(man["dirs"], wantDirs) {
		t.Errorf("manifest %v", man)
	}
	// the recipe's first file from that tar lists the folders its `tar -x` creates
	want := `{"path": "Library/Caches/a.cache", "outcome": "made", "files": 1, "pack": "base", "recipe": "a", "writers": ["a"], "paths": ["Library/Caches/a.cache"], "dirs": ["Library", "Library/Caches", "Library/Caches/empty"]}`
	if got := m.entry("Library/Caches/a.cache"); got != want {
		t.Errorf("report:\n%s", got)
	}
	if got := m.entry("Library/Caches/b.cache"); strings.Contains(got, "dirs") {
		t.Errorf("report:\n%s", got)
	}
	if o := m.outcome("Library/Caches/c.cache"); o.Reason != "row caches: no Library/Caches/c.cache in data.tar ('Library/Caches/c.cache')" {
		t.Errorf("%+v", o)
	}
}

func TestAnUnpackedArchive(t *testing.T) {
	f := newFixture(t)
	archive := tarBytes(t, true,
		tarEntry{name: "Library", dir: true, mode: 0o755, mtime: 10},
		tarEntry{name: "Library/Template", dir: true, mode: 0o775, uid: 501, gid: 20, mtime: 20, pax: map[string]string{"SCHILY.fflags": "hidden"}},
		tarEntry{name: "Library/Template/prefs.plist", body: "prefs", mode: 0o666, uid: 501, gid: 20, mtime: 30,
			pax: map[string]string{"LIBARCHIVE.xattr.com.apple.quarantine": "cQ", "LIBARCHIVE.xattr.com.apple.FinderInfo": "AAEC", "SCHILY.fflags": "uchg,compressed"}},
		tarEntry{name: "Library/Template/link", link: "prefs.plist", mode: 0o755, uid: 501, gid: 20, mtime: 40},
		tarEntry{name: "Library/Template/Trash", dir: true, mode: 0o700, mtime: 50},
		tarEntry{name: "Library/Template/Trash/junk", body: "junk", mode: 0o600, mtime: 60},
		tarEntry{name: "Library/Other", body: "other", mode: 0o644, mtime: 70},
	)
	f.row("template", archive, "")
	f.files("a", []any{
		map[string]any{"path": "Library/User Template", "origin": rowOrigin("template"), "tree": true, "unpack": true, "source": "!Library/Template",
			"exclude": []string{"Trash"}, "install": map[string]any{"owner": "root:wheel", "flags": []string{"restricted"}, "mode_clear": "0022", "drop_xattrs": []string{"com.apple.quarantine"}}},
		map[string]any{"path": "Library/Nothing", "origin": rowOrigin("template"), "tree": true, "unpack": true, "source": "!Library/Nope"},
	}, nil, base(nil))
	m := f.make(Config{}, "a")
	man := m.manifest("base")
	const top = "Library/User Template"
	want := map[string]any{"format": 1.0, "pack": "base", "phase": "installer",
		"files": map[string]any{top + "/prefs.plist": map[string]any{"sha256": sum("prefs"), "mode": "0644", "owner": "root:wheel", "mtime": 30.0,
			"flags": []any{"compressed", "restricted", "uchg"}, "xattrs": map[string]any{"com.apple.FinderInfo": "000102"}}},
		"dirs":  map[string]any{top: map[string]any{"mode": "0755", "owner": "root:wheel", "mtime": 20.0, "flags": []any{"hidden", "restricted"}, "set": true}},
		"links": map[string]any{top + "/link": map[string]any{"mode": "0755", "owner": "root:wheel", "mtime": 40.0, "target": "prefs.plist"}}}
	if !reflect.DeepEqual(man, want) {
		t.Errorf("manifest:\n%v\nwant:\n%v", man, want)
	}
	wantEntry := `{"path": "` + top + `", "outcome": "made", "files": 1, "pack": "base", "recipe": "a", "writers": ["a"], "paths": ["` + top + `/prefs.plist"], "archive": true, "dirs": ["` + top + `"], "links": ["` + top + `/link"]}`
	if got := m.entry(top); got != wantEntry {
		t.Errorf("report:\n%s\nwant:\n%s", got, wantEntry)
	}
	if o := m.outcome("Library/Nothing"); o.Reason != "row template: the archive has nothing at Library/Nope" {
		t.Errorf("%+v", o)
	}
}

// cpio is a ditto cpio (odc) of ENTRIES: name, mode, body.
func cpio(entries ...[3]any) string {
	var b bytes.Buffer
	for _, e := range append(entries, [3]any{"TRAILER!!!", 0, ""}) {
		name, body := e[0].(string), e[2].(string)
		fmt.Fprintf(&b, "070707%06o%06o%06o%06o%06o%06o%06o%011o%06o%011o%s\x00%s", 1, 2, e[1].(int), 501, 20, 1, 0, 1700000000, len(name)+1, len(body), name, body)
	}
	return b.String()
}

// double is an AppleDouble file with Finder info and one attribute.
func double(name, value string) string {
	var b bytes.Buffer
	be := binary.BigEndian
	b.Write([]byte{0, 5, 0x16, 7, 0, 2, 0, 0})
	b.Write(make([]byte, 16))
	binary.Write(&b, be, uint16(1))
	finder := make([]byte, 32)
	finder[0] = 'T'
	// the attribute block: "ATTR", its header with the count at 34, then each entry on a 4-byte boundary
	block := append([]byte("ATTR"), make([]byte, 30)...)
	block = append(block, 0, 1, 0, 0)
	const blockAt = 26 + 12 + 32
	entry := make([]byte, 11)
	be.PutUint32(entry, uint32(blockAt+len(block)+11+len(name)+1))
	be.PutUint32(entry[4:], uint32(len(value)))
	entry[10] = byte(len(name) + 1)
	block = append(block, entry...)
	block = append(block, []byte(name+"\x00"+value)...)
	binary.Write(&b, be, [3]uint32{9, 38, uint32(32 + len(block))})
	b.Write(finder)
	b.Write(block)
	return b.String()
}

func TestADittoCpioGivesItsAppleDoubleAttributes(t *testing.T) {
	f := newFixture(t)
	f.folderRow("user", map[string]string{"user-template.cpio": cpio(
		[3]any{".", 0o040755, ""},
		[3]any{"./Library", 0o040700, ""},
		[3]any{"./Library/prefs", 0o100644, "prefs"},
		[3]any{"./Library/._prefs", 0o100644, double("com.apple.lastuseddate#PS", "when")},
		[3]any{"./Library/._orphan", 0o100600, "not a double"},
		[3]any{"./Library/link", 0o120755, "prefs"},
	)}, "")
	f.files("a", []any{map[string]any{"path": "Library/User Template/Non_localized", "origin": rowOrigin("user"), "tree": true, "unpack": true,
		"source": "user-template.cpio!"}}, nil, base(nil))
	m := f.make(Config{}, "a")
	man := m.manifest("base")
	const top = "Library/User Template/Non_localized"
	finder := hex.EncodeToString(append([]byte{'T'}, make([]byte, 31)...))
	want := map[string]any{
		top + "/Library/prefs":    map[string]any{"sha256": sum("prefs"), "mode": "0644", "owner": "501:20", "mtime": 1700000000.0, "flags": []any{}, "xattrs": map[string]any{"com.apple.FinderInfo": finder, "com.apple.lastuseddate#PS": hex.EncodeToString([]byte("when"))}},
		top + "/Library/._orphan": map[string]any{"sha256": sum("not a double"), "mode": "0600", "owner": "501:20", "mtime": 1700000000.0, "flags": []any{}},
	}
	if !reflect.DeepEqual(man["files"], want) {
		t.Errorf("files:\n%v\nwant:\n%v", man["files"], want)
	}
	if dirs := man["dirs"].(map[string]any); len(dirs) != 1 || dirs[top+"/Library"] == nil {
		t.Errorf("dirs %v", dirs)
	}
	if links := man["links"].(map[string]any); !reflect.DeepEqual(links[top+"/Library/link"], map[string]any{"mode": "0755", "owner": "501:20", "mtime": 1700000000.0, "target": "prefs"}) {
		t.Errorf("links %v", links)
	}
}

func TestMakeOutputAndAMovedFile(t *testing.T) {
	f := newFixture(t)
	f.write("patches/a/make.sh", "mkdir -p \"$1/bin\" && printf tool > \"$1/bin/tool\" && chmod 755 \"$1/bin/tool\" && printf note > \"$1/note\"\n")
	f.write("root/usr/bin/python3", "apple's python")
	f.files("a", []any{
		map[string]any{"path": "usr/local/hao", "origin": map[string]any{"kind": "hao", "build": "bin"}, "tree": true, "install": map[string]any{"mode_clear": "0022"}},
		map[string]any{"path": "usr/local/note", "origin": map[string]any{"kind": "hao", "build": "note"}},
		map[string]any{"path": "usr/local/absent", "origin": map[string]any{"kind": "hao", "build": "nope"}},
		map[string]any{"path": "usr/bin/python3.apple", "origin": map[string]any{"kind": "apple", "moved_from": "usr/bin/python3"}},
		map[string]any{"path": "usr/bin/ruby.apple", "origin": map[string]any{"kind": "apple", "moved_from": "usr/bin/ruby"}},
	}, nil, base(nil))
	m := f.make(Config{BaseRoot: f.path("root")}, "a")
	files := m.manifest("base")["files"].(map[string]any)
	if got, want := files["usr/local/hao/tool"], (map[string]any{"sha256": sum("tool"), "mode": "0755", "owner": "root:wheel", "flags": []any{}}); !reflect.DeepEqual(got, want) {
		t.Errorf("%v", got)
	}
	if files["usr/local/note"] == nil || m.file("base", "usr/bin/python3.apple") != "apple's python" {
		t.Errorf("%v", files)
	}
	want := `{"path": "usr/bin/python3.apple", "outcome": "made", "files": 1, "pack": "base", "recipe": "a", "writers": ["a"], "paths": ["usr/bin/python3.apple"], "base": {"path": "usr/bin/python3", "sha256": "` + sum("apple's python") + `", "edited": true}}`
	if got := m.entry("usr/bin/python3.apple"); got != want {
		t.Errorf("report:\n%s", got)
	}
	for path, want := range map[string]string{"usr/local/absent": "a: its make.sh output has no nope", "usr/bin/ruby.apple": "usr/bin/ruby is not in " + f.path("root")} {
		if o := m.outcome(path); o.Outcome != "unresolved" || o.Reason != want {
			t.Errorf("%+v", o)
		}
	}
	// an output the build staged is read as it is, and make.sh does not run
	f.write("given/note", "staged")
	m = f.make(Config{Builds: map[string]string{"a": f.path("given")}, Only: []string{"usr/local/note", "usr/local/hao"}}, "a")
	if m.file("base", "usr/local/note") != "staged" || m.outcome("usr/local/hao").Reason != "a: its make.sh output has no bin" || len(m.Report) != 2 {
		t.Errorf("%+v", m.Report)
	}
}

func editFixture(t *testing.T) *fixture {
	f := newFixture(t)
	f.folderRow("oclp_hardware", map[string]string{
		"install-map.json":           `{"entries": [{"destination": "/` + metalFramework + `", "operation": "Merge System Volume", "support_package_relative_path": "13.2.1-25/` + metalFramework + `"}]}`,
		"payload/13.2.1-25/" + metal: "oclp-metal"}, "")
	f.folderRow("tahoe_native_donors", map[string]string{"payload/native/usr/tahoe/lib": "tahoe lib"}, "")
	f.write("system/usr/lib/libz.dylib", "golden gate libz")
	return f
}

func TestEditsStartFromTheirLayerAndApplyInSetOrder(t *testing.T) {
	f := editFixture(t)
	f.files("a", []any{map[string]any{"path": metal, "edits": "edits/m.json", "install": map[string]any{"flags": []string{"restricted"}}},
		map[string]any{"path": "usr/lib/libz.dylib", "edits": "edits/z.json"},
		map[string]any{"path": "usr/tahoe/lib", "edits": "edits/t.json"},
		map[string]any{"path": "usr/lib/copy.dylib", "edits": "edits/c.json", "input": map[string]any{"kind": "apple", "path": "usr/lib/libz.dylib"}},
		map[string]any{"path": "usr/lib/absent.dylib", "edits": "edits/n.json"},
	}, map[string]any{"m.json": editSpec(metal, "oclp", true), "z.json": editSpec("usr/lib/libz.dylib", "apple", false),
		"t.json": editSpec("usr/tahoe/lib", "tahoe", false), "c.json": editSpec("usr/lib/copy.dylib", "apple", false), "n.json": editSpec("usr/lib/absent.dylib", "apple", false)}, base(nil))
	f.files("b", metalEdit, metalSpec, base(nil))
	edits := &fakeEdits{read: FileRef{Kind: "apple", Path: "usr/lib/libz.dylib"}}
	m := f.make(Config{System: f.path("system"), Edits: edits}, "a", "b")
	for path, want := range map[string]string{metal: "oclp-metal +a/edits/m.json +b/edits/m.json", "usr/lib/libz.dylib": "golden gate libz +a/edits/z.json",
		"usr/tahoe/lib": "tahoe lib +a/edits/t.json", "usr/lib/copy.dylib": "golden gate libz +a/edits/c.json"} {
		if got := m.file("base", path); got != want {
			t.Errorf("%s holds %q, want %q", path, got, want)
		}
	}
	if string(edits.got) != "golden gate libz" {
		t.Errorf("the file an edit asked for: %q", edits.got)
	}
	var chain Change
	for _, c := range edits.calls {
		if c.Path == metal {
			chain = c
		}
	}
	if want := []EditSpec{{"a", "edits/m.json", f.path("patches/a/edits/m.json")}, {"b", "edits/m.json", f.path("patches/b/edits/m.json")}}; !reflect.DeepEqual(chain.Specs, want) {
		t.Errorf("specs %v", chain.Specs)
	}
	// the last declaration with install attributes gives them; the base is what the first edit read
	if got := m.manifest("base")["files"].(map[string]any)[metal].(map[string]any)["flags"]; !reflect.DeepEqual(got, []any{"restricted"}) {
		t.Errorf("flags %v", got)
	}
	want := `{"path": "` + metal + `", "outcome": "made", "files": 1, "pack": "base", "recipe": "b", "writers": ["a", "b"], "paths": ["` + metal + `"], "base": {"path": "` + metal + `", "sha256": "` + sum("oclp-metal") + `", "edited": true}}`
	if got := m.entry(metal); got != want {
		t.Errorf("report:\n%s\nwant:\n%s", got, want)
	}
	if got := m.entry("usr/lib/copy.dylib"); !strings.Contains(got, `"base": {"path": "usr/lib/libz.dylib"`) {
		t.Errorf("report:\n%s", got)
	}
	if o := m.outcome("usr/lib/absent.dylib"); o.Reason != "usr/lib/absent.dylib is not in the Golden Gate system at "+f.path("system") {
		t.Errorf("%+v", o)
	}
	// what the patch engine refuses is the path's reason; without an engine no edit is made
	m = f.make(Config{System: f.path("system"), Edits: &fakeEdits{fail: "e: found 0 of 1 at 0x0"}, Only: []string{metal}}, "a", "b")
	if o := m.outcome(metal); o.Outcome != "unresolved" || o.Reason != "e: found 0 of 1 at 0x0" {
		t.Errorf("%+v", o)
	}
	m = f.make(Config{System: f.path("system"), Only: []string{metal}}, "a", "b")
	if o := m.outcome(metal); o.Outcome != "unresolved" {
		t.Errorf("%+v", o)
	}
}

func TestAWholeFileReplacesWhatWasEditedBeforeAndIsReportedAsReplacing(t *testing.T) {
	f := editFixture(t)
	f.row("ours", "our metal", "")
	f.files("a", metalEdit, metalSpec, base(nil))
	f.files("b", []any{map[string]any{"path": metal, "origin": rowOrigin("ours")}}, nil, base(nil))
	f.files("c", metalEdit, metalSpec, base(nil))
	m := f.make(Config{Edits: &fakeEdits{}}, "a", "b", "c")
	if got := m.file("base", metal); got != "our metal +c/edits/m.json" {
		t.Errorf("%q", got)
	}
	m = f.make(Config{Edits: &fakeEdits{}}, "a", "b")
	want := `{"path": "` + metal + `", "outcome": "made", "files": 1, "pack": "base", "recipe": "b", "writers": ["a", "b"], "paths": ["` + metal + `"], "base": {"path": "` + metal + `", "sha256": "` + sum("oclp-metal") + `", "edited": false}}`
	if got := m.entry(metal); m.file("base", metal) != "our metal" || got != want {
		t.Errorf("report:\n%s", got)
	}
}

func TestWhatOnlyTheTargetCanMake(t *testing.T) {
	f := editFixture(t)
	const kext = "EFI/OC/Kexts/HaoExec.kext"
	f.folderRow("kexts", map[string]string{"HaoExec.kext/Contents/MacOS/HaoExec": "exec", "HaoExec.kext/Contents/Info.plist": "info"}, "")
	op := func(path, op string, args map[string]any) map[string]any {
		return map[string]any{"format": 1, "path": path, "origin": map[string]any{"kind": "hao"},
			"edits": []any{map[string]any{"id": "s", "kind": "op", "op": op, "args": args, "reason": "x"}}}
	}
	gated := editSpec("usr/lib/libz.dylib", "apple", false)
	gated["when_target"] = "model_gates"
	other := editSpec("usr/lib/other.dylib", "apple", false)
	other["when_target"] = "another_mac"
	f.files("oc", []any{
		map[string]any{"path": kext, "origin": rowOrigin("kexts"), "tree": true},
		map[string]any{"path": kext + "/Contents/MacOS/HaoExec", "edits": "edits/stamp.json"},
		map[string]any{"path": "EFI/OC/config.plist", "edits": "edits/config.json"},
		map[string]any{"path": "System/Library/KernelCollections/BootKernelExtensions.kc", "edits": "edits/kc.json"},
		map[string]any{"path": "usr/lib/hao/native-identities", "origin": map[string]any{"kind": "hao"}, "after": []string{"overlays"}},
		map[string]any{"path": "usr/lib/libz.dylib", "edits": "edits/gated.json"},
		map[string]any{"path": "usr/lib/other.dylib", "edits": "edits/other.json"},
		map[string]any{"path": "usr/lib/later.dylib", "edits": "edits/later.json", "after": []string{"usr/lib/libz.dylib"}},
	}, map[string]any{
		"stamp.json":  op(kext+"/Contents/MacOS/HaoExec", "hao.stamp", map[string]any{"kernel_collection": "System/Library/KernelCollections/BootKernelExtensions.kc"}),
		"config.json": editSpec("EFI/OC/config.plist", "oclp", false),
		"kc.json":     op("System/Library/KernelCollections/BootKernelExtensions.kc", "kc.link", map[string]any{}),
		"gated.json":  gated, "other.json": other, "later.json": editSpec("usr/lib/later.dylib", "apple", false),
	}, base(nil))
	m := f.make(Config{System: f.path("system"), Edits: &fakeEdits{}}, "oc")
	for path, want := range map[string]string{
		kext + "/Contents/MacOS/HaoExec":                           `"outcome": "deferred", "reason": "` + kext + `/Contents/MacOS/HaoExec is made on the target (hao.stamp)", "pack": "base", "recipe": "oc", "after": ["System/Library/KernelCollections/BootKernelExtensions.kc"]}`,
		"EFI/OC/config.plist":                                      `"outcome": "deferred", "reason": "the EFI partition is built on the target (OpenCore config from build-efi)", "pack": "base", "recipe": "oc", "after": []}`,
		"System/Library/KernelCollections/BootKernelExtensions.kc": `"reason": "System/Library/KernelCollections/BootKernelExtensions.kc is made on the target (kc.link)", "pack": "base", "recipe": "oc", "after": []}`,
		"usr/lib/later.dylib":                                      `"reason": "usr/lib/later.dylib: oc edits/later.json is applied on the target", "pack": "base", "recipe": "oc", "after": ["usr/lib/libz.dylib"]}`,
		"usr/lib/other.dylib":                                      `"outcome": "skipped", "reason": "oc edits/other.json: the target has no platform_data another_mac", "pack": "base", "recipe": "oc"}`,
	} {
		if got := m.entry(path); !strings.HasSuffix(got, want) {
			t.Errorf("report:\n%s\nwant it to end:\n%s", got, want)
		}
	}
	// the gated edit applies on this target; the tree leaves out the file that is declared on its own
	if m.file("base", "usr/lib/libz.dylib") != "golden gate libz +oc/edits/gated.json" || m.file("base", kext+"/Contents/Info.plist") != "info" {
		t.Error("the files made here are not right")
	}
	if _, err := os.Stat(filepath.Join(m.out, "base/files", kext, "Contents/MacOS/HaoExec")); err == nil {
		t.Error("the stamped program was installed from the tree")
	}
	// deferred.json: a path after what it names, and what waits for the overlays last
	var order []map[string]any
	b, _ := os.ReadFile(filepath.Join(m.out, "deferred.json"))
	json.Unmarshal(b, &order)
	var paths []string
	for _, d := range order {
		paths = append(paths, d["path"].(string))
	}
	want := []string{"EFI/OC/config.plist", "System/Library/KernelCollections/BootKernelExtensions.kc", "usr/lib/later.dylib", kext + "/Contents/MacOS/HaoExec", "usr/lib/hao/native-identities"}
	if !reflect.DeepEqual(paths, want) {
		t.Errorf("deferred order %v", paths)
	}
}

func TestDeferredOrderPutsAPathAfterWhatItNames(t *testing.T) {
	var in []any
	for _, x := range [][]string{{"z-first"}, {"a-last", "z-first"}, {"m", overlays}, {"k", "m"}} {
		after := []any{}
		for _, a := range x[1:] {
			after = append(after, a)
		}
		in = append(in, x[0], after)
	}
	got := deferredOrder(objects(in))
	var paths []string
	for _, o := range got {
		paths = append(paths, str(get(o, "path")))
	}
	// k waits for m, m for everything else: the cycle-free part first, then the rest in path order
	if want := []string{"z-first", "a-last", "k", "m"}; !reflect.DeepEqual(paths, want) {
		t.Errorf("%v", paths)
	}
}

func TestTheLastWriterDecidesThePackAndARecipeInNoSelectedPackIsLeftOut(t *testing.T) {
	f := editFixture(t)
	f.pack("gpu", map[string]any{"detect": map[string]any{"oclp_patchsets": []string{"Intel Ivy Bridge"}}, "phase": "live-capable"})
	f.pack("other", map[string]any{"detect": map[string]any{"board_ids": []string{"Mac-0000"}}})
	f.row("one", "one", "")
	f.files("a", metalEdit, metalSpec, base(nil))
	f.files("b", metalEdit, metalSpec, map[string]any{"pack": "gpu"})
	f.files("c", []any{map[string]any{"path": "usr/lib/c", "origin": rowOrigin("one")}}, nil, map[string]any{"pack": "other"})
	f.files("d", []any{map[string]any{"path": "usr/lib/d", "origin": rowOrigin("one")}}, nil)
	m := f.make(Config{Edits: &fakeEdits{}}, "a", "b", "c", "d")
	man := m.manifest("gpu")
	if man["phase"] != "live-capable" || man["files"].(map[string]any)[metal] == nil || !reflect.DeepEqual(m.Packs, []string{"gpu"}) {
		t.Errorf("%v %v", man, m.Packs)
	}
	for path, want := range map[string]string{"usr/lib/c": `{"path": "usr/lib/c", "outcome": "unpacked", "reason": "c is in no pack", "pack": null}`,
		"usr/lib/d": `{"path": "usr/lib/d", "outcome": "unpacked", "reason": "d is in no pack", "pack": null}`} {
		if got := m.entry(path); got != want {
			t.Errorf("report:\n%s", got)
		}
	}
	// chosen by name, as the Recovery's packs are
	m = f.make(Config{Edits: &fakeEdits{}, Packs: []string{"other"}}, "a", "b", "c", "d")
	if !reflect.DeepEqual(m.Packs, []string{"other"}) || m.outcome(metal).Outcome != "unpacked" {
		t.Errorf("%v", m.Report)
	}
}

func TestARowIsReadFromItsCheckedCopy(t *testing.T) {
	f := newFixture(t)
	f.row("spec", "row bytes", "")
	f.write("pipeline/inputs/common/missing", strings.Repeat("0", 64)+" "+f.path("store/not-there")+"\n")
	f.files("a", []any{map[string]any{"path": "usr/lib/x", "origin": rowOrigin("spec")}, map[string]any{"path": "usr/lib/y", "origin": rowOrigin("missing")}}, nil, base(nil))
	m := f.make(Config{}, "a")
	if m.file("base", "usr/lib/x") != "row bytes" || m.outcome("usr/lib/y").Reason != "row missing is not resolved" {
		t.Errorf("%+v", m.Report)
	}
	// a row that is there and is not what its sha256 says stops everything, and nothing is left of its copy
	f.write("store/spec", "other")
	out := filepath.Join(t.TempDir(), "out")
	_, err := f.tryMake(Config{Out: out}, "a")
	var stop *work.Stop
	if !errors.As(err, &stop) || !strings.Contains(stop.Why, f.path("store/spec")+" is not "+sum("row bytes")) {
		t.Fatalf("%v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(out, ".stage-*")); left != nil {
		t.Errorf("left: %v", left)
	}
	if _, err := os.Stat(filepath.Join(out, "report.json")); err == nil {
		t.Error("a report was written")
	}
}

func TestMakeReturnsWhenItsContextEnds(t *testing.T) {
	f := newFixture(t)
	f.row("one", "one", "")
	f.files("a", []any{map[string]any{"path": "usr/lib/x", "origin": rowOrigin("one")}}, nil, base(nil))
	f.pack("base", map[string]any{"detect": map[string]any{"any_intel": true}})
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(work.ErrStopped)
	out := filepath.Join(t.TempDir(), "out")
	_, err := Make(ctx, nil, Config{Tree: f.tree, Set: f.write("set.txt", "a\n"), Target: f.path("pipeline/targets/m.json"), Donor: "25G342", Out: out})
	if !errors.Is(err, work.ErrStopped) {
		t.Fatalf("%v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(out, ".stage-*")); left != nil {
		t.Errorf("left: %v", left)
	}
}

func TestARecipeThatDoesNotFitStopsMake(t *testing.T) {
	f := newFixture(t)
	f.recipe("gpu", map[string]any{"stage": "post", "pack": "base", "requires": map[string]any{"os": "any", "donor": "any", "cpu": "any", "gpu": []string{"amd-navi"}, "firmware": "any"}})
	_, err := f.tryMake(Config{}, "gpu")
	if why(err) != "gpu: requires not met on MacBookPro9,2 (None/25G342): gpu intel-ivb is not one of amd-navi" {
		t.Errorf("%v", err)
	}
}
