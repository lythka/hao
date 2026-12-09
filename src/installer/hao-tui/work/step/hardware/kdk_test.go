package hardware

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// macho and fat are the Python tests' fixtures (test_kdk_intel_payload.py).
func macho(cpu, sub uint32) []byte {
	b := binary.LittleEndian.AppendUint32([]byte("\xcf\xfa\xed\xfe"), cpu)
	return append(binary.LittleEndian.AppendUint32(b, sub), bytes.Repeat([]byte("signed-slice-unchanged"), 8)...)
}

func fat(a, b []byte) []byte {
	const o, p = 4096, 8192
	h := binary.BigEndian.AppendUint32([]byte("\xca\xfe\xba\xbe"), 2)
	for _, e := range [][5]uint32{{cpuX86, 3, o, uint32(len(a)), 12}, {cpuARM64, 2, p, uint32(len(b)), 12}} {
		for _, v := range e {
			h = binary.BigEndian.AppendUint32(h, v)
		}
	}
	h = append(append(h, make([]byte, o-len(h))...), a...)
	return append(append(h, make([]byte, p-o-len(a))...), b...)
}

func put(t *testing.T, top, rel string, data []byte) string {
	t.Helper()
	p := filepath.Join(top, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestIntelKDK(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	intel, arm := macho(cpuX86, 3), macho(cpuARM64, 2)
	original := fat(intel, arm)
	put(t, src, "Fat.kext/Contents/MacOS/Fat", original)
	put(t, src, "Arm.kext/Contents/MacOS/Arm", arm)
	put(t, src, "Arm.kext/Contents/Info.plist", []byte("new-arm-plist"))
	native := put(t, src, "Native.kext/Native", intel)
	put(t, src, "Fat.kext.dSYM/debug", []byte("debug"))
	put(t, src, "Fat.kext/Fat_kasan", []byte("variant"))
	put(t, src, "Host.kext/Contents/PlugIns/Plug.kext/Contents/MacOS/Plug", arm) // the nearest bundle goes
	put(t, src, "Host.kext/Contents/MacOS/Host", fat(intel, arm))
	put(t, src, "Loose/Fat", original) // not inside a kernel extension: copied whole
	if err := os.Symlink("Native.kext", filepath.Join(src, "Alias.kext")); err != nil {
		t.Fatal(err)
	}
	old := time.Unix(1600000000, 123456789)
	if err := os.Chmod(native, 0o640); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{native, filepath.Join(src, "Fat.kext/Contents/MacOS/Fat"), filepath.Join(src, "Fat.kext")} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(dir, "new/out")
	k, err := IntelKDK(t.Context(), nil, src, out)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(k.Excluded, []string{"Arm.kext", "Host.kext/Contents/PlugIns/Plug.kext"}) ||
		!slices.Equal(k.Thinned, []string{"Fat.kext/Contents/MacOS/Fat", "Host.kext/Contents/MacOS/Host"}) {
		t.Fatalf("%+v", k)
	}
	read := func(rel string) []byte { b, _ := os.ReadFile(filepath.Join(out, rel)); return b }
	if !bytes.Equal(read("Fat.kext/Contents/MacOS/Fat"), intel) || !bytes.Equal(read("Native.kext/Native"), intel) ||
		!bytes.Equal(read("Loose/Fat"), original) {
		t.Fatal("contents")
	}
	if b, _ := os.ReadFile(filepath.Join(src, "Fat.kext/Contents/MacOS/Fat")); !bytes.Equal(b, original) {
		t.Fatal("the source changed")
	}
	for _, gone := range []string{"Arm.kext", "Fat.kext.dSYM", "Fat.kext/Fat_kasan", "Host.kext/Contents/PlugIns/Plug.kext"} {
		if _, err := os.Lstat(filepath.Join(out, gone)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(gone, err)
		}
	}
	if l, err := os.Readlink(filepath.Join(out, "Alias.kext")); err != nil || l != "Native.kext" {
		t.Fatal(l, err)
	}
	for _, rel := range []string{"Native.kext/Native", "Fat.kext/Contents/MacOS/Fat", "Fat.kext"} {
		st, err := os.Lstat(filepath.Join(out, rel))
		want, _ := os.Lstat(filepath.Join(src, rel))
		if err != nil || !st.ModTime().Equal(old) || st.Mode() != want.Mode() {
			t.Fatal(rel, st.Mode(), st.ModTime(), err)
		}
	}
}

type refusal struct {
	name string
	data []byte
	want string
}

// refusals are fat headers OCLP refuses, one or more of each kind.
func refusals() []refusal {
	be := binary.BigEndian.AppendUint32
	thinX86 := macho(cpuX86, 3)
	generic := func(sub uint32) []byte { // a fat file whose first slice is x86_64 of SUB
		b := fat(macho(cpuX86, sub), macho(cpuARM64, 2))
		binary.BigEndian.PutUint32(b[12:], sub)
		return b
	}
	field := func(b []byte, off int, v uint32) []byte {
		b = slices.Clone(b)
		binary.BigEndian.PutUint32(b[off:], v)
		return b
	}
	base := fat(thinX86, macho(cpuARM64, 2))
	n := uint32(len(thinX86))
	slices3 := func(e ...[5]uint32) []byte { // a fat file of these table entries, each slice a Mach-O of its entry
		h := be([]byte("\xca\xfe\xba\xbe"), uint32(len(e)))
		for _, x := range e {
			for _, v := range x {
				h = be(h, v)
			}
		}
		h = append(h, make([]byte, 12288-len(h))...)
		for _, x := range e {
			copy(h[x[2]:], macho(x[0], x[1]))
		}
		return h
	}
	return []refusal{
		// the third overlaps the second and repeats the first: OCLP looks at every overlap first
		{"overlap before duplicate", slices3([5]uint32{cpuX86, 3, 4096, n, 12}, [5]uint32{cpuARM64, 2, 8192, n, 12},
			[5]uint32{cpuX86, 3, 8192, n, 12}), "overlapping fat slices"},
		{"short thin", []byte("\xcf\xfa\xed\xfe\x07\x00"), "truncated Mach-O"},
		{"short fat", []byte("\xca\xfe\xba\xbe\x00"), "truncated fat header"},
		{"no slices", be([]byte("\xca\xfe\xba\xbe"), 0), "invalid fat architecture count"},
		{"65 slices", be([]byte("\xca\xfe\xba\xbe"), 65), "invalid fat architecture count"},
		{"table past the end", be([]byte("\xca\xfe\xba\xbe"), 999), "invalid fat architecture count"},
		{"align 31", field(base, 24, 31), "invalid fat slice bounds"},
		{"misaligned", field(base, 16, 4097), "invalid fat slice bounds"},
		{"inside the table", field(base, 16, 0), "invalid fat slice bounds"},
		{"under 12 bytes", field(base, 20, 11), "invalid fat slice bounds"},
		{"past the end", field(base, 20, 1<<20), "invalid fat slice bounds"},
		{"overlap", field(field(base, 36, 4096), 44, 0), "overlapping fat slices"},
		{"duplicate", field(field(base, 28, cpuX86), 32, 3), "duplicate fat architecture"},
		{"x86_64h only", generic(8), "generic x86_64 slice absent"},
		{"slice is arm64", fat(macho(cpuARM64, 2), macho(cpuARM64, 2)), "fat slice header mismatch"},
		{"slice not Mach-O", fat(bytes.Repeat([]byte("x"), 40), macho(cpuARM64, 2)), "fat slice header mismatch"},
	}
}

func TestIntelKDKRefusals(t *testing.T) {
	thinX86 := macho(cpuX86, 3)
	field := func(b []byte, off int, v uint32) []byte {
		b = slices.Clone(b)
		binary.BigEndian.PutUint32(b[off:], v)
		return b
	}
	base := fat(thinX86, macho(cpuARM64, 2))
	for _, c := range refusals() {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			put(t, filepath.Join(dir, "src"), "A.kext/Good", base)
			put(t, filepath.Join(dir, "src"), "B.kext/Contents/Bad", c.data)
			out := filepath.Join(dir, "out")
			_, err := IntelKDK(t.Context(), nil, filepath.Join(dir, "src"), out)
			if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "B.kext/Contents/Bad") {
				t.Fatal(err)
			}
			if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
				t.Fatal("made before every header was read", err)
			}
		})
	}
	t.Run("capability bits", func(t *testing.T) {
		b := fat(macho(cpuX86, 3), macho(cpuARM64, 0x80000002))
		arches, x86, err := header(bytes.NewReader(b), int64(len(b)))
		if err != nil || len(arches) != 2 || x86 == nil || *x86 != [2]int64{4096, int64(len(thinX86))} {
			t.Fatal(arches, x86, err)
		}
	})
	t.Run("generic beside x86_64h", func(t *testing.T) {
		b := field(fat(thinX86, macho(cpuX86, 8)), 28, cpuX86)
		b = field(b, 32, 8)
		if _, x86, err := header(bytes.NewReader(b), int64(len(b))); err != nil || *x86 != [2]int64{4096, int64(len(thinX86))} {
			t.Fatal(x86, err)
		}
	})
	t.Run("out is there", func(t *testing.T) {
		dir := t.TempDir()
		if _, err := IntelKDK(t.Context(), nil, dir, dir); err == nil || !strings.Contains(err.Error(), "already exists") {
			t.Fatal(err)
		}
		if err := os.Symlink("nowhere", filepath.Join(dir, "link")); err != nil {
			t.Fatal(err)
		}
		if _, err := IntelKDK(t.Context(), nil, dir, filepath.Join(dir, "link")); err == nil {
			t.Fatal("made through a dangling link")
		}
	})
	t.Run("special file", func(t *testing.T) {
		dir := t.TempDir()
		put(t, filepath.Join(dir, "src"), "A.kext/Good", base)
		if err := syscall.Mkfifo(filepath.Join(dir, "src/A.kext/pipe"), 0o644); err != nil {
			t.Fatal(err)
		}
		out := filepath.Join(dir, "out")
		if _, err := IntelKDK(t.Context(), nil, filepath.Join(dir, "src"), out); err == nil || !strings.Contains(err.Error(), "not a file") {
			t.Fatal(err)
		}
		if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("a stop left the folder", err)
		}
	})
}

