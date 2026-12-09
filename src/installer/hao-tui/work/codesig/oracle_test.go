package codesig

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The cases and the text of testdata/oracle.py, made with this package. testdata/golden.txt holds what hao-runtime's
// Python says for the same cases (python3 -I testdata/oracle.py TOOLS testdata/corpus > testdata/golden.txt).

var testStub = append([]byte{0xcf, 0xfa, 0xed, 0xfe, 7, 0, 0, 1, 3, 0, 0, 0, 2, 0, 0, 0}, make([]byte, 48)...)

func h16(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:])[:16] }

func attempt(s string, err error) string {
	if err != nil {
		return "err:" + err.Error()
	}
	return s
}

func sigText(s *Signature) string {
	var sealed []string
	for _, k := range slices.Sorted(maps.Keys(s.Sealed)) {
		sealed = append(sealed, fmt.Sprintf("%d:%s", k, h16(s.Sealed[k])))
	}
	dlv := 0
	if s.DLV {
		dlv = 1
	}
	return fmt.Sprintf("%x flags=0x%x platform=%d team=%x dlv=%d ident=%x type=%d shift=%d limit=%d special=%d code=%d sealed=%s",
		s.CDHash, s.Flags, s.Platform, s.Team, dlv, s.Ident, s.HashType, s.PageShift, s.CodeLimit, s.NSpecial, s.NCodeSlots,
		strings.Join(sealed, ","))
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func entsText(e map[string]any) string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(e)) {
		kind := "other"
		switch v := e[k].(type) {
		case bool:
			kind = fmt.Sprint(v)
		case string:
			kind = "str"
		case int64, uint64:
			kind = "int"
		case []any:
			kind = "list"
		case map[string]any:
			kind = "dict"
		}
		out = append(out, k+"="+kind)
	}
	return strings.Join(out, ",")
}

func imageText(mo []byte) string {
	im, err := NewImage(func(o, n uint64) []byte { return sub(mo, o, o+n) }, 0, "x", nil)
	if err != nil {
		return "err"
	}
	imp := "err"
	if imports, err := im.Imports(); err == nil {
		var parts []string
		for _, i := range imports {
			s := sha256.Sum256([]byte(i.Name))
			parts = append(parts, fmt.Sprintf("%d,%x,%d", i.Ordinal, s[:4], b2i(i.Weak)))
		}
		imp = strings.Join(parts, ";")
	}
	var deps []string
	for _, d := range im.Deps {
		deps = append(deps, d.Kind+":"+d.Name)
	}
	return fmt.Sprintf("%x %d id=%s deps=%s rpaths=%s uuid=%s imports=%s", im.CPU, im.FileType, im.ID, strings.Join(deps, ";"),
		strings.Join(im.Rpaths, ";"), im.UUID, imp)
}

