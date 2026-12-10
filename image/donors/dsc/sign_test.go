package dsc

import (
	"bytes"
	"context"
	"debug/macho"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// signedSmall is the made-up library, cut and signed by macOS's codesign, pinned.
func signedSmall(t *testing.T) (file string, pinned []byte, rep *Report) {
	t.Helper()
	if _, err := os.Stat(codesign); err != nil {
		t.Skip("no codesign")
	}
	data, rep, err := cutSmall(t, newSmall(2), Options{})
	if err != nil {
		t.Fatal(err)
	}
	file = filepath.Join(t.TempDir(), "libcut.dylib")
	if err := os.WriteFile(file, data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Sign(context.Background(), file); err != nil {
		t.Fatal(err)
	}
	pinned, err = os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return file, pinned, rep
}

// reserve is DATA as a codesign that keeps EXTRA zero bytes after the signature's blobs writes it, with the hashes of
// before.
func reserve(t *testing.T, data []byte, extra int) []byte {
	t.Helper()
	data = append(bytes.Clone(data), make([]byte, extra)...)
	at := 32
	for i := uint32(0); i < le.Uint32(data[16:]); i++ {
		switch cmd := le.Uint32(data[at:]); {
		case cmd == lcCodeSignature:
			le.PutUint32(data[at+12:], le.Uint32(data[at+12:])+uint32(extra))
		case cmd == uint32(macho.LoadCmdSegment64) && cstr(data[at+8:at+24]) == "__LINKEDIT":
			size := le.Uint64(data[at+48:]) + uint64(extra)
			le.PutUint64(data[at+48:], size)
			le.PutUint64(data[at+32:], (size+0x3fff)&^0x3fff)
		}
		at += int(le.Uint32(data[at+4:]))
	}
	return data
}

// TestOneSignature: whatever codesign keeps free after the signature, the pinned file is the same, and macOS takes its
// signature.
func TestOneSignature(t *testing.T) {
	file, pinned, _ := signedSmall(t)
	if again, err := Pin(pinned); err != nil || !bytes.Equal(again, pinned) {
		t.Errorf("pinned twice: %v", err)
	}
	if out, err := exec.Command(codesign, "--verify", "--strict", file).CombinedOutput(); err != nil {
		t.Errorf("codesign --verify: %v %s", err, out)
	}
	for _, extra := range []int{16, 18000} {
		padded := reserve(t, pinned, extra)
		if got, err := Pin(padded); err != nil || !bytes.Equal(got, pinned) {
			t.Errorf("%d bytes kept free: %v", extra, err)
		}
	}
	padded := reserve(t, pinned, 32)
	padded[len(padded)-1] = 1
	if _, err := Pin(padded); err == nil || !strings.Contains(err.Error(), "not zeros") {
		t.Errorf("something after the signature: %v", err)
	}
	unsigned, _, _ := cutSmall(t, newSmall(2), Options{})
	if _, err := Pin(unsigned); err == nil || !strings.Contains(err.Error(), "no signature") {
		t.Errorf("not signed: %v", err)
	}
	if _, err := Pin([]byte("not a library, and longer than a header is")); err == nil {
		t.Error("not a Mach-O")
	}
	ctx, stop := context.WithCancel(context.Background())
	stop()
	if err := Sign(ctx, file); err == nil {
		t.Error("signed after the job ended")
	}
}

// objdump stands in for llvm-objdump: these lines are the library's code.
func objdump(t *testing.T, lines ...string) {
	real := disassemble
	disassemble = func(_ context.Context, _ string, line func(string)) error {
		for _, l := range lines {
			line(l)
		}
		return nil
	}
	t.Cleanup(func() { disassemble = real })
}

func TestTheCheck(t *testing.T) {
	file, _, rep := signedSmall(t)
	const (
		slot  = "7ff800003800:  \tmovq\t0xfc809(%rip), %rax       ## 0x7ff800100010"
		null  = "7ff800003807:  \tmovq\t0xfc80a(%rip), %rcx       ## 0x7ff800100018"
		own   = "7ff80000380e:  \tleaq\t0xeb(%rip), %rdi       ## 0x7ff800003900"
		off   = "7ff800003815:  \tcallq\t*0xfc7f6(%rip)       ## 0x7ff800100011"
		far   = "7ff80000381b:  \tljmpl\t*0x3fffffff(%rip)       ## 0x7ff840003820"
		miss  = "7ff800003821:  \tmovq\t0xfc000(%rip), %rax       ## 0x7ff800100828"
		plain = "7ff800003828:  \tretq"
	)
	objdump(t, slot, own, off, far, plain)
	got, err := Check(context.Background(), file, rep)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Errors) != 0 || got.RIPOperands != 4 || got.GOTSlotsUsed != 1 || got.Fixups != 15 || got.SwiftPointers != 0 ||
		len(got.Artifacts) != 2 || got.Artifacts[0] != strings.TrimSpace(off) {
		t.Errorf("%+v", got)
	}
	// slots nothing binds, instructions Ivy Bridge lacks
	objdump(t, null, miss, "7ff800003830:  \ttzcntq\t%rax, %rcx", "7ff800003834:  \tshlxq\t%rax, 0x10(%rip), %rcx       ## 0x7ff800003900")
	got, err = Check(context.Background(), file, rep)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"GOT slot 0x7ff800100018 used by code is neither bound nor rebased", "GOT slot 0x7ff800100828 used by code is neither bound nor rebased",
		"instruction Ivy Bridge lacks: 7ff800003830:  \ttzcntq\t%rax, %rcx", "instruction Ivy Bridge lacks: 7ff800003834:  \tshlxq\t%rax, 0x10(%rip), %rcx       ## 0x7ff800003900"}
	if strings.Join(got.Errors, "\n") != strings.Join(want, "\n") {
		t.Errorf("%q", got.Errors)
	}

	// image info that still says dyld did libobjc's work
	data, _ := os.ReadFile(file)
	data[0x2000+0x44] |= 1 // __DATA_CONST follows __TEXT and the GOT's page in the file
	bad := filepath.Join(t.TempDir(), "libcut.dylib")
	os.WriteFile(bad, data, 0o755)
	objdump(t)
	if got, err = Check(context.Background(), bad, rep); err != nil || len(got.Errors) != 1 || !strings.Contains(got.Errors[0], "objc_image_info flags 0x41 still claim") {
		t.Errorf("%+v %v", got, err)
	}
}

