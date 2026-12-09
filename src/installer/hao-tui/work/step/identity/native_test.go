package identity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// The cases of patches/golden-gate-native-identities/tests, on the same fixtures: made from this Mac's Apple-signed
// /usr/bin/true and /usr/bin/false (their x86_64 slices). Nothing is installed outside a temporary folder; only
// codesign, lipo and clang run.

const nativeRecipe = "../../../../../../patches/golden-gate-native-identities"

func sh(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v: %s", name, args, err, out)
	}
	return string(out)
}

func codesignCDHash(t *testing.T, file string) string {
	t.Helper()
	for line := range strings.SplitSeq(sh(t, codesign, "-dvvv", "-a", "x86_64", file), "\n") {
		if v, ok := strings.CutPrefix(line, "CDHash="); ok {
			return strings.TrimSpace(v)
		}
	}
	t.Fatalf("no CDHash for %s", file)
	return ""
}

// resign signs ad hoc, with entitlements: the XML and DER blobs signatureProfile requires, as codesign writes them.
func resign(t *testing.T, file, identifier string) {
	t.Helper()
	ents := filepath.Join(t.TempDir(), "entitlements")
	os.WriteFile(ents, []byte(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict>`+
		`<key>com.example.flag</key><true/><key>com.example.count</key><integer>3</integer></dict></plist>`), 0644)
	sh(t, codesign, "-f", "-s", "-", "-i", identifier, "--entitlements", ents, file)
}

func openRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

func x8664(t *testing.T, root *os.Root, name string) (*signature, []byte) {
	t.Helper()
	at := x8664Signature(root, name)
	if !at.ok {
		t.Fatalf("%s has no x86_64 slice", name)
	}
	data, err := sliceBytes(root, name, at)
	if err != nil {
		t.Fatal(err)
	}
	return at.sig, data
}

type fixture struct {
	dir            string
	system, source *os.Root
	trueHash       string
}

func hasX8664(file string) bool {
	out, _ := exec.Command("lipo", "-archs", file).Output()
	return strings.Contains(string(out), "x86_64")
}

// newFixture is the Python tests' setUp.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	for _, p := range []string{"/usr/bin/true", "/usr/bin/false"} {
		if !hasX8664(p) {
			t.Skipf("needs an Apple-signed x86_64 slice in %s", p)
		}
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sys, src := filepath.Join(dir, "system"), filepath.Join(dir, "source")
	for _, d := range []string{sys + "/usr/bin", sys + "/usr/lib/hao", src + "/usr/bin"} {
		os.MkdirAll(d, 0755)
	}
	cp := func(from, to string) { sh(t, "cp", from, to) }
	// re-signed ad hoc from the Apple original at the same path: a row
	cp("/usr/bin/true", src+"/usr/bin/kept")
	cp("/usr/bin/true", sys+"/usr/bin/kept")
	resign(t, sys+"/usr/bin/kept", "com.apple.true")
	// the identifier changed: not the same program
	cp("/usr/bin/true", src+"/usr/bin/renamed")
	cp("/usr/bin/true", sys+"/usr/bin/renamed")
	resign(t, sys+"/usr/bin/renamed", "com.example.renamed")
	// another program under the original's identifier at its path
	cp("/usr/bin/true", src+"/usr/bin/other")
	os.WriteFile(dir+"/other.c", []byte("static const char pad[16384] = {1};\nint main(int c, char **v) { return pad[c] + (v != 0); }\n"), 0644)
	sh(t, "clang", "-arch", "x86_64", "-O1", dir+"/other.c", "-o", sys+"/usr/bin/other")
	resign(t, sys+"/usr/bin/other", "com.apple.true")
	// no original anywhere
	cp("/usr/bin/false", sys+"/usr/bin/orphan")
	resign(t, sys+"/usr/bin/orphan", "com.apple.false")
	// still Apple-signed: not a candidate
	cp("/usr/bin/true", sys+"/usr/bin/apple")
	// listed by hao as a stub
	cp("/usr/bin/true", src+"/usr/bin/stub")
	cp("/usr/bin/true", sys+"/usr/bin/stub")
	resign(t, sys+"/usr/bin/stub", "com.apple.stub")
	os.WriteFile(sys+"/"+stubList, []byte("# test\n"+codesignCDHash(t, sys+"/usr/bin/stub")+"  "+strings.Repeat("0", 40)+"  arm64e  x\n"), 0644)
	return &fixture{dir, openRoot(t, sys), openRoot(t, src), codesignCDHash(t, "/usr/bin/true")}
}

// entry is the fixture's programs.txt entry for a re-signed /usr/bin/true: its own digests, true's cdhash.
func (f *fixture) entry(t *testing.T, rel string, change func(p *program)) *program {
	t.Helper()
	_, data := x8664(t, f.system, rel)
	p, err := signatureProfile(data, 12)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := contentDigest(data)
	if err != nil {
		t.Fatal(err)
	}
	out := &program{path: rel, recipe: "test", builds: []build{{f.trueHash, digest, p.entitlements, p.policy}}}
	if change != nil {
		change(out)
	}
	return out
}

func (f *fixture) kept(t *testing.T) []*program { return []*program{f.entry(t, "usr/bin/kept", nil)} }

func me() owner { return owner{os.Getuid(), os.Getgid()} }

var ctx = context.Background()

func TestCDHashMatchesCodesign(t *testing.T) {
	f := newFixture(t)
	bin := openRoot(t, "/usr/bin")
	apple, _ := x8664(t, bin, "true")
	mine, _ := x8664(t, f.system, "usr/bin/kept")
	if apple.cdhash != f.trueHash || mine.cdhash != codesignCDHash(t, f.system.Name()+"/usr/bin/kept") || apple.adhoc || !mine.adhoc {
		t.Fatalf("%+v %+v", apple, mine)
	}
}

func TestScan(t *testing.T) {
	f := newFixture(t)
	got, err := scan(ctx, nil, f.system, []*os.Root{f.source}, f.kept(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Refused.Paths) != 0 || len(got.Rows) != 1 || got.Rows[0].Path != "usr/bin/kept" ||
		got.Rows[0].Observed != codesignCDHash(t, f.system.Name()+"/usr/bin/kept") || got.Rows[0].Reference != f.trueHash {
		t.Fatalf("%+v", got)
	}
	if !slices.Equal(got.Skipped.Paths, []string{"usr/bin/orphan", "usr/bin/other", "usr/bin/renamed", "usr/bin/stub"}) {
		t.Fatalf("%v", got.Skipped.Paths)
	}
	for p, want := range map[string]string{"usr/bin/renamed": "identifier", "usr/bin/other": "another program", "usr/bin/stub": "stub-identities", "usr/bin/orphan": "no original"} {
		if why, _ := got.Skipped.Why(p); !strings.Contains(why, want) {
			t.Errorf("%s: %s", p, why)
		}
	}
}

func TestFirstSourceWithTheOriginalWins(t *testing.T) {
	f := newFixture(t)
	empty := openRoot(t, t.TempDir())
	got, err := scan(ctx, nil, f.system, []*os.Root{empty, f.source}, f.kept(t))
	if err != nil || len(got.Rows) != 1 || got.Rows[0].Source != f.source.Name()+"/usr/bin/kept" {
		t.Fatalf("%+v %v", got, err)
	}
}

func mode(t *testing.T, root *os.Root, name string) os.FileMode {
	t.Helper()
	st, err := root.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func TestInstall(t *testing.T) {
	f := newFixture(t)
	got, record, err := install(ctx, nil, f.system, []*os.Root{f.source}, me(), f.kept(t))
	if err != nil {
		t.Fatal(err)
	}
	copied, _ := f.system.ReadFile(Originals + "/usr/bin/kept")
	apple, _ := os.ReadFile("/usr/bin/true")
	if !bytes.Equal(copied, apple) || mode(t, f.system, Originals+"/usr/bin/kept") != 0644 || mode(t, f.system, Originals) != 0755 || mode(t, f.system, List) != 0644 {
		t.Fatal("the original is not copied whole with its modes")
	}
	list, _ := f.system.ReadFile(List)
	var rows []string
	for line := range strings.SplitSeq(strings.TrimSuffix(string(list), "\n"), "\n") {
		if !strings.HasPrefix(line, "#") {
			rows = append(rows, line)
		}
	}
	if want := codesignCDHash(t, f.system.Name()+"/usr/bin/kept") + "  " + f.trueHash + "  x86_64  usr/lib/hao/originals/usr/bin/kept"; len(rows) != 1 || rows[0] != want {
		t.Fatalf("%q", rows)
	}
	var parsed struct {
		Rows    []map[string]any
		Skipped map[string]string
		Sources []string
		Sum     string `json:"list_sha256"`
	}
	if err = json.Unmarshal(record, &parsed); err != nil || len(parsed.Rows) != 1 || len(got.Rows) != 1 || parsed.Sum != work.SHA256(list) || len(parsed.Skipped) != 4 {
		t.Fatalf("%s: %v", record, err)
	}
	// an installed original is not itself scanned, so a second run gives the same list
	if _, _, err = install(ctx, nil, f.system, []*os.Root{f.source}, me(), f.kept(t)); err != nil {
		t.Fatal(err)
	}
	if again, _ := f.system.ReadFile(List); !bytes.Equal(again, list) {
		t.Fatal("a second run gives another list")
	}
}

func stopWith(t *testing.T, err error, want string) {
	t.Helper()
	var stop *work.Stop
	if !errors.As(err, &stop) || !strings.Contains(stop.Why, want) {
		t.Fatalf("%v, not a stop with %q", err, want)
	}
}

func TestInstallNeverWritesThroughALink(t *testing.T) {
	f := newFixture(t)
	elsewhere := t.TempDir()
	sys := f.system.Name()
	os.Symlink(elsewhere, sys+"/usr/lib/hao/originals")
	_, _, err := install(ctx, nil, f.system, []*os.Root{f.source}, me(), f.kept(t))
	stopWith(t, err, "is not a directory")
	if left, _ := os.ReadDir(elsewhere); len(left) != 0 {
		t.Fatal("written through the link")
	}
	os.Remove(sys + "/usr/lib/hao/originals")
	os.Symlink(elsewhere+"/list", sys+"/"+List)
	_, _, err = install(ctx, nil, f.system, []*os.Root{f.source}, me(), f.kept(t))
	stopWith(t, err, "is a link; nothing written")
	if _, err = os.Lstat(elsewhere + "/list"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the list was written through the link")
	}
	os.Remove(sys + "/" + List)
	keep := elsewhere + "/keep"
	os.WriteFile(keep, []byte("unchanged"), 0644)
	if err = os.Link(keep, sys+"/"+List); err != nil { // a hard link: refused, not emptied
		t.Fatal(err)
	}
	_, _, err = install(ctx, nil, f.system, []*os.Root{f.source}, me(), f.kept(t))
	stopWith(t, err, "is not a plain file of its own; nothing written")
	if b, _ := os.ReadFile(keep); string(b) != "unchanged" {
		t.Fatal("the other name's file was emptied")
	}
	// A folder of the System that is a link, anywhere on the way.
	os.Remove(sys + "/" + List)
	os.Rename(sys+"/usr/lib/hao", sys+"/usr/lib/hao.real")
	os.Symlink("hao.real", sys+"/usr/lib/hao")
	_, _, err = install(ctx, nil, f.system, []*os.Root{f.source}, me(), f.kept(t))
	stopWith(t, err, "usr/lib/hao is not a directory (a link or a file); nothing written")
	if _, err = os.Lstat(sys + "/usr/lib/hao.real/" + filepath.Base(List)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("written through the linked folder")
	}
}

func TestUnlistedProgramIsRefused(t *testing.T) {
	f := newFixture(t)
	got, err := scan(ctx, nil, f.system, []*os.Root{f.source}, nil)
	if err != nil || len(got.Rows) != 0 || !slices.Equal(got.Refused.Paths, []string{"usr/bin/kept"}) {
		t.Fatalf("%+v %v", got, err)
	}
	if why, _ := got.Refused.Why("usr/bin/kept"); !strings.Contains(why, "not in programs.txt") {
		t.Fatal(why)
	}
	_, _, err = install(ctx, nil, f.system, []*os.Root{f.source}, me(), nil)
	stopWith(t, err, "usr/bin/kept")
	for _, p := range []string{List, Originals, Record} {
		if _, err = f.system.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s was written", p)
		}
	}
}

func TestLibrariesMustBeTheListedOnes(t *testing.T) {
	f := newFixture(t)
	wanted := []*program{f.entry(t, "usr/bin/kept", func(p *program) { p.libs = []string{"/usr/lib/libextra.dylib"} })}
	f.system.WriteFile("usr/lib/libextra.dylib", nil, 0644) // its recipe ran: the line applies
	got, err := scan(ctx, nil, f.system, []*os.Root{f.source}, wanted)
	why, _ := got.Refused.Why("usr/bin/kept")
	if err != nil || len(got.Rows) != 0 || !strings.Contains(why, "adds none") || !strings.Contains(why, "programs.txt allows ['/usr/lib/libextra.dylib'] (test)") {
		t.Fatalf("%q %v", why, err)
	}
}

func TestALineWhoseLibrariesAreNotInstalledDoesNotApply(t *testing.T) {
	// its recipe is not in this set: the line is skipped, and a re-signed program it would have covered is still refused
	f := newFixture(t)
	wanted := []*program{f.entry(t, "usr/bin/kept", func(p *program) { p.libs = []string{"/usr/lib/libabsent.dylib"} })}
	got, err := scan(ctx, nil, f.system, []*os.Root{f.source}, wanted)
	skipped, _ := got.Skipped.Why("usr/bin/kept")
	refused, _ := got.Refused.Why("usr/bin/kept")
	if err != nil || len(got.Rows) != 0 || !strings.Contains(skipped, "not in this set") || !strings.Contains(refused, "not in programs.txt") {
		t.Fatalf("%q %q %v", skipped, refused, err)
	}
}

func TestOriginalMustHaveAPinnedCDHash(t *testing.T) {
	f := newFixture(t)
	for _, c := range []struct {
		change func(b *build)
		words  string
	}{
		{func(b *build) { b.ref = strings.Repeat("1", 40) }, "has cdhash"},
		{func(b *build) { b.digest = strings.Repeat("2", 64) }, "is not a line programs.txt pins"},
		{func(b *build) { b.ents = strings.Repeat("3", 64) }, "is not a line programs.txt pins"},
		{func(b *build) { b.policy = strings.Repeat("4", 64) }, "is not a line programs.txt pins"},
	} {
		got, err := scan(ctx, nil, f.system, []*os.Root{f.source}, []*program{f.entry(t, "usr/bin/kept", func(p *program) { c.change(&p.builds[0]) })})
		why, _ := got.Refused.Why("usr/bin/kept")
		if err != nil || len(got.Rows) != 0 || !strings.Contains(why, c.words) {
			t.Errorf("%s: %q %v", c.words, why, err)
		}
	}
	// The four values must match one line together: two lines that hold them between them do not.
	good := f.entry(t, "usr/bin/kept", nil).builds[0]
	a, b := good, good
	a.digest, b.policy = strings.Repeat("2", 64), strings.Repeat("4", 64)
	got, err := scan(ctx, nil, f.system, []*os.Root{f.source}, []*program{{path: "usr/bin/kept", recipe: "test", builds: []build{a, b}}})
	if why, _ := got.Refused.Why("usr/bin/kept"); err != nil || len(got.Rows) != 0 || !strings.Contains(why, "is not a line programs.txt pins") {
		t.Fatalf("%q %v", why, err)
	}
}

func TestContentDigestIgnoresOnlyTheSignature(t *testing.T) {
	f := newFixture(t)
	_, data := x8664(t, f.system, "usr/bin/kept")
	_, apple := x8664(t, openRoot(t, "/usr/bin"), "true")
	a, errA := contentDigest(data)
	b, errB := contentDigest(apple)
	if errA != nil || errB != nil || a != b { // re-signing alone
		t.Fatalf("%s %s %v %v", a, b, errA, errB)
	}
	changed := bytes.Clone(data)
	changed[32+int(le.Uint32(data[20:]))+64] ^= 0xff // a byte after the load commands
	if c, _ := contentDigest(changed); c == a {
		t.Fatal("a changed byte keeps the digest")
	}
}

func TestListedProgramThatIsNotEnrolledIsRefused(t *testing.T) {
	f := newFixture(t)
	listed := append(f.kept(t), f.entry(t, "usr/bin/orphan", nil)) // re-signed, no original anywhere
	got, err := scan(ctx, nil, f.system, []*os.Root{f.source}, listed)
	if why, _ := got.Refused.Why("usr/bin/orphan"); err != nil || !strings.Contains(why, "listed but not enrolled, and not an Apple-signed program either: no original at this path in any source") {
		t.Fatalf("%q %v", why, err)
	}
	// A listed program that is still Apple's own needs no row and stops nothing.
	listed = append(f.kept(t), &program{path: "usr/bin/apple", recipe: "test", builds: []build{{}}})
	if got, err = scan(ctx, nil, f.system, []*os.Root{f.source}, listed); err != nil || len(got.Refused.Paths) != 0 {
		t.Fatalf("%+v %v", got.Refused, err)
	}
}

func TestDERAndXMLEntitlementsMustAgree(t *testing.T) {
	good := []byte{0x30, 0x0d, 0x02, 0x01, 0x01, 0xb0, 0x08, 0x30, 0x06, 0x0c, 0x01, 0x6b, 0x01, 0x01, 0xff}
	got, end, err := der(good, 0, len(good), 0)
	want := typed{kind: 'a', a: []typed{{kind: 'i', i: big.NewInt(1)}, {kind: 'd', d: map[string]typed{"k": {kind: 'b', b: true}}}}}
	if err != nil || end != len(good) || !got.equal(want) {
		t.Fatalf("%+v %v", got, err)
	}
	yes, _ := typedOf(map[string]any{"k": true}, 0)
	one, _ := typedOf(map[string]any{"k": uint64(1)}, 0)
	if yes.equal(one) || !yes.equal(want.a[1]) { // a boolean is not an integer
		t.Fatal("a boolean equals an integer")
	}
	for _, bad := range [][]byte{
		{0x30, 0x05, 0x0c, 0x09}, // runs past its container
		{0x01, 0x01, 0x01},       // BOOLEAN 01
		{0x02, 0x02, 0x00, 0x05}, // INTEGER not minimal
		{0x0c, 0x81, 0x01, 0x61}, // length not minimal
		{0xb0, 0x0a, 0x30, 0x03, 0x0c, 0x01, 0x6b, 0x30, 0x03, 0x0c, 0x01, 0x6b},                                     // pair not a pair
		bytes.Repeat([]byte{0x30, 0x80}, 40),                                                                         // too deep / bad length
		{0xb0, 0x0c, 0x30, 0x04, 0x0c, 0x01, 0x6b, 0x05, 0x30, 0x04, 0x0c, 0x01, 0x6b, 0x05},                         // an unsupported tag
		{0xb0, 0x10, 0x30, 0x06, 0x0c, 0x01, 0x6b, 0x01, 0x01, 0xff, 0x30, 0x06, 0x0c, 0x01, 0x6b, 0x01, 0x01, 0x00}, // a key twice
		{0x0c, 0x02, 0xff, 0xfe}, // a string that is not text
		{0x02, 0x00},             // an empty INTEGER
		{0x0c},                   // cut
	} {
		if _, _, err := der(bad, 0, len(bad), 0); err == nil {
			t.Errorf("accepted %x", bad)
		}
	}
	neg, _, err := der([]byte{0x02, 0x02, 0xff, 0x7f}, 0, 4, 0)
	if err != nil || neg.i.Int64() != -129 {
		t.Fatalf("%v %v", neg.i, err)
	}
}

func TestEntitlementsDigestIsPythonsJSON(t *testing.T) {
	v, err := typedOf(map[string]any{"b": true, "a": []any{uint64(3), int64(-2), "x\"y\\z\n\x7fé\U0001f600"}, "c": map[string]any{}, "d": []any{}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	b := string(pyjson.Dumps(v.value(), -1, true))
	// json.dumps(_typed({...}), sort_keys=True)
	const want = `["d", {"a": ["a", [["i", 3], ["i", -2], ["s", "x\"y\\z\n\u007f` + "\\u00e9\\ud83d\\ude00" + `"]]], "b": ["b", true], "c": ["d", {}], "d": ["a", []]}]`
	if b != want {
		t.Fatalf("%q\n%q", b, want)
	}
	for _, bad := range []any{1.5, []byte("x"), nil, map[string]any{"k": 2.0}} {
		if _, err := typedOf(bad, 0); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	deep := any("x")
	for range maxDepth + 2 {
		deep = []any{deep}
	}
	if _, err := typedOf(deep, 0); err == nil {
		t.Error("accepted entitlements too deep")
	}
	for _, text := range []string{"{ a = 1; }", "  <?xml version=\"1.0\"?><plist><dict/></plist>", "<dict/>", ""} {
		if _, err := xmlEntitlements([]byte(text)); err == nil {
			t.Errorf("accepted %q as XML entitlements", text)
		}
	}
}

func TestSignatureProfileIsStrict(t *testing.T) {
	f := newFixture(t)
	_, data := x8664(t, f.system, "usr/bin/kept")
	p, err := signatureProfile(data, 12)
	if err != nil || p.cdhash != codesignCDHash(t, f.system.Name()+"/usr/bin/kept") || p.identifier != "com.apple.true" {
		t.Fatalf("%+v %v", p, err)
	}
	at, _ := signatureCommand(data)
	dataoff := int(le.Uint32(data[at+8:]))
	edit := func(change func(b []byte)) []byte {
		b := bytes.Clone(data)
		change(b)
		return b
	}
	cd := dataoff + int(be.Uint32(data[dataoff+16:])) // the CodeDirectory (first blob)
	hashOffset := int(be.Uint32(data[cd+16:]))
	blobAt := func(k int) int { return dataoff + int(be.Uint32(data[dataoff+12+8*k+4:])) }
	for _, c := range []struct {
		name, want string
		data       []byte
	}{
		{"the CodeDirectory's slot is 2", "SuperBlob", edit(func(b []byte) { be.PutUint32(b[dataoff+12:], 2) })},
		{"slot -5 (XML) emptied", "special slot -5 does not hash its blob", edit(func(b []byte) { clear(b[cd+hashOffset-32*5 : cd+hashOffset-32*4]) })},
		{"bytes past the signature", "signature or __LINKEDIT not where codesign puts them", append(bytes.Clone(data), make([]byte, 16)...)},
		{"slot -3 (resources) set", "special slot -3 is not empty", edit(func(b []byte) { b[cd+hashOffset-32*3] = 1 })},
		{"slot -4 set", "special slot -4 is not empty", edit(func(b []byte) { b[cd+hashOffset-32*4] = 1 })},
		{"slot -6 set", "special slot -6 is not empty", edit(func(b []byte) { b[cd+hashOffset-32*6] = 1 })},
		{"not ad hoc", "CodeDirectory is not a plain SHA-256 ad hoc one", edit(func(b []byte) { be.PutUint32(b[cd+12:], 0) })},
		{"SHA-1", "CodeDirectory is not a plain SHA-256 ad hoc one", edit(func(b []byte) { b[cd+37] = 1 })},
		{"16 KiB pages", "CodeDirectory is not a plain SHA-256 ad hoc one", edit(func(b []byte) { b[cd+39] = 14 })},
		{"a code limit before the signature", "CodeDirectory is not a plain SHA-256 ad hoc one", edit(func(b []byte) { be.PutUint32(b[cd+32:], uint32(dataoff-1)) })},
		{"an old version", "CodeDirectory is not a plain SHA-256 ad hoc one", edit(func(b []byte) { be.PutUint32(b[cd+8:], 0x20100) })},
		{"a CMS that is not empty", "SuperBlob", edit(func(b []byte) { be.PutUint32(b[blobAt(4)+4:], 9) })},
		{"another CMS magic", "CMS not the empty ad hoc one", edit(func(b []byte) { b[blobAt(4)+3] = 2 })},
		{"requirements of another magic", "CMS not the empty ad hoc one, or no requirements blob", edit(func(b []byte) { b[blobAt(1)+3] = 9 })},
		{"changed requirements", "special slot -2 does not hash its blob", edit(func(b []byte) { b[blobAt(1)+int(be.Uint32(b[blobAt(1)+4:]))-1] ^= 1 })},
		{"changed XML entitlements", "special slot -5 does not hash its blob", edit(func(b []byte) { b[blobAt(2)+20] ^= 1 })},
		{"changed DER entitlements", "special slot -7 does not hash its blob", edit(func(b []byte) { b[blobAt(3)+12] ^= 1 })},
		{"four blobs", "not an ad hoc SuperBlob", edit(func(b []byte) { be.PutUint32(b[dataoff+8:], 4) })},
		{"a slot twice", "SuperBlob blobs not contiguous after the index", edit(func(b []byte) { be.PutUint32(b[dataoff+12+8:], 0) })},
		{"a gap between blobs", "SuperBlob blobs not contiguous after the index", edit(func(b []byte) { be.PutUint32(b[dataoff+12+8+4:], be.Uint32(b[dataoff+12+8+4:])+4) })},
		{"a longer SuperBlob than the space", "not an ad hoc SuperBlob", edit(func(b []byte) { be.PutUint32(b[dataoff+4:], uint32(len(b))) })},
		{"another SuperBlob magic", "not an ad hoc SuperBlob", edit(func(b []byte) { b[dataoff+3] = 0xc1 })},
		{"a signature that is not at the end", "signature or __LINKEDIT not where codesign puts them", edit(func(b []byte) { le.PutUint32(b[at+12:], le.Uint32(b[at+12:])-16) })},
		{"two signature commands", "not exactly one code signature and one __LINKEDIT", edit(func(b []byte) {
			cmds, _ := commands(b)
			for _, c := range cmds {
				if c.cmd == 0x29 || c.cmd == 0x26 { // data in code or function starts: also 16 bytes long
					le.PutUint32(b[c.at:], 0x1d)
					return
				}
			}
			t.Fatal("no 16-byte command to turn into a second signature")
		})},
		{"not a Mach-O", "not a 64-bit Mach-O slice", data[4:]},
		{"empty", "not a 64-bit Mach-O slice", nil},
	} {
		if _, err := signatureProfile(c.data, 12); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	// With the pages of an arm64 slice it is another layout.
	if _, err = signatureProfile(data, 14); err == nil {
		t.Error("an x86_64 signature passes as one with 16 KiB pages")
	}
	// A bundle's resource seal in slot -3 passes only where it is allowed.
	sealed := edit(func(b []byte) { b[cd+hashOffset-32*3] = 1 })
	if q, err := signatureProfile(sealed, 12, 3); err != nil || q.policy == p.policy || q.entitlements != p.entitlements {
		t.Fatalf("%v", err)
	}
}

func TestDylibs(t *testing.T) {
	_, data := x8664(t, openRoot(t, "/usr/bin"), "true")
	libs, err := dylibs(data)
	if err != nil || !slices.Contains(libs, lib{0xc, "/usr/lib/libSystem.B.dylib"}) {
		t.Fatalf("%v %v", libs, err)
	}
	if got := less([]lib{{0xc, "a"}, {0xc, "a"}, {0xc, "b"}}, []lib{{0xc, "a"}, {0x80000018, "b"}}); !slices.Equal(got, []lib{{0xc, "a"}, {0xc, "b"}}) {
		t.Fatalf("%v", got)
	}
}

func TestProgramsFile(t *testing.T) {
	inRepo, err := os.ReadFile(nativeRecipe + "/src/programs.txt")
	if err != nil {
		t.Fatal(err)
	}
	if string(inRepo) != programsText {
		t.Fatal("work/step/identity/programs.txt is not the recipe's src/programs.txt: copy it and rebuild")
	}
	programs, err := loadPrograms(programsText)
	if err != nil || len(programs) != 6 {
		t.Fatalf("%d programs, %v", len(programs), err)
	}
	for _, p := range programs {
		if len(p.builds) == 0 || !strings.HasPrefix(p.path, "System/") || !strings.HasPrefix(p.recipe, "golden-gate-") {
			t.Errorf("%+v", p)
		}
		for _, l := range p.libs {
			if !strings.HasPrefix(l, "/") {
				t.Errorf("%s: %s", p.path, l)
			}
		}
	}
	const line = "System/A B.app/Contents/MacOS/A B  some-recipe  +/usr/lib/x.dylib  =%s  ~%s  %%%s  !%s\n"
	r := func(c string, n int) string { return strings.Repeat(c, n) }
	two := strings.NewReplacer("%%", "%").Replace(line)
	fill := func(a, b, c, d string) string {
		return strings.Replace(strings.Replace(strings.Replace(strings.Replace(two, "%s", a, 1), "%s", b, 1), "%s", c, 1), "%s", d, 1)
	}
	got, err := loadPrograms(fill(r("a", 40), r("b", 64), r("c", 64), r("4", 64)) + fill(r("d", 40), r("e", 64), r("f", 64), r("4", 64)))
	if err != nil || len(got) != 1 || got[0].path != "System/A B.app/Contents/MacOS/A B" || got[0].recipe != "some-recipe" || !slices.Equal(got[0].libs, []string{"/usr/lib/x.dylib"}) ||
		len(got[0].builds) != 2 || !slices.Contains(got[0].builds, build{r("a", 40), r("b", 64), r("c", 64), r("4", 64)}) || slices.Contains(got[0].builds, build{r("a", 40), r("e", 64), r("c", 64), r("4", 64)}) {
		t.Fatalf("%+v %v", got, err)
	}
	pins := "=" + r("1", 40) + "  ~" + r("2", 64) + "  %" + r("3", 64) + "  !" + r("4", 64)
	for _, bad := range []string{
		"usr/bin/x  r  +/usr/lib/x.dylib\n", // no pinned original
		"usr/bin/x  r  /no-plus\n",
		"usr/bin/x  r  " + pins + "  =" + r("5", 40) + "\n",                                                  // two originals on one line
		"usr/bin/x  r  =" + r("1", 39) + "  ~" + r("2", 64) + "\n",                                           // a short cdhash
		"usr/bin/x  r  =" + r("A", 40) + "  ~" + r("2", 64) + "  %" + r("3", 64) + "  !" + r("4", 64) + "\n", // not lower case
		"usr/bin/x  " + pins + "\n",                                                                          // no recipe: the first pin is taken for it, and one is missing
		"usr/bin/x  r  " + pins + "\nusr/bin/x  other  " + pins + "\n",
		"usr/bin/x  r  " + pins + "\nusr/bin/x  r  +/usr/lib/y.dylib  " + pins + "\n",
		"usr/bin/x  r  +relative.dylib  " + pins + "\n",
	} {
		if _, err := loadPrograms(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if got, err := loadPrograms("# only a comment\n\n   \n"); err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
}

func TestOriginalThatFailsAnchorAppleIsDropped(t *testing.T) {
	f := newFixture(t)
	if ok, _, err := verifyApple(ctx, "/usr/bin/true", "x86_64"); !ok || err != nil {
		t.Fatal("Apple's true fails anchor apple")
	}
	if ok, why, err := verifyApple(ctx, f.system.Name()+"/usr/bin/kept", "x86_64"); ok || err != nil || why == "" {
		t.Fatal("a re-signed program passes anchor apple")
	}
	// A source whose "original" is not Apple's own passes every reader's check of a signature here only if it has a CMS;
	// one that is ad hoc is skipped before any copy. Install's own check after the copy is the last one: with an
	// original that fails it, the copy is removed and the list is not written.
	listed := f.kept(t)
	got, err := scan(ctx, nil, f.system, []*os.Root{f.source}, listed)
	if err != nil || len(got.Rows) != 1 {
		t.Fatal(err)
	}
	// the source changes between the scan and the copy: what is copied no longer passes
	broken, _ := f.source.ReadFile("usr/bin/kept")
	at := x8664Signature(f.source, "usr/bin/kept")
	broken[at.offset+uint64(at.sig.limit)/2] ^= 0xff // a byte of the x86_64 slice's signed code
	evil := openRoot(t, t.TempDir())
	evil.MkdirAll("usr/bin", 0755)
	evil.WriteFile("usr/bin/kept", broken, 0755)
	_, _, err = install(ctx, nil, f.system, []*os.Root{evil}, me(), listed)
	if err == nil {
		t.Fatal("installed an original whose bytes do not match its signature")
	}
	if _, statErr := f.system.Lstat(Originals + "/usr/bin/kept"); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("the failing original was left behind (%v)", err)
	}
	if _, statErr := f.system.Lstat(List); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("a list was written")
	}
}

// StubPrograms.
func TestArchField(t *testing.T) {
	line := "A.app/Contents/MacOS/A  r  @arm64e  =" + strings.Repeat("1", 40) + "  ~" + strings.Repeat("2", 64) + "  %" + strings.Repeat("3", 64) + "  !" + strings.Repeat("4", 64) + "\n"
	got, err := loadPrograms(line)
	if err != nil || got[0].arch != "arm64e" {
		t.Fatalf("%+v %v", got, err)
	}
	for _, bad := range []string{"@x86_64", "@arm64e  +/usr/lib/x.dylib", "@arm64e  @arm64"} {
		if _, err := loadPrograms(strings.Replace(line, "@arm64e", bad, 1)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if got, err = loadPrograms(strings.Replace(line, "@arm64e  ", "", 1)); err != nil || got[0].arch != "" {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestArchSliceAndContents(t *testing.T) {
	fat := be.AppendUint32(be.AppendUint32(nil, 0xcafebabe), 2)
	for _, v := range []uint32{0x0100000c, 0x80000002, 4096, 10, 14, 0x01000007, 3, 8192, 20, 14} {
		fat = be.AppendUint32(fat, v)
	}
	if off, size, ok := archSlice(fat, "arm64e"); !ok || off != 4096 || size != 10 {
		t.Fatal("arm64e")
	}
	if _, _, ok := archSlice(fat, "arm64"); ok {
		t.Fatal("arm64")
	}
	if c, ok := contentsOf("System/X.app/Contents/MacOS/X"); !ok || c != "System/X.app/Contents" {
		t.Fatal(c)
	}
	if _, ok := contentsOf("usr/bin/x"); ok {
		t.Fatal("usr/bin/x is no bundle's executable")
	}
}

func cycle() []byte {
	var b []byte
	for range 4 {
		for i := 1; i < 256; i++ {
			b = append(b, byte(i))
		}
	}
	return b
}

func TestSlack(t *testing.T) {
	reference := cycle()
	// moved with the signature
	if slackProblem(&profile{slackAt: 116, slack: reference[100:140]}, reference, 16) != "" || slackProblem(&profile{slackAt: 116, slack: reference[100:140]}, reference, 0) == "" {
		t.Fatal("moved")
	}
	// exactly the original's bytes, then zeros, pass
	if slackProblem(&profile{slackAt: 100, slack: append(bytes.Clone(reference[100:]), make([]byte, 3000)...)}, reference, 0) != "" {
		t.Fatal("longer than the original")
	}
	// any other byte is refused
	for _, p := range []*profile{{slackAt: 10, slack: append(bytes.Clone(reference[10:12]), 0x41)},
		{slackAt: uint64(len(reference) - 1), slack: append(bytes.Clone(reference[len(reference)-1:]), 0x41)}} { // past the original: zero only
		if !strings.Contains(slackProblem(p, reference, 0), "not the original") {
			t.Fatal("another byte passes")
		}
	}
	// selective zeroing is refused
	zeroed := bytes.Clone(reference[100:200])
	zeroed[7] = 0
	if got := slackProblem(&profile{slackAt: 100, slack: zeroed}, reference, 0); got != "signature slack at offset 0x6b is not the original's byte there (or zero past its end)" {
		t.Fatal(got)
	}
	// moved by more than there is: nothing of the original is there
	if slackProblem(&profile{slackAt: 4, slack: []byte{0}}, reference, 16) == "" {
		t.Fatal("slack from before the original passes")
	}
}

// HeaderOnlyRead: the scan reads each executable's headers and signature only; its results are those of reading the
// whole file.
func TestSameSignatureAsTheWholeFile(t *testing.T) {
	if !hasX8664("/usr/bin/true") {
		t.Skip("needs /usr/bin/true with an x86_64 slice")
	}
	dir := t.TempDir()
	root := openRoot(t, dir)
	sh(t, "lipo", "/usr/bin/true", "-thin", "x86_64", "-output", dir+"/thin")
	sh(t, "cp", "/usr/bin/true", dir+"/adhoc")
	sh(t, "cp", "/usr/bin/true", dir+"/true")
	sh(t, "cp", "/usr/bin/false", dir+"/false")
	resign(t, dir+"/adhoc", "com.example.adhoc")
	names := []string{"true", "false", "thin", "adhoc"}
	thin, _ := os.ReadFile(dir + "/thin")
	for n, cut := range []int{16, 31, 32, 200, len(thin) / 2, len(thin) - 1} { // truncated: header, load commands, signature
		name := "cut" + string(rune('0'+n))
		os.WriteFile(dir+"/"+name, thin[:cut], 0644)
		names = append(names, name)
	}
	os.WriteFile(dir+"/text", bytes.Repeat([]byte("#!/bin/sh\n"), 1000), 0644)
	names = append(names, "text")
	signed := 0
	for _, name := range names {
		data, _ := os.ReadFile(dir + "/" + name)
		var whole *signature
		var offset, size uint64
		ok := false
		if len(data) >= 4 && (bytes.Equal(data[:4], magic64) || bytes.Equal(data[:4], fat32) || bytes.Equal(data[:4], fat64)) {
			var places []place
			if bytes.Equal(data[:4], magic64) && len(data) >= 8 {
				places = []place{{int32(le.Uint32(data[4:])), 0, uint64(len(data))}}
			} else if len(data) >= 8 {
				places, _ = headSlices(data)
			}
			for _, p := range places {
				if p.cpu == cpuX8664 {
					whole, offset, size, ok = sliceSignature(spanOf(data, p.offset, p.size)), p.offset, p.size, true
				}
			}
		}
		got := x8664Signature(root, name)
		if got.ok != ok || !reflect.DeepEqual(got.sig, whole) || ok && (got.offset != offset || got.size != size) {
			t.Errorf("%s: %+v, the whole file gives %+v", name, got.sig, whole)
		}
		if ok {
			if b, err := sliceBytes(root, name, got); err != nil || !bytes.Equal(b, sub(data, offset, offset+size)) {
				t.Errorf("%s: the slice's bytes", name)
			}
		}
		if got.sig != nil {
			signed++
		}
	}
	if signed != 4 {
		t.Fatalf("%d of the four whole programs have a signature", signed)
	}
}

type countingReader struct {
	r io.ReaderAt
	n int
}

func (c *countingReader) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.r.ReadAt(p, off)
	c.n += n
	return n, err
}

func TestReadsHeadersAndSignatureOnly(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(dir+"/big.c", []byte("static const char pad[4 << 20] = {1};\nint main(int c, char **v) { return pad[c] + (v != 0); }\n"), 0644)
	sh(t, "clang", "-arch", "x86_64", "-O1", dir+"/big.c", "-o", dir+"/big")
	resign(t, dir+"/big", "com.example.big")
	f, err := os.Open(dir + "/big")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, _ := f.Stat()
	if st.Size() <= 4<<20 {
		t.Fatal("the program is not big")
	}
	counted := &countingReader{r: f}
	sig := sliceSignature(newSpan(counted, uint64(st.Size()), 0, uint64(st.Size()), 4096))
	if sig == nil || sig.cdhash != codesignCDHash(t, dir+"/big") {
		t.Fatalf("%+v", sig)
	}
	// 4 KiB of headers, the signature blob (32 bytes of hashes per 4 KiB page, so under 1% of the file)
	if counted.n >= 4096+4096+int(st.Size())/100 {
		t.Fatalf("read %d bytes of %d", counted.n, st.Size())
	}
}

func TestWalkOrderAndWhatItSkips(t *testing.T) {
	f := newFixture(t)
	sys := f.system.Name()
	// A link to a program, a link to a folder, a program that nobody may execute and one under 4 KiB are not looked at;
	// a folder's files come before its folders.
	os.Symlink("kept", sys+"/usr/bin/link")
	os.Symlink("bin", sys+"/usr/sbin")
	os.MkdirAll(sys+"/usr/bin/zdir", 0755)
	os.MkdirAll(sys+"/a/b", 0755)
	sh(t, "cp", sys+"/usr/bin/orphan", sys+"/usr/bin/zdir/inner")
	sh(t, "cp", sys+"/usr/bin/orphan", sys+"/a/b/deep")
	sh(t, "cp", sys+"/usr/bin/orphan", sys+"/top")
	sh(t, "cp", sys+"/usr/bin/orphan", sys+"/usr/bin/noexec")
	os.Chmod(sys+"/usr/bin/noexec", 0644)
	os.MkdirAll(sys+"/"+Originals+"/usr/bin", 0755)
	sh(t, "cp", sys+"/usr/bin/orphan", sys+"/"+Originals+"/usr/bin/orphan")
	var order []string
	count, err := candidates(ctx, nil, f.system, func(rel string, _ *signature, _ found) error {
		order = append(order, rel)
		return nil
	})
	want := []string{"top", "a/b/deep", "usr/bin/kept", "usr/bin/orphan", "usr/bin/other", "usr/bin/renamed", "usr/bin/stub", "usr/bin/zdir/inner"}
	if err != nil || !slices.Equal(order, want) {
		t.Fatalf("%v %v", order, err)
	}
	// top, a, usr | b | deep | bin, lib | 8 files and zdir (usr/sbin is a link to a folder: not counted) | inner | hao | stub-identities (originals left out)
	if count.executables != 9 || count.entries != 3+1+1+2+9+1+1+1 {
		t.Fatalf("%+v", count)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = candidates(cancelled, nil, f.system, func(string, *signature, found) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// test_edits.py: the declared files are the list, the record and the originals of every listed program.
func TestDeclaredFiles(t *testing.T) {
	b, err := os.ReadFile(nativeRecipe + "/patch.json")
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		Files []struct{ Path string }
		Step  struct{ Writes []string } `json:"target_step"`
	}
	if err = json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	var declared []string
	for _, f := range p.Files {
		declared = append(declared, f.Path)
	}
	programs, _ := loadPrograms(programsText)
	want := []string{List, Record}
	for _, pr := range programs {
		if _, err := os.Stat("../../../../../../patches/" + pr.recipe); err != nil {
			continue // a line of a recipe that is no longer in the repository
		}
		want = append(want, Originals+"/"+pr.path)
		if pr.arch != "" {
			contents, _ := contentsOf(pr.path)
			for _, bb := range bundleBound {
				want = append(want, Originals+"/"+contents+"/"+bb.name)
			}
		}
	}
	slices.Sort(want)
	slices.Sort(declared)
	writes := slices.Sorted(slices.Values(p.Step.Writes))
	if !slices.Equal(declared, want) || !slices.Equal(writes, want) {
		t.Fatalf("declared %v\nwrites %v\nwant %v", declared, writes, want)
	}
}

func FuzzReaders(f *testing.F) {
	if data, err := os.ReadFile("/usr/bin/true"); err == nil && len(data) > 8 {
		if places, err := headSlices(data[:min(4096, len(data))]); err == nil {
			for _, p := range places {
				if s := sub(data, p.offset, p.offset+p.size); len(s) > 0 {
					f.Add(s)
				}
			}
		}
	}
	f.Add([]byte{0xcf, 0xfa, 0xed, 0xfe, 7, 0, 0, 1, 3, 0, 0, 0, 2, 0, 0, 0, 1, 0, 0, 0, 16, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x1d, 0, 0, 0, 16, 0, 0, 0, 48, 0, 0, 0, 12, 0, 0, 0, 0xfa, 0xde, 0x0c, 0xc0, 0, 0, 0, 12, 0, 0, 0, 0})
	f.Add([]byte{0x30, 0x0d, 0x02, 0x01, 0x01, 0xb0, 0x08, 0x30, 0x06, 0x0c, 0x01, 0x6b, 0x01, 0x01, 0xff})
	f.Fuzz(func(t *testing.T, b []byte) {
		// No reader may panic or read past its bytes; what the strict reader accepts, the kernel's reader reads the same.
		sig := sliceSignature(spanOf(b, 0, uint64(len(b))))
		if p, err := signatureProfile(b, 12); err == nil {
			if sig == nil || sig.cdhash != p.cdhash || sig.identifier != p.identifier || !sig.adhoc {
				t.Fatalf("the strict reader accepts what the first reads otherwise: %+v %+v", p, sig)
			}
			slackProblem(p, b, 0)
		}
		signatureProfile(b, 14, 3)
		contentDigest(b)
		dylibs(b)
		sliceRecord(b)
		specialSlots(b)
		signatureCommand(b)
		archSlice(b, "arm64e")
		if len(b) >= 4 {
			headSlices(b)
		}
		sameProgram(b, b, uint32(len(b)))
		der(b, 0, len(b), 0)
		xmlEntitlements(b)
		loadPrograms(string(b))
	})
}
