package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/codesig"
)

// The pieces of the stub maker on hao-runtime's own small test programs (work/codesig/testdata/corpus: no Apple
// binaries). The whole of it, from skeletons to signed stubs, runs on Apple's files: TestRealArchive.

func corpus(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("../codesig/testdata/corpus", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func wantErr(t *testing.T, err error, needle string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), needle) {
		t.Errorf("got %v, want %q", err, needle)
	}
}

// TestRoot is the first part of tests/tools/test_root.py: a link through System/Cryptexes resolves into the cryptex
// folder and is recorded under ROOT, the same path as with the cryptex in place.
func TestRoot(t *testing.T) {
	out, _ := filepath.EvalSymlinks(t.TempDir())
	graft, sys, cx := out+"/graft", out+"/sys", out+"/os"
	for _, c := range [][2]string{{graft, graft + "/" + Cryptexes + "/OS"}, {sys, cx}} {
		top, inner := c[0], c[1]
		os.MkdirAll(top+"/System/Cryptexes", 0o755)
		os.MkdirAll(top+"/System/Volumes/Preboot", 0o755)
		os.Symlink("../../System/Volumes/Preboot/Cryptexes/OS", top+"/System/Cryptexes/OS")
		os.MkdirAll(inner+"/usr/bin", 0o755)
		os.MkdirAll(inner+"/usr/libexec", 0o755)
		os.WriteFile(inner+"/usr/bin/applethin", []byte("x"), 0o755)
		os.Symlink("../bin/applethin", inner+"/usr/libexec/link")
	}
	r, err := NewRoot(sys, map[string]string{"OS": cx})
	if err != nil {
		t.Fatal(err)
	}
	via := sys + "/System/Cryptexes/OS/usr/libexec/link"
	if got := r.Relpath(via); got != "System/Volumes/Preboot/Cryptexes/OS/usr/bin/applethin" {
		t.Error(got)
	}
	if got := r.Host(r.Resolve(via)); got != cx+"/usr/bin/applethin" {
		t.Error(got)
	}
	g, _ := NewRoot(graft, nil)
	if got := g.Relpath(graft + "/System/Cryptexes/OS/usr/libexec/link"); got != r.Relpath(via) {
		t.Error(got)
	}
	if got := r.Relpath(out + "/elsewhere"); !strings.HasPrefix(got, "..") {
		t.Error("a path outside the root reads as inside:", got)
	}
	if got := r.Tree(cx + "/usr/bin/applethin"); got != sys+"/"+Cryptexes+"/OS/usr/bin/applethin" {
		t.Error(got)
	}
	for _, bad := range []map[string]string{{"1OS": cx}, {"OS": ""}, {"OS": out + "/none"}, {"O-S": cx}} {
		if _, err := NewRoot(sys, bad); err == nil {
			t.Error("accepted", bad)
		}
	}
}

func TestDroppedConstraints(t *testing.T) {
	cd, sum := strings.Repeat("a", 40), strings.Repeat("b", 64)
	got, err := readDropped("f", []byte("# comment\n\nusr/bin/x self "+cd+" "+sum+" # why\nusr/bin/x library "+cd+" "+sum+"\n"))
	if err != nil || len(got["usr/bin/x"]) != 2 || !got["usr/bin/x"][pin{"self", cd, sum}] {
		t.Fatal(got, err)
	}
	for _, line := range []string{"usr/bin/x self " + cd, "usr/bin/x other " + cd + " " + sum, "usr/bin/x self " + cd[1:] + " " + sum,
		"usr/bin/x self " + strings.ToUpper(cd) + " " + sum, "a path/x self " + cd + " " + sum} {
		_, err := readDropped("f", []byte("ok/x self "+cd+" "+sum+"\n"+line+"\n"))
		wantErr(t, err, "f:2: not PATH SLOT CDHASH SHA256")
	}
}

func withCommand(mo []byte, cmd uint32) []byte {
	out := bytes.Clone(mo)
	at := 32 + int(le.Uint32(mo[20:]))
	le.PutUint32(out[at:], cmd)
	le.PutUint32(out[at+4:], 16)
	clear(out[at+8 : at+16])
	le.PutUint32(out[16:], le.Uint32(mo[16:])+1)
	le.PutUint32(out[20:], le.Uint32(mo[20:])+16)
	return out
}

