package codesig

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestPlistAsPython: testdata/plist.jsonl holds, for each property list, what Python's plistlib writes after reading
// it (null: it refuses).
func TestPlistAsPython(t *testing.T) {
	f, err := os.Open("testdata/plist.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	n := 0
	for sc.Scan() {
		var c [2]*string
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		n++
		v, err := ReadPlist([]byte(*c[0]))
		if c[1] == nil {
			if err == nil {
				t.Errorf("case %d: read, but the Python refuses it", n)
			}
			continue
		}
		if err != nil {
			t.Errorf("case %d: %v", n, err)
			continue
		}
		out, err := WritePlist(v)
		if err != nil || string(out) != *c[1] {
			t.Errorf("case %d: %v\n%s\nwant\n%s", n, err, out, *c[1])
		}
	}
	if n < 10 {
		t.Fatal("too few cases")
	}
}

func corpus(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata/corpus", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// inflate gives MO with EXTRA more bytes reserved after its signature, as codesign of another macOS leaves it
// (tests/tools/onmac_pin_check.py).
func inflate(t *testing.T, mo []byte, extra uint32) []byte {
	t.Helper()
	d := bytes.Clone(mo)
	cmds, err := Commands(d, "Mach-O", 0)
	if err != nil {
		t.Fatal(err)
	}
	var size uint32
	for _, c := range cmds {
		if c.Cmd == LCCodeSignature {
			size = le.Uint32(d[c.Off+12:]) + extra
			le.PutUint32(d[c.Off+12:], size)
		} else if c.Cmd == LCSegment64 && string(CString(d[c.Off+8:c.Off+24])) == "__LINKEDIT" {
			fs := le.Uint64(d[c.Off+48:]) + uint64(extra)
			le.PutUint64(d[c.Off+48:], fs)
			le.PutUint64(d[c.Off+32:], (fs+0x3fff)&^0x3fff)
		}
	}
	out := TrimSignature(append(d, make([]byte, extra)...), uint64(size))
	if out == nil {
		t.Fatal("the inflated file is not signed as expected")
	}
	return out
}

func sum(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// TestPin is tests/tools/onmac_pin_check.py: a file signed with a larger reservation comes back byte for byte as
// the pinned file, thin or as the x86_64 slice of a fat file; a file no trim can make is left as it is.
func TestPin(t *testing.T) {
	// a signed thin x86_64 file: the corpus's arm64e program with the other CPU in its header and its page hashes
	// made again (x86_64 programs of the corpus are not signed)
	orig := bytes.Clone(corpus(t, "macho/exec-arm64e"))
	le.PutUint32(orig[4:], CPUX8664)
	le.PutUint32(orig[8:], 3)
	_, size, _, _ := SignatureRange(orig)
	if orig = TrimSignature(orig, uint64(size)); orig == nil {
		t.Fatal("the test file is not signed as expected")
	}
	orig = inflate(t, orig, 8) // 256 bytes for the 248 of its blobs: a reservation on a 16-byte line, as codesign leaves
	if c, err := Check(orig); err != nil || c.Verdict != "valid" {
		t.Fatal(c.Verdict, c.Why, err)
	}
	big := inflate(t, orig, 18000)
	if bytes.Equal(big, orig) {
		t.Fatal("not inflated")
	}
	if got, changed := Pin(big, sum(orig)); !changed || !bytes.Equal(got, orig) {
		t.Error("a thin file with a larger reservation is not trimmed to the pinned one")
	}
	if got, changed := Pin(big, strings.Repeat("0", 64)); changed || &got[0] != &big[0] {
		t.Error("a file no trim can make was changed")
	}
	if got, changed := Pin(orig, sum(orig)); changed || &got[0] != &orig[0] {
		t.Error("the pinned file itself was changed")
	}
	arm := corpus(t, "macho/exec-arm64e")
	bigFat, err := Combine(arm, big, false)
	if err != nil {
		t.Fatal(err)
	}
	want, err := Combine(arm, orig, false)
	if err != nil {
		t.Fatal(err)
	}
	if got, changed := Pin(bigFat, sum(want)); !changed || !bytes.Equal(got, want) {
		t.Error("a fat file whose x86_64 slice has a larger reservation is not trimmed to the pinned one")
	}
}

// TestRefusals names each refusal of the readers once (the oracle test holds all of them to the Python's words).
func TestRefusals(t *testing.T) {
	thin := corpus(t, "macho/exec-arm64e")
	short := func(f func([]byte) error, data []byte, want string) {
		t.Helper()
		if err := f(data); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %q", err, want)
		}
	}
	walk := func(b []byte) error { _, err := Commands(b, "Mach-O", 0); return err }
	short(walk, thin[:20], "truncated header")
	huge := bytes.Clone(thin)
	le.PutUint32(huge[20:], 1<<30)
	short(walk, huge, "load commands overrun the file")
	zero := bytes.Clone(thin)
	le.PutUint32(zero[36:], 0)
	short(walk, zero, "bad cmdsize 0")
	many := bytes.Clone(thin)
	le.PutUint32(many[16:], le.Uint32(many[16:])+1)
	short(walk, many, "load command past sizeofcmds")

	stub := testStub
	comb := func(base []byte, drop bool) func([]byte) error {
		return func(extra []byte) error { _, err := Combine(base, extra, drop); return err }
	}
	short(comb(thin, false), thin, "expected an arm64 Mach-O and a thin x86_64 Mach-O")
	short(comb(thin, true), stub, "base has no x86_64 slice to replace")
	short(comb(stub, false), stub, "base has no arm64 slice")
	fat := corpus(t, "macho/fat-x86_64-arm64e")
	short(comb(fat, false), stub, "base already has an x86_64 slice")
	if _, err := ReplaceSlice(thin, CPUX8664, stub); err == nil {
		t.Error("replaced a slice the file does not have")
	}

	c, err := Check(thin)
	if err != nil || c.Verdict != "valid" {
		t.Fatal(c.Verdict, c.Why, err)
	}
	page := bytes.Clone(thin)
	page[0x40] ^= 4
	if c, _ := Check(page); c.Verdict != "invalid" || !strings.Contains(c.Why, "page 0") {
		t.Error("a changed page is", c.Verdict, c.Why)
	}
	if c, _ := Check(append(bytes.Clone(thin), 0)); c.Verdict != "invalid" {
		t.Error("a byte after the signature is", c.Verdict)
	}
	two := bytes.Clone(thin)
	cmd, _, _, _ := signatureCommand(thin)
	sizeofcmds := int(le.Uint32(thin[20:]))
	copy(two[32+sizeofcmds:], thin[cmd:cmd+16])
	le.PutUint32(two[16:], le.Uint32(thin[16:])+1)
	le.PutUint32(two[20:], uint32(sizeofcmds+16))
	if _, err := Check(two); err == nil || !strings.Contains(err.Error(), "more than one LC_CODE_SIGNATURE") {
		t.Error("two signatures:", err)
	}
	if _, err := BindSpecialSlots(stub, map[uint32][]byte{1: nil}); err == nil {
		t.Error("bound a slot of an unsigned file")
	}
	if _, err := Constraint([]byte("not a constraint blob")); err == nil {
		t.Error("read a constraint from other bytes")
	}
}

// TestSharedFolder: a folder with an access list that lets everyone add files is not private; one that only denies
// is. The list is made by macOS's chmod.
func TestSharedFolder(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	uid := uint32(os.Geteuid())
	check := func(want string) {
		t.Helper()
		why, err := DirUnshared(f, uid)
		if err != nil || why != want {
			t.Errorf("got %q %v, want %q", why, err, want)
		}
		if ACLGrantsWrite(dir) != (want == "an ACL grants write") {
			t.Errorf("by path: not %q", want)
		}
	}
	check("")
	acl := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("/bin/chmod", append(args, dir)...).CombinedOutput(); err != nil {
			t.Skipf("chmod: %v: %s", err, out)
		}
	}
	acl("+a", "everyone deny delete")
	check("")
	acl("+a", "everyone allow list,search")
	check("")
	for _, right := range []string{"add_file", "add_subdirectory", "delete_child", "delete", "writeattr", "writeextattr", "writesecurity", "chown"} {
		acl("+a", "everyone allow "+right)
		check("an ACL grants write")
		acl("-a", "everyone allow "+right)
		check("")
	}
	acl("-N")
	os.Chmod(dir, 0o775)
	if why, _ := DirUnshared(f, uid); !strings.HasPrefix(why, "writable by group or others") {
		t.Error("a group-writable folder:", why)
	}
	os.Chmod(dir, 0o755)
	if why, _ := DirUnshared(f, uid+1); !strings.HasPrefix(why, "owned by uid") {
		t.Error("another owner's folder:", why)
	}
}

// TestPrivate: a file replaced between the write and codesign's read is seen.
func TestPrivate(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	p, err := NewPrivate("hao-test.")
	if err != nil {
		t.Skip(err) // a test folder under a shared one
	}
	defer p.Remove()
	file := filepath.Join(p.Name, "stub")
	os.WriteFile(file, []byte("a"), 0o600)
	if err := p.Created(file); err != nil {
		t.Fatal(err)
	}
	if err := p.Check(file); err != nil {
		t.Fatal(err)
	}
	os.Remove(file)
	os.WriteFile(file, []byte("b"), 0o600)
	os.WriteFile(file+"2", []byte("b"), 0o600)
	os.Rename(file+"2", file)
	if err := p.Check(file); err == nil {
		t.Error("a replaced file was not seen")
	}
	os.Chmod(p.Name, 0o755)
	if err := p.Check(); err == nil {
		t.Error("an opened-up folder was not seen")
	}
}

func FuzzReaders(f *testing.F) {
	for _, kind := range []string{"codesig", "fat", "macho"} {
		entries, _ := os.ReadDir(filepath.Join("testdata/corpus", kind))
		for _, e := range entries {
			b, _ := os.ReadFile(filepath.Join("testdata/corpus", kind, e.Name()))
			f.Add(b)
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<20 {
			return
		}
		describe(data) // every reader: none may panic
		Pin(data, "")
		Constraint(data)
		AddDylib(data, LCLoadDylib, "/usr/lib/a.dylib", 0, 0, 16)
		Reserve(data)
	})
}

func FuzzPlist(f *testing.F) {
	f.Add([]byte(`<plist><dict><key>a</key><array><true/><integer>1</integer></array></dict></plist>`))
	f.Fuzz(func(t *testing.T, data []byte) {
		v, err := ReadPlist(data)
		if err == nil {
			WritePlist(v)
		}
	})
}