// headerCases are crafted and mutated fat headers for the oracle and the fuzzer.
func headerCases() [][]byte {
	base := fat(macho(cpuX86, 3), macho(cpuARM64, 2))
	cases := [][]byte{base, macho(cpuX86, 3), macho(cpuARM64, 0x80000002), []byte("\xca\xfe\xba\xbf\x00\x00\x00\x01"),
		[]byte("\xbe\xba\xfe\xca\x01\x00\x00\x00"), []byte("\xfe\xed\xfa\xcf\x01\x00\x00\x07\x00\x00\x00\x03"), {}, []byte("\xca")}
	wide := binary.BigEndian.AppendUint32([]byte("\xca\xfe\xba\xbf"), 1)
	wide = binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(wide, cpuX86), 3)
	wide = binary.BigEndian.AppendUint64(binary.BigEndian.AppendUint64(wide, 4096), uint64(len(macho(cpuX86, 3))))
	wide = append(binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(wide, 12), 0), make([]byte, 4096-40)...)
	cases = append(cases, append(wide, macho(cpuX86, 3)...))
	for _, c := range refusals() {
		cases = append(cases, c.data)
	}
	cases = append(cases, seeds()...)
	r := rand.New(rand.NewPCG(1, 2))
	for range 3000 {
		b := slices.Clone(cases[r.IntN(len(cases))])
		for range 1 + r.IntN(4) {
			if len(b) == 0 {
				break
			}
			switch i := r.IntN(min(len(b), 64)); r.IntN(3) {
			case 0:
				b[i] = byte(r.IntN(256))
			case 1:
				b[i] = []byte{0, 1, 2, 3, 7, 8, 12, 0x10, 0x20, 0xff}[r.IntN(10)]
			default:
				b = b[:r.IntN(len(b)+1)]
			}
		}
		cases = append(cases, b)
	}
	return cases
}