// TestRules: a program with a load command the table does not name, or a refused one, gets no stub.
func TestRules(t *testing.T) {
	arm := corpus(t, "macho/exec-arm64e")
	if err := checkRules(arm); err != nil {
		t.Fatal(err)
	}
	wantErr(t, checkRules(withCommand(arm, 0x7777)), "load command 0x7777 has no stub identity rule")
	wantErr(t, checkRules(withCommand(arm, 0x5)), "LC_UNIXTHREAD: an arm64 entry state the kernel would start")
	wantErr(t, checkRules(withCommand(arm, 0x25)), "LC_VERSION_MIN_IPHONEOS: not a macOS executable")
	wantErr(t, checkRules(withCommand(arm, 0xD)), "LC_ID_DYLIB: an executable that is also a dylib")
	wantErr(t, checkRules(withCommand(arm, 0x80000035)), "LC_FILESET_ENTRY: a kernel collection")
	enc := withCommand(arm, 0x2C)
	le.PutUint32(enc[32+int(le.Uint32(arm[20:]))+4:], 24)
	le.PutUint32(enc[20:], le.Uint32(arm[20:])+24)
	le.PutUint32(enc[32+int(le.Uint32(arm[20:]))+16:], 1)
	wantErr(t, checkRules(enc), "cryptid nonzero: the program's code is encrypted")
	nopie := bytes.Clone(arm)
	le.PutUint32(nopie[24:], le.Uint32(arm[24:])&^mhPIE)
	wantErr(t, checkRules(nopie), "not MH_PIE")
	wantErr(t, checkRules(arm[:16]), "not a thin 64-bit Mach-O")
	for cmd, r := range rules {
		if r.action == "refuse" && r.reason == "" || r.name == "" {
			t.Errorf("rule 0x%x has no words", cmd)
		}
	}
	if len(rules) != 39 {
		t.Errorf("%d rules, the Python's table has 39", len(rules))
	}
}