func thinText(mo []byte, out *[]string) {
	add := func(s string) { *out = append(*out, s) }
	off, size, ok, err := SignatureRange(mo)
	switch {
	case err != nil:
		add(" sigrange err:" + err.Error())
	case !ok:
		add(" sigrange none")
	default:
		add(fmt.Sprintf(" sigrange %d,%d", off, size))
	}
	c, cerr := Check(mo)
	switch {
	case cerr != nil:
		add(" check err:" + cerr.Error())
	case c.Verdict == "valid":
		add(" check valid " + sigText(c.Signature))
	default:
		add(" check " + c.Verdict + " " + c.Why)
	}
	if i := InfoOf(mo); i == nil {
		add(" info none")
	} else {
		add(fmt.Sprintf(" info %d 0x%x %d %s %d [%s] lv=%d env=%d", b2i(i.Signed), i.Flags, i.Platform, i.Team, b2i(i.DLV),
			entsText(i.Entitlements), b2i(LibraryValidated(i)), b2i(DyldEnvBlocked(i))))
	}
	cds, err := CodeDirectories(mo)
	var parts []string
	for _, d := range cds {
		parts = append(parts, fmt.Sprintf("%d:%d:%d:%d:%d", d.Off, d.HashType, d.HashSize, d.NSpecial, d.HashOff))
	}
	add(" cds " + attempt(strings.Join(parts, ";"), err))
	for _, slot := range []uint32{1, 3} {
		m, err := SpecialSlots(mo, slot)
		parts = nil
		for _, t := range slices.Sorted(maps.Keys(m)) {
			parts = append(parts, fmt.Sprintf("%d:%x", t, m[t]))
		}
		add(fmt.Sprintf(" slot%d ", slot) + attempt(strings.Join(parts, ";"), err))
	}
	bound, err := BindSpecialSlots(mo, map[uint32][]byte{1: []byte("info"), 3: nil})
	add(" bind " + attempt(h16(bound), err))
	cons, err := Constraints(mo)
	parts = nil
	for _, k := range slices.Sorted(maps.Keys(cons)) {
		parts = append(parts, fmt.Sprintf("%d:%s", k, h16(cons[k])))
	}
	add(" constraints " + attempt(strings.Join(parts, ";"), err))
	off, _, ok, err = SignatureRange(mo)
	switch {
	case err != nil:
		add(" unsealed err:" + err.Error())
	case !ok:
		add(" unsealed unsigned")
	default:
		what, err := UnsealedUse(mo, uint64(off))
		if what == "" {
			what = "None"
		}
		add(" unsealed " + attempt(what, err))
	}
	add(" image " + imageText(mo))
	off, size, ok, err = SignatureRange(mo)
	switch {
	case err != nil:
		add(" trim err")
	case !ok || uint64(off)+8 > uint64(len(mo)):
		add(" trim none")
	default:
		cds, err := CodeDirectories(mo)
		if err != nil {
			add(" trim err")
			break
		}
		if slices.ContainsFunc(cds, func(d Directory) bool { return be.Uint32(mo[d.Off+28:]) > 4096 }) {
			add(" trim skip")
			break
		}
		length := (uint64(be.Uint32(mo[off+4:])) + 15) &^ 15
		parts = nil
		for _, want := range []uint64{length, length + 16, uint64(size)} {
			if t := TrimSignature(mo, want); t == nil {
				parts = append(parts, "-")
			} else {
				parts = append(parts, h16(t))
			}
		}
		add(" trim " + strings.Join(parts, ","))
	}
}

func describe(data []byte) string {
	var out []string
	sl := Slices(data)
	if sl == nil {
		out = append(out, "slices none")
	} else {
		var parts []string
		for _, s := range sl {
			parts = append(parts, fmt.Sprintf("%x:%x:%d:%s", s.CPU, s.Sub, len(s.Data), h16(s.Data)))
		}
		out = append(out, "slices "+strings.Join(parts, ";"))
	}
	for i, drop := range []bool{false, true} {
		b, err := Combine(data, testStub, drop)
		out = append(out, fmt.Sprintf("combine%d ", i)+attempt(h16(b), err))
	}
	b, err := ReplaceSlice(data, CPUARM64, []byte("payload"))
	out = append(out, "replace "+attempt(h16(b), err))
	var parts []string
	for _, s := range HeaderSlices(data[:min(len(data), 4096)]) {
		parts = append(parts, fmt.Sprintf("%x:%x:%d", s.CPU, s.Sub, s.Off))
	}
	out = append(out, "header "+strings.Join(parts, ";"))
	for k, s := range append(sl[:len(sl):len(sl)], Slice{Data: data}) {
		out = append(out, fmt.Sprintf("thin %d", k))
		thinText(s.Data, &out)
	}
	if s, err := Parse(data); err != nil {
		out = append(out, "blob err:"+err.Error())
	} else {
		out = append(out, "blob valid "+sigText(s))
	}
	return strings.Join(out, "\n") + "\n"
}