// TestHeaderOracle reads the same headers with the Go and with OCLP's architecture(): HAO_KDK_PREPARER is
// kdk_intel_payload.py, HAO_KDK_PYTHON the Python that runs it.
func TestHeaderOracle(t *testing.T) {
	preparer, python := os.Getenv("HAO_KDK_PREPARER"), os.Getenv("HAO_KDK_PYTHON")
	if preparer == "" || python == "" {
		t.Skip("HAO_KDK_PREPARER or HAO_KDK_PYTHON is not set")
	}
	dir := t.TempDir()
	cases := headerCases()
	args := []string{"-I", "-B", "-c", `import json,runpy,sys
from pathlib import Path
m=runpy.run_path(sys.argv[1]);out=[]
for p in sys.argv[2:]:
    try:
        a,s=m['architecture'](Path(p));out.append([[list(x) for x in a],list(s) if s else None])
    except ValueError as e: out.append(str(e).split(':')[0])
print(json.dumps(out))`, preparer}
	for i, b := range cases {
		args = append(args, put(t, dir, fmt.Sprint(i), b))
	}
	raw, err := exec.Command(python, args...).Output()
	if err != nil {
		t.Fatal(err)
	}
	var want []any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	refused := map[string]int{}
	for i, b := range cases {
		arches, x86, err := header(bytes.NewReader(b), int64(len(b)))
		var got any = []any{[]any{}, nil}
		if err != nil {
			got = err.Error()
			refused[err.Error()]++
		} else {
			list := []any{}
			for _, a := range arches {
				list = append(list, []any{float64(a[0]), float64(a[1])})
			}
			var sel any
			if x86 != nil {
				sel = []any{float64(x86[0]), float64(x86[1])}
			}
			got = []any{list, sel}
		}
		if fmt.Sprint(got) != fmt.Sprint(want[i]) {
			t.Errorf("case %d %x: go %v, python %v", i, b[:min(len(b), 48)], got, want[i])
		}
	}
	t.Logf("%d headers read as OCLP reads them; refused: %v", len(cases), refused)
}