func TestEligible(t *testing.T) {
	for name, want := range map[string]string{"macho/exec-arm64e": "", "macho/exec-arm64": "", "macho/fat-x86_64-arm64e": "already has x86_64",
		"macho/lib-arm64e": "no arm64 executable slice", "codesig/linker-adhoc": "not a Mach-O"} {
		if got := eligible(corpus(t, name)); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	nomain := bytes.Clone(corpus(t, "macho/exec-arm64e"))
	for c := range codesig.LoadCommands(nomain, "", 0) {
		if c.Cmd == lcMain {
			le.PutUint32(nomain[c.Off:], 0x31) // LC_NOTE in its place
		}
	}
	if got := eligible(nomain); got != "no LC_MAIN (kernel or static image)" {
		t.Error(got)
	}
}

// TestSliceRecord: the stub names the arm slice it was made for; an unsigned slice, or one whose signature does not
// verify, is refused.
func TestSliceRecord(t *testing.T) {
	arm := corpus(t, "macho/exec-arm64e")
	rec, sig, err := sliceRecord(arm)
	if err != nil || len(rec) != 32 || string(rec[:8]) != "haoslice" || rec[8] != 1 || rec[9] != sig.HashType || !bytes.Equal(rec[12:], sig.CDHash) {
		t.Fatal(rec, err)
	}
	changed := bytes.Clone(arm)
	changed[0x40] ^= 1
	_, _, err = sliceRecord(changed)
	wantErr(t, err, "the arm slice's code signature is not valid (page 0")
	var x86 []byte
	for _, s := range codesig.Slices(corpus(t, "macho/fat-x86_64-arm64e")) {
		if s.CPU == codesig.CPUX8664 {
			x86 = s.Data
		}
	}
	_, _, err = sliceRecord(x86)
	wantErr(t, err, "is not code signed")
	_, _, err = sliceRecord(arm[:40])
	wantErr(t, err, "the arm slice's load commands")
}

// TestApplyIdentity: the stub takes the program's build version, source version, stack size and flags, in the room
// its header has, and its other bytes do not move.
func TestApplyIdentity(t *testing.T) {
	arm := corpus(t, "macho/exec-arm64e")
	var stub []byte
	for _, s := range codesig.Slices(corpus(t, "macho/fat-x86_64-arm64e")) {
		if s.CPU == codesig.CPUX8664 {
			stub = s.Data
		}
	}
	armBV, _ := buildVersion(arm, "arm slice")
	first, _ := firstSectionOffset(stub)
	out, err := applyIdentity(stub, arm, []string{})
	if err != nil {
		t.Fatal(err)
	}
	if bv, err := buildVersion(out, "stub"); err != nil || bv != armBV {
		t.Error(bv, armBV, err)
	}
	if !bytes.Equal(out[first:], stub[first:]) || len(out) != len(stub) {
		t.Error("bytes after the header moved")
	}
	if d1, _ := codesig.SectionsDigest(out); d1 == "" {
		t.Error("no digest")
	} else if d0, _ := codesig.SectionsDigest(stub); d0 != d1 {
		t.Error("the sections' digest changed")
	}
	_, err = applyIdentity(stub, arm, []string{"/usr/lib/hao"})
	wantErr(t, err, "the relinked stub's rpaths [] are not hao-stub's ['/usr/lib/hao']")
	other := bytes.Clone(arm)
	for c := range codesig.LoadCommands(other, "", 0) {
		if c.Cmd == lcLoadDylinker {
			copy(other[c.Off+12:], "/usr/lib/dyle")
		}
	}
	_, err = applyIdentity(stub, other, []string{})
	wantErr(t, err, "the arm slice's LC_LOAD_DYLINKER is not the stub's")
	two := withCommand(arm, lcBuildVersion)
	le.PutUint32(two[32+int(le.Uint32(arm[20:]))+4:], 24)
	le.PutUint32(two[20:], le.Uint32(arm[20:])+24)
	_, err = buildVersion(two, "arm slice")
	wantErr(t, err, "2 build versions")
}

func TestSkeleton(t *testing.T) {
	dir := t.TempDir()
	sections := map[sectionKey]section{{"__TEXT", "__hao_slice"}: {data: []byte("0123456789abcdef0123456789abcdef")}}
	_, err := fillSkeleton(dir, sections, "k")
	wantErr(t, err, "no skeleton k")
	skel := make([]byte, 256)
	os.WriteFile(dir+"/k.skel", skel, 0o644)
	meta := func(v any) {
		b, _ := json.Marshal(map[string]any{"sections": v})
		os.WriteFile(dir+"/k.json", b, 0o644)
	}
	meta([]any{[]any{"__TEXT", "__hao_slice", 64, 32}})
	out, err := fillSkeleton(dir, sections, "k")
	if err != nil || string(out[64:96]) != "0123456789abcdef0123456789abcdef" || !bytes.Equal(out[:64], skel[:64]) {
		t.Fatal(err)
	}
	meta([]any{[]any{"__TEXT", "__hao_slice", 64, 32}, []any{"__TEXT", "__info_plist", 100, 4}})
	_, err = fillSkeleton(dir, sections, "k")
	wantErr(t, err, "its sections are not this program's")
	meta([]any{[]any{"__TEXT", "__hao_slice", 64, 31}})
	_, err = fillSkeleton(dir, sections, "k")
	wantErr(t, err, "section __TEXT,__hao_slice does not fit")
	meta([]any{[]any{"__TEXT", "__hao_slice", 250, 32}})
	_, err = fillSkeleton(dir, sections, "k")
	wantErr(t, err, "does not fit")
	skel[70] = 1 // a skeleton that already holds bytes there
	os.WriteFile(dir+"/k.skel", skel, 0o644)
	meta([]any{[]any{"__TEXT", "__hao_slice", 64, 32}})
	_, err = fillSkeleton(dir, sections, "k")
	wantErr(t, err, "does not fit")
}

// TestBoundData: a program whose signature binds an Info.plist that the bundle on disk does not have is refused.
func TestBoundData(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	arm := corpus(t, "macho/exec-arm64e")
	p := dir + "/X.app/Contents/MacOS/X"
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, arm, 0o755)
	b, err := boundData(p, arm, nil)
	if err != nil || len(b) != 2 || b[0].source != "" || b[1].source != "" {
		t.Fatal(b, err) // a linker-signed program binds nothing
	}
	info := []byte("<plist/>")
	// signed by macOS's codesign, the program has special slots to bind
	if err := codesig.AdHoc(context.Background(), p, "x", nil, nil, ""); err != nil {
		t.Skip(err)
	}
	signed, _ := os.ReadFile(p)
	bound, err := codesig.BindSpecialSlots(signed, map[uint32][]byte{1: info})
	if err != nil {
		t.Fatal(err)
	}
	if c, err := codesig.Check(bound); err != nil || c.Verdict != "valid" {
		t.Fatal(c.Verdict, c.Why, err)
	}
	_, err = boundData(p, bound, nil)
	wantErr(t, err, "signature binds a Info.plist (slot -1) that is not found")
	os.WriteFile(dir+"/X.app/Contents/Info.plist", []byte("another"), 0o644)
	_, err = boundData(p, bound, nil)
	wantErr(t, err, "Info.plist does not match")
	os.WriteFile(dir+"/X.app/Contents/Info.plist", info, 0o644)
	b, err = boundData(p, bound, nil)
	if err != nil || b[0].source != dir+"/X.app/Contents/Info.plist" || !bytes.Equal(b[0].data, info) {
		t.Error(b, err)
	}
}

