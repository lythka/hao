package cachefix

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The two native repairs on small families of their own, each case against the tool's Python module.

// Pointers in these families are stored as slide info v2 keeps them: an offset from slideAdd, with a delta in the bits
// of slideMask.
const (
	slideMask = 0x00ff000000000000
	slideAdd  = testBase
)

// slid is how a family of these tests stores a pointer to TARGET.
func slid(target uint64) uint64 { return target - slideAdd | 0x0003000000000000 }

// nativeImage is an x86_64 image with a __text section at 0x1000 (0x3000 bytes), a UUID unless NOUUID, and CODE
// placed in the text; DATA puts bytes at offsets of the image, PTRS pointers (offset -> target offset).
type nativeImage struct {
	code   map[int][]byte
	data   map[int]string
	ptrs   map[int]int
	uuids  int
	noText bool
}

func (n nativeImage) build(address uint64) []byte {
	b := machO(address, 0x10000, sect{"__text", 0x1000, 0x3000})
	if n.noText {
		copy(b[104:], "__cstring")
	}
	for range n.uuids {
		at := 32 + le.Uint32(b[20:])
		le.PutUint32(b[at:], 0x1b)
		le.PutUint32(b[at+4:], 24)
		copy(b[at+8:], "\x30\x1a\xfc\x24\x00\x11\x22\x33\x44\x55\x66\x77\x88\x99\xaa\xbb")
		le.PutUint32(b[16:], le.Uint32(b[16:])+1)
		le.PutUint32(b[20:], le.Uint32(b[20:])+24)
	}
	for at, c := range n.code {
		copy(b[at:], c)
	}
	for at, s := range n.data {
		copy(b[at:], s)
	}
	for at, to := range n.ptrs {
		le.PutUint64(b[at:], slid(address+uint64(to)))
	}
	return b
}

// rip puts the 32-bit RIP-relative FIELD of the instruction bytes at AT of IMAGE so that it reaches TO.
func rip(image []byte, at, field, to int) {
	le.PutUint32(image[at+field:], uint32(int32(to-(at+field+4))))
}

// mpsCase is MPSNDArray with its context at 0x1100, the selector and the class it uses.
func mpsCase(change func(code []byte, n *nativeImage)) func(uint64) []byte {
	return func(address uint64) []byte {
		code := make([]byte, 0x3000)
		n := nativeImage{code: map[int][]byte{0x1000: code}, uuids: 1,
			data: map[int]string{0x8000: mpsSelector + "\x00", 0x8200: mpsClass + "\x00"},
			// selector reference, class reference, the class's read-only data (a flag bit set), its name
			ptrs: map[int]int{0x8100: 0x8000, 0x8500: 0x8400, 0x8400 + 32: 0x8301, 0x8300 + 24: 0x8200}}
		copy(code[0x100:], mpsOriginal)
		rip(code, 0x100, mpsSelRef, 0x8100-0x1000)
		rip(code, 0x100, mpsClassRef, 0x8500-0x1000)
		if change != nil {
			change(code, &n)
		}
		return n.build(address)
	}
}

// audioCase is AudioAccessoryServices with the zero check of the console uid at 0x1100 branching to the message send at
// 0x1400, whose selector reference names _handleServerDied.
func audioCase(change func(code []byte, n *nativeImage)) func(uint64) []byte {
	return func(address uint64) []byte {
		code := make([]byte, 0x3000)
		n := nativeImage{code: map[int][]byte{0x1000: code}, uuids: 1, data: map[int]string{0x8000: audioSelector + "\x00"}, ptrs: map[int]int{0x8100: 0x8000}}
		branch := func(at, to int) {
			copy(code[at:], unhex("837df4000f8400000000"))
			rip(code, at, 6, to)
		}
		send := func(at int) {
			copy(code[at:], unhex("488b3500000000"+"4c89ff"+"ff1500000000"))
			rip(code, at, 3, 0x8100-0x1000)
			rip(code, at, 12, 0x7000)
		}
		branch(0x100, 0x400)
		send(0x400)
		if change != nil {
			change(code, &n)
		}
		return n.build(address)
	}
}