func testArmSlice(data []byte) []byte {
	var best []byte
	rank := 0
	for _, s := range Slices(data) {
		if s.CPU != CPUARM64 {
			continue
		}
		r := 1
		if s.Sub&0xFFFFFF == 2 {
			r = 2
			if caps := s.Sub & 0xFF000000; caps == 0 || caps == 0x80000000 {
				r = 3
			}
		}
		if r > rank {
			best, rank = s.Data, r
		}
	}
	return best
}

func signatureCommand(mo []byte) (cmd int, off, size uint32, ok bool) {
	for c, err := range LoadCommands(mo, "Mach-O", 0) {
		if err != nil {
			return 0, 0, 0, false
		}
		if c.Cmd == LCCodeSignature && c.Size >= 16 {
			return c.Off, le.Uint32(mo[c.Off+8:]), le.Uint32(mo[c.Off+12:]), true
		}
	}
	return 0, 0, 0, false
}

func blobCases(blob []byte, yield func([]byte)) {
	for at := range min(len(blob), 400) {
		for _, v := range []byte{blob[at] ^ 0x01, blob[at] ^ 0x80, 0x00, 0xFF} {
			if v != blob[at] {
				m := bytes.Clone(blob)
				m[at] = v
				yield(m)
			}
		}
	}
	yield(blob[:len(blob)/2])
}

func machoCases(mo []byte, yield func([]byte)) {
	cmd, off32, size32, ok := signatureCommand(mo)
	if !ok {
		return
	}
	off, size := int(off32), int(size32)
	if off+min(size, 256) > len(mo) || off < 1 {
		return
	}
	for at := off; at < off+min(size, 256); at++ {
		for _, x := range []byte{0x01, 0x80} {
			m := bytes.Clone(mo)
			m[at] ^= x
			yield(m)
		}
	}
	for _, at := range []int{0x40, off / 2, off - 1} {
		m := bytes.Clone(mo)
		m[at] ^= 0x04
		yield(m)
	}
	yield(append(bytes.Clone(mo), 0))
	yield(mo[:len(mo)-1])
	for _, c := range [][2]int{{8, 16}, {8, -16}, {12, 16}, {12, -16}} {
		m := bytes.Clone(mo)
		le.PutUint32(m[cmd+c[0]:], le.Uint32(m[cmd+c[0]:])+uint32(c[1]))
		yield(m)
	}
	unsealedCases(mo, off, yield)
	ncmds, sizeofcmds := le.Uint32(mo[16:]), int(le.Uint32(mo[20:]))
	if 32+sizeofcmds+16 <= len(mo) {
		m := bytes.Clone(mo)
		copy(m[32+sizeofcmds:], mo[cmd:cmd+16])
		le.PutUint32(m[16:], ncmds+1)
		le.PutUint32(m[20:], uint32(sizeofcmds+16))
		yield(m)
	}
}