// small is a fat file of these slices packed right after its table (alignment 1), so that the fuzzer's seeds are small.
func small(wide bool, parts ...[]byte) []byte {
	be, le := binary.BigEndian, binary.LittleEndian
	h, width := []byte("\xca\xfe\xba\xbe"), 20
	if wide {
		h, width = []byte("\xca\xfe\xba\xbf"), 32
	}
	h = be.AppendUint32(h, uint32(len(parts)))
	off := 8 + width*len(parts)
	for _, p := range parts {
		h = be.AppendUint32(be.AppendUint32(h, le.Uint32(p[4:])), le.Uint32(p[8:]))
		if wide {
			h = be.AppendUint32(be.AppendUint32(be.AppendUint64(be.AppendUint64(h, uint64(off)), uint64(len(p))), 0), 0)
		} else {
			h = be.AppendUint32(be.AppendUint32(be.AppendUint32(h, uint32(off)), uint32(len(p))), 0)
		}
		off += len(p)
	}
	for _, p := range parts {
		h = append(h, p...)
	}
	return h
}

// seeds are small headers of each form, each read without a refusal.
func seeds() [][]byte {
	x86, x86h, arm := macho(cpuX86, 3)[:16], macho(cpuX86, 8)[:16], macho(cpuARM64, 2)[:16]
	return [][]byte{x86, small(false, x86, arm), small(true, x86, arm), small(false, arm, x86), small(false, x86h, x86), small(true, arm)}
}

func FuzzHeader(f *testing.F) {
	for _, b := range seeds() {
		if _, _, err := header(bytes.NewReader(b), int64(len(b))); err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		arches, x86, err := header(bytes.NewReader(b), int64(len(b)))
		if err != nil {
			return
		}
		if x86 != nil && (x86[0] < 8 || x86[1] < 12 || x86[0]+x86[1] > int64(len(b)) || !slices.Contains(arches, [2]uint32{cpuX86, 3})) {
			t.Fatal(arches, *x86)
		}
	})
}