func TestNativeRepairsAgreeWithPython(t *testing.T) {
	mps := func(name string, change func(code []byte, n *nativeImage)) map[string]func(uint64) []byte {
		return map[string]func(uint64) []byte{name: mpsCase(change)}
	}
	audio := func(change func(code []byte, n *nativeImage)) map[string]func(uint64) []byte {
		return map[string]func(uint64) []byte{audioImage: audioCase(change)}
	}
	cases := []struct {
		name   string
		images map[string]func(uint64) []byte
		slide  uint32
		want   string // a part of the refusal, or "" for one edit, or "-" for none
	}{
		{"matrix as authored", mps(mpsImage, nil), 2, ""},
		{"matrix repaired", mps(mpsImage, func(c []byte, _ *nativeImage) { c[0x100+mpsAdd], c[0x100+mpsCmp] = 0xe7, 0xf8 }), 2, "-"},
		{"matrix mixed", mps(mpsImage, func(c []byte, _ *nativeImage) { c[0x100+mpsCmp] = 0xf8 }), 2, "mixed family immediates (MPSNDArray 301AFC24"},
		{"matrix twice", mps(mpsImage, func(c []byte, _ *nativeImage) { copy(c[0x1100:], c[0x100:0x100+len(mpsOriginal)]) }), 2, "found original=2, repaired=0"},
		{"matrix missing", mps(mpsImage, func(c []byte, _ *nativeImage) { c[0x100] = 0x90 }), 2, "found original=0, repaired=0"},
		{"matrix selector", mps(mpsImage, func(_ []byte, n *nativeImage) { n.data[0x8000] = "init\x00" }), 2, "initializer selector differs"},
		{"matrix class", mps(mpsImage, func(_ []byte, n *nativeImage) { n.data[0x8200] = "MPSMatrix\x00" }), 2, "initializer class differs"},
		{"matrix two UUIDs", mps(mpsImage, func(_ []byte, n *nativeImage) { n.uuids = 2 }), 2, "MPSNDArray UUID/__TEXT/__text layout"},
		{"matrix no __text", mps(mpsImage, func(_ []byte, n *nativeImage) { n.noText = true }), 2, "MPSNDArray UUID/__TEXT/__text layout"},
		{"matrix slide v3", mps(mpsImage, nil), 3, "unsupported slide info v3"},
		{"matrix no image", mps("/usr/lib/other", nil), 2, "expected one cached image"},
		{"audio as authored", audio(nil), 2, ""},
		{"audio repaired", audio(func(c []byte, _ *nativeImage) { copy(c[0x40a:], audioNop) }), 2, "-"},
		{"audio no branch", audio(func(c []byte, _ *nativeImage) { c[0x103] = 1 }), 2, "expected one no-console _handleServerDied call, found 0"},
		{"audio another selector", audio(func(_ []byte, n *nativeImage) { n.data[0x8000] = "_handleServerGone\x00" }), 2, "found 0"},
		{"audio selector nowhere", audio(func(_ []byte, n *nativeImage) { n.ptrs[0x8100] = 0x7fff0000 }), 2, "found 0"},
		{"audio twice", audio(func(c []byte, _ *nativeImage) {
			copy(c[0x200:], c[0x100:0x10a])
			rip(c, 0x200, 6, 0x800)
			copy(c[0x800:], c[0x400:0x410])
			rip(c, 0x800, 3, 0x8100-0x1000)
		}), 2, "found 2"},
		{"audio no UUID", audio(func(_ []byte, n *nativeImage) { n.uuids = 0 }), 2, "AudioAccessoryServices UUID, __TEXT or __text layout"},
		{"audio not x86_64", map[string]func(uint64) []byte{audioImage: func(a uint64) []byte { b := audioCase(nil)(a); b[4] = 0x0c; return b }}, 2, "expected native x86_64 AudioAccessoryServices"},
		{"audio bad load command", map[string]func(uint64) []byte{audioImage: func(a uint64) []byte { b := audioCase(nil)(a); b[36] = 4; return b }}, 2, "invalid load command"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			var order []string
			for name := range c.images {
				order = append(order, name)
			}
			family(t, dir, "x86_64", c.slide, c.images, order...)
			main := filepath.Join(dir, Stem)
			data, err := os.ReadFile(main)
			if err != nil {
				t.Fatal(err)
			}
			le.PutUint64(data[0x2c0+24:], slideMask)
			le.PutUint64(data[0x2c0+32:], slideAdd)
			if err := os.WriteFile(main, data, 0o644); err != nil {
				t.Fatal(err)
			}
			x, err := OpenX86(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer x.Close()
			ours, err := x.MPSMatrix()
			expression := "mps_matrix_initializer.plan_cache_family(d)"
			if strings.HasPrefix(c.name, "audio") {
				ours, err = x.AudioNoConsole()
				expression = "audio_no_console.plan(d)"
			}
			switch {
			case c.want == "" && (err != nil || len(ours.Edits(Stem)) != 1):
				t.Fatal("one edit was expected", err)
			case c.want == "-" && (err != nil || len(ours.Names()) != 0):
				t.Fatal("no edit was expected", err)
			case len(c.want) > 1 && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Fatalf("refused with %v, not %q", err, c.want)
			}
			theirs, refused := python(t, nil, expression, dir)
			if c.name == "audio bad load command" {
				// the shared reader's words for a malformed load command; the module has its own
				if err == nil || refused != "invalid AudioAccessoryServices load command" {
					t.Fatalf("refused: %v; the module refused: %q", err, refused)
				}
				return
			}
			agree(t, c.name, ours, err, theirs, refused)
		})
	}
}

// FuzzNativePlanners: a damaged cache file is refused with an error, never a fault.
func FuzzNativePlanners(f *testing.F) {
	for i, images := range []map[string]func(uint64) []byte{{mpsImage: mpsCase(nil)}, {audioImage: audioCase(nil)}} {
		f.Add(seedFamily(f, images, i))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, Stem), data, 0o644); err != nil {
			t.Fatal(err)
		}
		x, err := OpenX86(dir)
		if err != nil {
			return
		}
		defer x.Close()
		x.MPSMatrix()
		x.AudioNoConsole()
	})
}

// seedFamily is the main file of a one-image family of IMAGES, as the fuzzer's seed.
func seedFamily(f *testing.F, images map[string]func(uint64) []byte, _ int) []byte {
	t := &testing.T{}
	dir := f.TempDir()
	for name := range images {
		family(t, dir, "x86_64", 2, images, name)
	}
	data, err := os.ReadFile(filepath.Join(dir, Stem))
	if err != nil {
		f.Fatal(err)
	}
	return data
}