func unsealedCases(mo []byte, sig int, yield func([]byte)) {
	cmds, _ := Commands(mo, "Mach-O", 0)
	seg := map[string][2]int{}
	for _, c := range cmds {
		if c.Cmd == LCSegment64 && c.Size >= 72 {
			seg[string(rstrip(mo[c.Off+8:c.Off+24]))] = [2]int{c.Off, c.Size}
		}
	}
	for _, c := range cmds {
		m := bytes.Clone(mo)
		if c.Cmd == LCSegment64 && c.Size >= 72 && string(rstrip(mo[c.Off+8:c.Off+24])) == "__TEXT" {
			le.PutUint64(m[c.Off+48:], uint64(sig)+16-le.Uint64(mo[c.Off+40:]))
		} else if (c.Cmd == 0x26 || c.Cmd == 0x2) && c.Size >= 12 {
			le.PutUint32(m[c.Off+8:], uint32(sig))
		} else {
			continue
		}
		yield(m)
	}
	l, ok := seg["__LINKEDIT"]
	if !ok {
		return
	}
	at, lsize := l[0], l[1]
	if d, ok := seg["__DATA"]; ok {
		m := bytes.Clone(mo)
		copy(m[d[0]+40:d[0]+56], mo[at+40:at+56])
		yield(m)
	}
	m := bytes.Clone(mo)
	for _, f := range []int{56, 60} {
		le.PutUint32(m[at+f:], le.Uint32(mo[at+f:])|2)
	}
	yield(m)
	sizeofcmds := int(le.Uint32(mo[20:]))
	end := 32 + sizeofcmds
	for _, s := range []struct {
		name  string
		flags uint32
	}{{"__init_offsets", 0x16}, {"__objc_classlist", 0x1}} {
		if end+80 > sig {
			break
		}
		vm, fo := le.Uint64(mo[at+24:]), le.Uint64(mo[at+40:])
		sect := make([]byte, 80)
		copy(sect, s.name)
		copy(sect[16:], "__LINKEDIT")
		le.PutUint64(sect[32:], vm+uint64(sig)-fo)
		le.PutUint64(sect[40:], 8)
		le.PutUint32(sect[48:], uint32(sig))
		le.PutUint32(sect[64:], s.flags)
		m := slices.Concat(mo[:at+lsize], sect, mo[at+lsize:end], mo[end+80:])
		le.PutUint32(m[at+4:], uint32(lsize+80))
		le.PutUint32(m[at+64:], le.Uint32(mo[at+64:])+1)
		le.PutUint32(m[20:], uint32(sizeofcmds+80))
		yield(m)
	}
	m = bytes.Clone(mo)
	m[at+8+11] = 'X'
	yield(m)
}

func testCases(kind string, data []byte, yield func([]byte)) {
	yield(data)
	for i := 1; i < 16; i++ {
		yield(data[:len(data)*i/16])
	}
	for at := range min(len(data), 512) {
		for _, v := range []byte{data[at] ^ 0x01, 0xFF} {
			if v != data[at] {
				m := bytes.Clone(data)
				m[at] = v
				yield(m)
			}
		}
	}
	if kind == "codesig" {
		blobCases(data, yield)
	} else if mo := testArmSlice(data); mo != nil {
		machoCases(bytes.Clone(mo), yield)
	}
}

// TestPythonOracle holds every reader of this package to the Python's answer, case by case: the corpus of hao-runtime's
// fuzzers and tests/tools/test_codesig.py's changes of each file (first bytes, cut files, every byte of the start of
// a signature, hashed pages, the signature's range, ranges reaching into the signature, a second signature).
func TestPythonOracle(t *testing.T) {
	golden, err := os.ReadFile("testdata/golden.txt")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(golden)), "\n") {
		name, rest, _ := strings.Cut(line, " ")
		want[name] = rest
	}
	dump := os.Getenv("HAO_CODESIG_DUMP")
	seen := 0
	for _, kind := range []string{"codesig", "fat", "macho"} {
		entries, err := os.ReadDir(filepath.Join("testdata/corpus", kind))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			data, err := os.ReadFile(filepath.Join("testdata/corpus", kind, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			var text bytes.Buffer
			n := 0
			testCases(kind, data, func(c []byte) {
				fmt.Fprintf(&text, "case %d %d\n%s", n, len(c), describe(c))
				n++
			})
			if dump != "" {
				os.MkdirAll(dump, 0o755)
				os.WriteFile(filepath.Join(dump, kind+"-"+e.Name()), text.Bytes(), 0o644)
			}
			sum := sha256.Sum256(text.Bytes())
			got := fmt.Sprintf("%d %x", n, sum)
			if got != want[kind+"/"+e.Name()] {
				t.Errorf("%s/%s: %s here, %s from the Python", kind, e.Name(), got, want[kind+"/"+e.Name()])
			}
			seen++
		}
	}
	if seen != len(want) || seen == 0 {
		t.Errorf("%d corpus files, %d golden lines", seen, len(want))
	}
}