func TestTheChecksLines(t *testing.T) {
	m := operandLine.FindStringSubmatch("7ff81f8efd27:  \tmovq\t0x2071a5ea(%rip), %rax       ## 0x7ff840009318")
	if m == nil || m[2] != "movq" || m[3] != "0x7ff840009318" {
		t.Errorf("%q", m)
	}
	for insn, newer := range map[string]bool{"tzcntq\t%rax, %rcx": true, "lzcntl\t%eax, %ecx": true, "shlxq\t%rax, %rbx, %rcx": true, "vfmadd231sd\t%xmm0, %xmm1, %xmm2": true,
		"vpbroadcastd\t%xmm0, %ymm1": true, "movbel\t(%rdi), %eax": true, "vaddpd\t%ymm0, %ymm1, %ymm2": false, "roundsd\t$0x9, %xmm0, %xmm0": false,
		"bsfq\t%rax, %rcx": false, "andl\t%eax, %ecx": false} {
		if got := haswellLine.MatchString("7ff81f8efd27:  \t" + insn); got != newer {
			t.Errorf("%s: %v", insn, got)
		}
	}
}

// TestSwiftPointers: the relative pointers of Swift's records must land in the file, indirect ones on a slot dyld fills.
func TestSwiftPointers(t *testing.T) {
	const base = 0x1000
	data := make([]byte, 0x400)
	rel := func(at, target int, bits int) { le.PutUint32(data[at:], uint32(int32(target-at)|int32(bits))) }
	rel(0x000, 0x100, 0)  // a conformance record
	rel(0x100, 0x200, 1)  // its protocol, through the slot at 0x200, which is bound
	rel(0x104, 0x300, 0)  // its type
	rel(0x108, 0x2000, 0) // its witness table, outside the file
	rel(0x004, 0x120, 0)  // a second record
	rel(0x120, 0x208, 1)  // its protocol through a slot nothing fills
	le.PutUint32(data[0x12c:], 1<<3)
	rel(0x124, 0x208, 0) // its type through the same slot
	rel(0x010, 0x300, 0) // a type record
	rel(0x304, 0x200, 1) // the type's parent, through the bound slot
	rel(0x308, 0x310, 0) // its name
	rel(0x014, 0x208, 1) // a type record through the empty slot
	copy(data[0x020:], []byte{'S', 'i', 0x01, 0, 0, 0, 0, 0x02, 0, 0, 0, 0, 0x18, 1, 2, 3, 4, 5, 6, 7, 8, 0})
	rel(0x023, 0x300, 0)
	rel(0x028, 0x208, 0)
	im := &checked{data: data, segments: []*macho.Segment{{SegmentHeader: macho.SegmentHeader{Name: "__TEXT", Addr: base, Memsz: 0x400, Filesz: 0x400}}},
		sections: map[string][2]uint64{"__swift5_proto": {base, 8}, "__swift5_types": {base + 0x10, 8}, "__swift5_typeref": {base + 0x20, 0x16}}}
	count, problems, err := im.swift(map[uint64]string{base + 0x200: "bind"})
	want := []string{
		"witness table pattern at 0x1108 -> 0x3000 outside the dylib",
		"conformance protocol at 0x1120: indirect slot 0x1208 is neither bound nor rebased",
		"indirect symbolic reference at 0x1124: slot 0x1208 unbound",
		"type record at 0x1014: indirect slot unbound",
		"indirect symbolic reference at 0x1028: slot 0x1208 unbound",
	}
	if err != nil || count != 14 || strings.Join(problems, "\n") != strings.Join(want, "\n") {
		t.Errorf("%d %v\n%s", count, err, strings.Join(problems, "\n"))
	}
}