func TestDyldAnalysis(t *testing.T) {
	_, _, _, err := analyse(corpus(t, "macho/exec-arm64e"))
	wantErr(t, err, "no __boot_spec_local symbol")
	_, _, err = fixDyld(context.Background(), "dyld", corpus(t, "macho/exec-arm64e"))
	wantErr(t, err, "dyld: no single x86_64 slice")
	_, _, err = fixDyld(context.Background(), "dyld", corpus(t, "macho/fat-x86_64-arm64e"))
	wantErr(t, err, "layout not recognised: no __boot_spec_local symbol")
}

func TestInventory(t *testing.T) {
	pay := t.TempDir()
	put := func(rel, text string) {
		os.MkdirAll(filepath.Dir(pay+"/"+rel), 0o755)
		os.WriteFile(pay+"/"+rel, []byte(text), 0o644)
	}
	put("a", "1")
	put("d/b", "2")
	put("payload-manifest.json", "{}")
	files := map[string]string{"a": work.SHA256([]byte("1")), "d/b": work.SHA256([]byte("2")), "root/usr/lib/hao/aot/x.aot": "0", "gone": "0"}
	bad, ok, later, err := inventory(context.Background(), nil, pay, files)
	if err != nil || ok != 2 || later != 1 || len(bad) != 1 || bad[0] != "gone: missing" {
		t.Fatal(bad, ok, later, err)
	}
	put("d/b", "changed")
	put("extra", "x")
	os.Symlink("a", pay+"/link")
	bad, _, _, _ = inventory(context.Background(), nil, pay, files)
	got := strings.Join(bad, "; ")
	for _, want := range []string{"d/b: sha256 differs", "extra: not in payload-manifest.json", "link: a symbolic link", "gone: missing"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q not in %q", want, got)
		}
	}
}

func TestPublish(t *testing.T) {
	top, _ := filepath.EvalSymlinks(t.TempDir())
	dir, err := realDir(top, "embed/stubs")
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	victim := top + "/victim"
	os.WriteFile(victim, []byte("keep"), 0o644)
	os.Symlink(victim, top+"/embed/stubs/a.stub")
	if err := publish([]byte("stub"), dir, "a.stub", 0o644); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Error("written through a link")
	}
	if st, err := os.Lstat(top + "/embed/stubs/a.stub"); err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0o644 {
		t.Error(st, err)
	}
	os.RemoveAll(top + "/embed")
	os.MkdirAll(top+"/elsewhere", 0o755)
	os.Symlink(top+"/elsewhere", top+"/embed")
	_, err = realDir(top, "embed/stubs")
	wantErr(t, err, "a symbolic link or not a directory")
	os.Remove(top + "/embed")
	os.MkdirAll(top+"/embed", 0o775)
	os.Chmod(top+"/embed", 0o775)
	_, err = realDir(top, "embed/stubs")
	wantErr(t, err, "others could replace what is written there")
}

func TestMakeRefusals(t *testing.T) {
	top := t.TempDir()
	_, err := Make(context.Background(), nil, Archive{Top: top, Root: top, X86: top})
	if os.Geteuid() == 0 {
		wantErr(t, err, "not made as root")
		return
	}
	wantErr(t, err, "list could not be read")
	os.MkdirAll(top+"/real", 0o755)
	os.Symlink(top+"/real", top+"/payload")
	_, err = Make(context.Background(), nil, Archive{Top: top, Root: top, X86: top})
	wantErr(t, err, "is a symbolic link")
	os.Remove(top + "/payload")
	os.MkdirAll(top+"/payload/embed", 0o755)
	os.WriteFile(top+"/payload/payload-manifest.json", []byte(`{"files":{}}`), 0o644)
	os.WriteFile(top+"/payload/embed/manifest.json", []byte(`{"files":[]}`), 0o644)
	_, err = Make(context.Background(), nil, Archive{Top: top, Root: top, X86: top})
	wantErr(t, err, "build/hao-stub not found")
	if _, err := os.Lstat(top + "/payload/embed/stubs"); err == nil {
		t.Error("a refusal left a folder behind")
	}
}
