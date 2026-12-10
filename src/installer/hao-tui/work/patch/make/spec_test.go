package make

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
)

// dylib is a thin x86_64 MH_DYLIB like edit-engine's fixture: one __TEXT segment with __text, an id, a symbol table and
// zero padding after the load commands.
func dylib(symbols map[string]int, order []string, code map[int][]byte) []byte {
	const size, textAt, textSize = 0x3000, 0x1000, 0x1000
	var cmds bytes.Buffer
	w := func(v ...any) {
		for _, x := range v {
			binary.Write(&cmds, binary.LittleEndian, x)
		}
	}
	name16 := func(s string) [16]byte { var b [16]byte; copy(b[:], s); return b }
	w(uint32(0x19), uint32(72+80), name16("__TEXT"), uint64(0), uint64(size), uint64(0), uint64(size), uint32(5), uint32(5), uint32(1), uint32(0))
	w(name16("__text"), name16("__TEXT"), uint64(textAt), uint64(textSize), uint32(textAt), uint32(4), uint32(0), uint32(0), uint32(0x80000400), uint32(0), uint32(0), uint32(0))
	id := append([]byte("/usr/lib/libfixture.dylib"), 0)
	idSize := (24 + len(id) + 7) &^ 7
	w(uint32(0xd), uint32(idSize), uint32(24), uint32(2), uint32(0x10000), uint32(0x10000))
	cmds.Write(id)
	cmds.Write(make([]byte, idSize-24-len(id)))
	strtab := []byte{0}
	for _, n := range order {
		strtab = append(append(strtab, n...), 0)
	}
	symoff := textAt + textSize
	stroff := symoff + 16*len(order)
	w(uint32(0x2), uint32(24), uint32(symoff), uint32(len(order)), uint32(stroff), uint32(len(strtab)))
	out := make([]byte, size)
	for i, v := range []uint32{0xfeedfacf, cpuX8664, 3, 6, 3, uint32(cmds.Len()), 0x100085, 0} {
		le.PutUint32(out[4*i:], v)
	}
	copy(out[32:], cmds.Bytes())
	strx := 1
	for i, n := range order {
		row := out[symoff+16*i:]
		le.PutUint32(row, uint32(strx))
		row[4], row[5] = 0x0f, 1
		le.PutUint64(row[8:], uint64(symbols[n]))
		strx += len(n) + 1
	}
	copy(out[stroff:], strtab)
	for off, b := range code {
		copy(out[off:], b)
	}
	return out
}

// universal holds an arm64 slice first and X86 second, each page-aligned.
func universal(x86 []byte) ([]byte, int) {
	arm := append([]byte{0xcf, 0xfa, 0xed, 0xfe}, make([]byte, 0x1ffc)...)
	le.PutUint32(arm[4:], cpuARM64)
	armAt, x86At := 0x1000, 0x3000
	out := make([]byte, x86At+len(x86))
	for i, v := range []uint32{fatMagic, 2, cpuARM64, 0, uint32(armAt), uint32(len(arm)), 12, cpuX8664, 3, uint32(x86At), uint32(len(x86)), 12} {
		be.PutUint32(out[4*i:], v)
	}
	copy(out[armAt:], arm)
	copy(out[x86At:], x86)
	return out, x86At
}

func spec(t *testing.T, edits string, more string) *Spec {
	t.Helper()
	s, err := ReadSpec([]byte(`{"format":1,"path":"usr/lib/libfixture.dylib","arch":"x86_64","origin":{"kind":"hao"},"edits":[` + edits + `],"sign":null` + more + `}`))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

var code = map[int][]byte{0x1100: {0xb0, 0x01, 0x5d, 0xc3}, 0x1200: {0xb0, 0x01, 0x5d, 0xc3}}

func fixture() []byte {
	return dylib(map[string]int{"_one": 0x1100, "_two": 0x1200}, []string{"_one", "_two"}, code)
}

func TestLiteralAnchors(t *testing.T) {
	in := fixture()
	cases := []struct {
		name, edit string
		want       map[int]byte
		fail       string
	}{
		{"symbol", `{"id":"a","kind":"literal","base":"_one","limit":16,"find":"B0 01 5D","replace":"B0 00 5D","reason":"r"}`, map[int]byte{0x1101: 0}, ""},
		{"section, two matches", `{"id":"a","kind":"literal","section":"__TEXT,__text","count":2,"find":"B0 01 5D","replace":"B0 00 5D","reason":"r"}`, map[int]byte{0x1101: 0, 0x1201: 0}, ""},
		{"offset", `{"id":"a","kind":"literal","at":"0x1200","find":"B0 01","replace":"B0 07","reason":"r"}`, map[int]byte{0x1201: 7}, ""},
		{"masks", `{"id":"a","kind":"literal","at":4608,"find":"B0 FF","mask":"FF 00","replace":"00 F0","replace_mask":"00 F0","reason":"r"}`, map[int]byte{0x1201: 0xf1}, ""},
		{"wrong count", `{"id":"a","kind":"literal","section":"__TEXT,__text","find":"B0 01 5D","replace":"B0 00 5D","reason":"r"}`, nil, "found 2 of 1"},
		{"limit", `{"id":"a","kind":"literal","base":"_one","limit":3,"find":"01 5D C3","replace":"00 5D C3","reason":"r"}`, nil, "found 0 of 1"},
		{"unknown symbol", `{"id":"a","kind":"literal","base":"_none","limit":16,"find":"B0 01","replace":"B0 00","reason":"r"}`, nil, "symbol _none is not defined"},
		{"already applied", `{"id":"a","kind":"literal","at":"0x1100","find":"B0 00","replace":"B0 01","reason":"r"}`, nil, "edited before"},
		{"overlap", `{"id":"a","kind":"literal","at":"0x1100","find":"B0 01","replace":"B0 00","reason":"r"},{"id":"b","kind":"literal","at":"0x1101","find":"00 5D","replace":"00 5E","reason":"r"}`, nil, "touches the same bytes as a"},
		{"no longer a Mach-O", `{"id":"a","kind":"literal","at":16,"find":"03 00 00 00","replace":"FF FF 00 00","reason":"r"}`, nil, "not a valid x86_64 Mach-O"},
	}
	for _, c := range cases {
		out, places, err := spec(t, c.edit, "").Resolve(in)
		if c.fail != "" {
			if err == nil || !strings.Contains(err.Error(), c.fail) {
				t.Errorf("%s: error %v, want one with %q", c.name, err, c.fail)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		want := bytes.Clone(in)
		for at, b := range c.want {
			want[at] = b
		}
		if !bytes.Equal(out, want) || len(places) == 0 {
			t.Errorf("%s: wrong bytes", c.name)
		}
	}
	if !bytes.Equal(in, fixture()) {
		t.Error("the input was changed")
	}
}

func TestSpecRules(t *testing.T) {
	good := `{"id":"a","kind":"literal","at":1,"find":"00","replace":"01","reason":"r"}`
	for name, raw := range map[string]string{
		"unknown key":       `{"format":1,"path":"a","origin":{"kind":"hao"},"edits":[` + good + `],"sign":null,"extra":1}`,
		"absolute path":     `{"format":1,"path":"/a","origin":{"kind":"hao"},"edits":[` + good + `],"sign":null}`,
		"dotdot":            `{"format":1,"path":"a/../b","origin":{"kind":"hao"},"edits":[` + good + `],"sign":null}`,
		"origin":            `{"format":1,"path":"a","origin":{"kind":"them"},"edits":[` + good + `],"sign":null}`,
		"no edits":          `{"format":1,"path":"a","origin":{"kind":"hao"},"edits":[],"sign":null}`,
		"duplicate id":      `{"format":1,"path":"a","origin":{"kind":"hao"},"edits":[` + good + `,` + good + `],"sign":null}`,
		"no reason":         `{"format":1,"path":"a","origin":{"kind":"hao"},"edits":[{"id":"a","kind":"literal","at":1,"find":"00","replace":"01"}],"sign":null}`,
		"two anchors":       `{"format":1,"path":"a","origin":{"kind":"hao"},"edits":[{"id":"a","kind":"literal","at":1,"section":"A,b","find":"00","replace":"01","reason":"r"}],"sign":null}`,
		"lengths":           `{"format":1,"path":"a","origin":{"kind":"hao"},"edits":[{"id":"a","kind":"literal","at":1,"find":"00","replace":"01 02","reason":"r"}],"sign":null}`,
		"sign both":         `{"format":1,"path":"a","origin":{"kind":"hao"},"edits":[` + good + `],"sign":{"mode":"adhoc","identifier":"x","preserve":["identifier"]}}`,
		"slice no arch":     `{"format":1,"path":"a","origin":{"kind":"hao"},"edits":[` + good + `],"sign":{"mode":"adhoc","slice":"x86_64"}}`,
		"mixed":             `{"format":1,"path":"a","origin":{"kind":"hao"},"edits":[` + good + `,{"id":"b","kind":"op","op":"plist.set","args":{"key":["a"],"value":1},"reason":"r"}],"sign":null}`,
		"boot-args bare":    `{"format":1,"path":"a","origin":{"kind":"hao"},"edits":[{"id":"b","kind":"op","op":"plist.set","args":{"key":["NVRAM","boot-args"],"value":"-v keepsyms=1"},"reason":"r"}],"sign":null}`,
		"boot-args one":     `{"format":1,"path":"a","origin":{"kind":"hao"},"edits":[{"id":"b","kind":"op","op":"plist.set","args":{"key":["NVRAM","boot-args"],"value":"-v keepsyms=1"},"arg_reasons":{"-v":"text"},"reason":"r"}],"sign":null}`,
		"boot-args more":    `{"format":1,"path":"a","origin":{"kind":"hao"},"edits":[{"id":"b","kind":"op","op":"plist.set","args":{"key":["NVRAM","boot-args"],"value":"-v"},"arg_reasons":{"-v":"text","-x":"safe"},"reason":"r"}],"sign":null}`,
		"reasons elsewhere": `{"format":1,"path":"a","origin":{"kind":"hao"},"edits":[{"id":"b","kind":"op","op":"plist.set","args":{"key":["a"],"value":"-v"},"arg_reasons":{"-v":"text"},"reason":"r"}],"sign":null}`,
		"unknown op":        `{"format":1,"path":"a","origin":{"kind":"hao"},"edits":[{"id":"b","kind":"op","op":"shell.run","args":{},"reason":"r"}],"sign":null}`,
		"format 2 holds":    `{"format":2,"kind":"bytes","path":"a","origin":{"kind":"hao"},"edits":[` + good + `],"sign":null}`,
		"derived no why":    `{"format":2,"kind":"bytes","holds":"derived","path":"a","origin":{"kind":"hao"},"edits":[` + good + `],"sign":null}`,
	} {
		if _, err := ReadSpec([]byte(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestMatcher(t *testing.T) {
	in := fixture()
	edit := fmt.Sprintf(`{"id":"m","kind":"matcher","fn":"x/y.py:plan","resolved":{"%s":[{"at":"0x1100","before":"B0 01","after":"B0 02"},{"at":4608,"before":"B0","after":"B1"}]},"reason":"r"}`, work.SHA256(in))
	out, places, err := spec(t, edit, "").Resolve(in)
	if err != nil || len(places) != 2 || out[0x1101] != 2 || out[0x1200] != 0xb1 {
		t.Fatalf("resolved sites: %v", err)
	}
	other := bytes.Clone(in)
	other[0x2800] = 1
	if _, _, err := spec(t, edit, "").Resolve(other); err == nil || !strings.Contains(err.Error(), "no resolved sites") {
		t.Errorf("another input: %v", err)
	}
	wrong := strings.Replace(edit, `"before":"B0 01"`, `"before":"B0 09"`, 1)
	if _, _, err := spec(t, wrong, "").Resolve(in); err == nil || !strings.Contains(err.Error(), "expected") {
		t.Errorf("wrong bytes: %v", err)
	}
}

func TestAddDylib(t *testing.T) {
	in := fixture()
	edit := `{"id":"d","kind":"op","op":"macho.add-dylib","args":{"path":"/usr/lib/hao/libfix.dylib","weak":true},"reason":"r"}`
	out, places, err := spec(t, edit, "").Resolve(in)
	if err != nil {
		t.Fatal(err)
	}
	m, _ := ParseImage(out)
	names, _ := m.dylibNames(false)
	if len(names) != 1 || names[0] != (dylibName{lcLoadWeak, "/usr/lib/hao/libfix.dylib"}) || len(places) != 2 {
		t.Fatalf("got %v", names)
	}
	if le.Uint32(out[places[1].At+12:]) != 2 {
		t.Error("the default timestamp is 2, as ld64 writes")
	}
	for name, s := range map[string]*Spec{
		"twice":    spec(t, edit+","+strings.Replace(edit, `"d"`, `"e"`, 1), ""),
		"relative": spec(t, strings.Replace(edit, "/usr", "usr", 1), ""),
		"own id":   spec(t, strings.Replace(edit, "/usr/lib/hao/libfix.dylib", "/usr/lib/libfixture.dylib", 1), ""),
	} {
		if _, _, err := s.Resolve(in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	dirty := bytes.Clone(in)
	dirty[places[1].At+8] = 0x41
	if _, _, err := spec(t, edit, "").Resolve(dirty); err == nil || !strings.Contains(err.Error(), "padding is not zero") {
		t.Errorf("dirty padding: %v", err)
	}
	fat, at := universal(in)
	out2, _, err := spec(t, edit, "").Resolve(fat)
	if err != nil || !bytes.Equal(out2[:at], fat[:at]) || !bytes.Equal(out2[at:], out) {
		t.Errorf("universal: only the x86_64 slice changes (%v)", err)
	}
}

// applied makes the pack of one patch and applies it with the real reader.
func applied(t *testing.T, p Patch) ([]byte, patch.Entry) {
	t.Helper()
	b, _ := NewBuilder(patch.ScopeLocal)
	e, err := b.Add(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	var pack bytes.Buffer
	sum, err := b.Write(&pack)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := patch.Open(bytes.NewReader(pack.Bytes()), int64(pack.Len()), sum)
	if err != nil {
		t.Fatal(err)
	}
	found, err := opened.Find(e.Recipe, e.Path, e.Input)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := found.Apply(context.Background(), fileSource(p.Sources), &out); err != nil {
		t.Fatal(err)
	}
	return out.Bytes(), e
}

func TestFromSpecMakesABytesPatch(t *testing.T) {
	in := fixture()
	s := spec(t, `{"id":"flag","kind":"literal","base":"_one","limit":16,"find":"B0 01 5D","replace":"B0 00 5D","reason":"the flag is off"},
		{"id":"lib","kind":"op","op":"macho.add-dylib","args":{"path":"/usr/lib/hao/libfix.dylib"},"reason":"the fix is loaded"}`, "")
	res, err := FromSpec(context.Background(), "test-recipe", s, in, nil, Attributes{Mode: "0755", Owner: "root:wheel"})
	if err != nil {
		t.Fatal(err)
	}
	out, e := applied(t, res.Patch)
	if !bytes.Equal(out, res.Output) || e.Kind != patch.KindBytes || e.Inserted != 3+8+56 || e.Copied != int64(len(in))-e.Inserted {
		t.Fatalf("kind %s, %d inserted, %d copied", e.Kind, e.Inserted, e.Copied)
	}
	if e.Groups[0].ID != "flag" || e.Groups[0].Inserted != 3 || e.Groups[1].Inserted != 64 {
		t.Errorf("reasons: %+v", e.Groups)
	}
}

func TestUndeclaredChangeIsRefused(t *testing.T) {
	in := fixture()
	out := bytes.Clone(in)
	out[0x2000] ^= 1
	if _, err := inPlace(in, out, nil, map[string]int{}, false); err == nil {
		t.Error("a byte no edit accounts for was accepted")
	}
}

// signable is a real program of this Mac, as edit-engine's tests use: codesign refuses the synthetic fixture.
func signable(t *testing.T) []byte {
	t.Helper()
	if _, err := exec.LookPath("codesign"); err != nil {
		t.Skip("codesign is not on this machine")
	}
	b, err := os.ReadFile("/usr/bin/true")
	if err != nil {
		t.Skip("/usr/bin/true is not on this machine")
	}
	return b
}

func verify(t *testing.T, what string, b []byte) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "signed")
	if err := os.WriteFile(path, b, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("codesign", "--verify", "--strict", path).CombinedOutput(); err != nil {
		t.Errorf("%s: codesign --verify --strict: %s", what, out)
	}
}

func TestSignAsPythonDoes(t *testing.T) {
	in := signable(t)
	ctx := context.Background()
	sizes := map[string][]int{}
	for _, layout := range []string{"host", "builder"} {
		sign := &Sign{Mode: "adhoc", Identifier: "dev.hao.fixture", Layout: layout}
		a, err := SignFile(ctx, in, sign, in, nil)
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := SignFile(ctx, in, sign, in, nil); !bytes.Equal(a, b) {
			t.Fatalf("%s: signing twice gave different bytes", layout)
		}
		ps, _, _ := parts(a)
		for _, p := range ps {
			sig, ok, err := signatureOf(a, p)
			if err != nil || !ok {
				t.Fatalf("%s: no signature (%v)", layout, err)
			}
			sizes[layout] = append(sizes[layout], sig.size)
			if !bytes.Contains(a[sig.offset:sig.offset+sig.blobs], []byte("dev.hao.fixture\x00")) {
				t.Errorf("%s: the identifier is not in the signature", layout)
			}
			if layout == "builder" { // what codesign reserved holds the bytes the file had there before
				for i := sig.offset + sig.blobs; i < sig.offset+sig.size; i++ {
					if want := byte(0); i < len(in) && a[i] != in[i] || i >= len(in) && a[i] != want {
						t.Fatalf("builder layout: byte %#x of the reserve is not the old one", i)
					}
				}
			}
		}
		verify(t, layout, a)
		// Preserving the identifier reads it from the file before the edits.
		again, err := SignFile(ctx, in, &Sign{Mode: "adhoc", Preserve: []string{"identifier"}, Layout: layout}, a, nil)
		if err != nil || !bytes.Equal(again, a) {
			t.Errorf("%s: preserve identifier (%v)", layout, err)
		}
	}
	for i := range sizes["host"] {
		if d := sizes["builder"][i] - sizes["host"][i]; d > builderReserve || d < builderReserve-16 { // rounded to 16
			t.Errorf("slice %d: the builder layout reserves %d bytes more, not %d", i, sizes["builder"][i]-sizes["host"][i], builderReserve)
		}
	}
	// One slice of a universal file: every other slice keeps its bytes.
	before, _, _ := parts(in)
	if len(before) > 1 {
		signed, err := SignFile(ctx, in, &Sign{Mode: "adhoc", Identifier: "dev.hao.fixture", Slice: "x86_64"}, in, nil)
		if err != nil {
			t.Fatal(err)
		}
		after, _, _ := parts(signed)
		for i, p := range after {
			same := bytes.Equal(signed[p.start:p.start+p.length], in[before[i].start:before[i].start+before[i].length])
			if same == (sliceName(p.cpu, p.sub) == "x86_64") {
				t.Errorf("slice %s: changed is %v", sliceName(p.cpu, p.sub), !same)
			}
		}
		verify(t, "one slice", signed)
	}
	// Another program's entitlements.
	ents := filepath.Join(t.TempDir(), "ents.plist")
	os.WriteFile(ents, []byte(`<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>com.example.flag</key><true/></dict></plist>`), 0o644)
	src := filepath.Join(t.TempDir(), "source")
	os.WriteFile(src, in, 0o755)
	if out, err := exec.Command("codesign", "-f", "-s", "-", "-i", "local.src", "--entitlements", ents, src).CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	source, _ := os.ReadFile(src)
	from := &Sign{Mode: "adhoc", Identifier: "local.t", EntitlementsFrom: map[string]string{"kind": "tahoe", "path": "x"}}
	got, err := SignFile(ctx, in, from, in, source)
	if err != nil || !bytes.Contains(got, []byte("com.example.flag")) || !bytes.Contains(got, []byte("local.t\x00")) {
		t.Errorf("entitlements of another file: %v", err)
	}
	if _, err := SignFile(ctx, in, from, in, in); err == nil && !bytes.Contains(in, []byte("<key>")) {
		t.Error("a source without entitlements was accepted")
	}
	if _, err := SignFile(ctx, in, from, in, nil); err == nil {
		t.Error("signing with another file's entitlements and no file was accepted")
	}
}

func TestSignedSpecAccountsForEveryByte(t *testing.T) {
	in := signable(t)
	if _, err := ParseImage(in); err != nil {
		t.Skip("/usr/bin/true has no x86_64 slice here")
	}
	s := spec(t, `{"id":"lib","kind":"op","op":"macho.add-dylib","args":{"path":"/usr/lib/hao/a.dylib"},"reason":"the fix is loaded"}`, "")
	for _, sign := range []*Sign{{Mode: "adhoc", Identifier: "dev.hao.true"}, {Mode: "adhoc", Preserve: []string{"identifier"}, Slice: "x86_64", Layout: "host"}} {
		s.Sign = sign
		res, err := FromSpec(context.Background(), "test-recipe", s, in, nil, Attributes{Mode: "0755", Owner: "root:wheel"})
		if err != nil {
			t.Fatal(err)
		}
		out, e := applied(t, res.Patch)
		last := e.Groups[len(e.Groups)-1]
		if !bytes.Equal(out, res.Output) || last.ID != SignatureReason || last.Inserted == 0 || e.Holds != patch.Ours {
			t.Fatalf("kind %s groups %+v", e.Kind, e.Groups)
		}
		if e.Inserted > int64(len(out))/2 {
			t.Errorf("%d of %d bytes inserted: the signature should not cost the file", e.Inserted, len(out))
		}
		verify(t, "signed spec", out)
	}
}

func makeSyntheticDylib(idPath string, deps []string, infoPlist string) []byte {
	var cmds bytes.Buffer
	writeDylib := func(cmd uint32, p string) {
		sz := (24 + len(p) + 1 + 7) &^ 7
		buf := make([]byte, sz)
		le.PutUint32(buf[0:], cmd)
		le.PutUint32(buf[4:], uint32(sz))
		le.PutUint32(buf[8:], 24)
		le.PutUint32(buf[12:], 2)
		le.PutUint32(buf[16:], 0x10000)
		le.PutUint32(buf[20:], 0x10000)
		copy(buf[24:], p)
		cmds.Write(buf)
	}
	// LC_SEGMENT_64 (__TEXT) with optional __info_plist section at fileoff 0x1000.
	const dataOff = 0x1000
	nsects := uint32(0)
	if infoPlist != "" {
		nsects = 1
	}
	segSize := 72 + int(nsects)*80
	segBuf := make([]byte, segSize)
	le.PutUint32(segBuf[0:], lcSegment64)
	le.PutUint32(segBuf[4:], uint32(segSize))
	copy(segBuf[8:24], "__TEXT")
	le.PutUint64(segBuf[32:], 0x2000)
	le.PutUint64(segBuf[40:], 0)
	le.PutUint64(segBuf[48:], 0x2000)
	le.PutUint32(segBuf[64:], nsects)
	if nsects == 1 {
		row := segBuf[72:]
		copy(row[0:16], "__info_plist")
		copy(row[16:32], "__TEXT")
		le.PutUint64(row[32:], dataOff)
		le.PutUint64(row[40:], uint64(len(infoPlist)))
		le.PutUint32(row[48:], dataOff)
	}
	cmds.Write(segBuf)
	writeDylib(lcIDDylib, idPath)
	for _, d := range deps {
		writeDylib(lcLoadDylib, d)
	}
	out := make([]byte, 0x2000)
	le.PutUint32(out[0:], mhMagic64)
	le.PutUint32(out[4:], cpuX8664)
	le.PutUint32(out[12:], 6) // MH_DYLIB
	le.PutUint32(out[16:], uint32(2+len(deps)))
	le.PutUint32(out[20:], uint32(cmds.Len()))
	copy(out[32:], cmds.Bytes())
	if infoPlist != "" {
		copy(out[dataOff:], infoPlist)
	}
	return out
}

func TestSemanticMachOOps(t *testing.T) {
	origPlist := "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<plist version=\"1.0\"><dict><key>A</key><string>1</string></dict></plist>\n"
	bin := makeSyntheticDylib("/System/Library/Foo.dylib", []string{"/usr/lib/libedit.3.dylib", "/usr/lib/libSystem.B.dylib"}, origPlist)

	// 1. macho.set-install-name (growing name shifts subsequent load commands into padding)
	sID := spec(t, `{"id":"rename-id","kind":"op","op":"macho.set-install-name","args":{"path":"/System/Library/FooLongerOCLP.dylib"},"reason":"rename install name"}`, "")
	out1, _, err := sID.Resolve(bin)
	if err != nil {
		t.Fatalf("macho.set-install-name: %v", err)
	}
	img1, err := ParseImage(out1)
	if err != nil {
		t.Fatal(err)
	}
	names1, err := img1.dylibNames(true)
	if err != nil || names1[0] != (dylibName{lcIDDylib, "/System/Library/FooLongerOCLP.dylib"}) || len(names1) != 3 {
		t.Fatalf("unexpected dylibs after set-install-name: %+v, err=%v", names1, err)
	}

	// 2. macho.weaken-dylib
	sWeak := spec(t, `{"id":"weak-edit","kind":"op","op":"macho.weaken-dylib","args":{"path":"/usr/lib/libedit.3.dylib"},"reason":"weaken libedit"}`, "")
	out2, _, err := sWeak.Resolve(out1)
	if err != nil {
		t.Fatalf("macho.weaken-dylib: %v", err)
	}
	img2, err := ParseImage(out2)
	if err != nil {
		t.Fatal(err)
	}
	deps2, err := img2.dylibNames(false)
	if err != nil || deps2[0] != (dylibName{lcLoadWeak, "/usr/lib/libedit.3.dylib"}) || deps2[1] != (dylibName{lcLoadDylib, "/usr/lib/libSystem.B.dylib"}) {
		t.Fatalf("unexpected deps after weaken-dylib: %+v, err=%v", deps2, err)
	}

	// 3. macho.set-info-plist
	newPlist := "<?xml version=\"1.0\" encoding=\"UTF-8\"?><plist version=\"1.0\"><dict><key>B</key><true/></dict></plist>"
	sPlist := spec(t, `{"id":"set-plist","kind":"op","op":"macho.set-info-plist","args":{"xml":`+string(mustJSON(t, newPlist))+`},"reason":"replace info plist"}`, "")
	out3, _, err := sPlist.Resolve(out2)
	if err != nil {
		t.Fatalf("macho.set-info-plist: %v", err)
	}
	img3, err := ParseImage(out3)
	if err != nil {
		t.Fatal(err)
	}
	off, size, err := img3.Section("__TEXT", "__info_plist")
	if err != nil {
		t.Fatal(err)
	}
	gotPlist := string(out3[off : off+size])
	if !strings.HasPrefix(gotPlist, newPlist) || strings.TrimRight(gotPlist, "\n") != newPlist {
		t.Fatalf("unexpected __info_plist: %q", gotPlist)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
