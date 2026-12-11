package codesig

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// x86 is the corpus's x86_64 program, which is not signed.
func x86(t *testing.T) []byte {
	t.Helper()
	for _, s := range Slices(corpus(t, "macho/fat-x86_64-arm64e")) {
		if s.CPU == CPUX8664 {
			return s.Data
		}
	}
	t.Fatal("the corpus has no x86_64 program")
	return nil
}

// TestAddDylib is src/metal/adapter/src/add_reexport.py and live-text's append_dylibs: one command more, after the
// last, in the header's padding; nothing else changes.
func TestAddDylib(t *testing.T) {
	mo := x86(t)
	const path = "/usr/lib/libShim.dylib" // 48 bytes and 16 to spare: the 64 of padding the program has
	out, err := AddDylib(mo, LCReexportDylib, path, 0x10000, 0x20000, 16)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := Commands(mo, "", 0)
	after, err := Commands(out, "", 0)
	if err != nil || len(after) != len(before)+1 {
		t.Fatal(len(after), err)
	}
	c := after[len(after)-1]
	if c.Cmd != LCReexportDylib || c.Size != 48 || le.Uint32(out[c.Off+8:]) != 24 || le.Uint32(out[c.Off+12:]) != 0 ||
		le.Uint32(out[c.Off+16:]) != 0x10000 || le.Uint32(out[c.Off+20:]) != 0x20000 || string(CString(out[c.Off+24:c.Off+c.Size])) != path {
		t.Errorf("the command is % x", out[c.Off:c.Off+c.Size])
	}
	if !bytes.Equal(out[:16], mo[:16]) || !bytes.Equal(out[24:c.Off], mo[24:c.Off]) || !bytes.Equal(out[c.Off+c.Size:], mo[c.Off+c.Size:]) {
		t.Error("more than the command and the header's counts changed")
	}
	full := bytes.Clone(mo)
	full[c.Off+60] = 1 // a byte that is not padding where the command and its room would go
	for _, bad := range []struct {
		mo   []byte
		room int
		want string
	}{{corpus(t, "macho/exec-arm64"), 0, "not a thin x86_64"}, {mo, 1 << 20, "no room"}, {full, 16, "no room"}, {mo[:40], 0, "overrun"}} {
		if _, err := AddDylib(bad.mo, LCLoadDylib, path, 0, 0, bad.room); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("want %q, got %v", bad.want, err)
		}
	}
}

// TestReserve is adhoc_sign.normalize: whatever codesign reserves, the signature keeps the size macOS 27's leaves.
func TestReserve(t *testing.T) {
	file := filepath.Join(t.TempDir(), "x86")
	if err := os.WriteFile(file, x86(t), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Codesign(context.Background(), "-f", "-s", "-", file); err != nil {
		t.Skip("codesign:", err)
	}
	signed, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	reserved := func(b []byte) bool {
		off, size, _, _ := SignatureRange(b)
		return uint64(size) == (uint64(be.Uint32(b[off+4:]))+15)&^15+16
	}
	for _, in := range [][]byte{signed, inflate(t, signed, 18000)} {
		got, err := Reserve(in)
		if err != nil || !reserved(got) {
			t.Fatal(err)
		}
		if v, err := Check(got); err != nil || v.Verdict != "valid" {
			t.Fatal(v.Verdict, v.Why, err)
		}
		if again, _ := Reserve(got); &again[0] != &got[0] {
			t.Error("a signature at the size was changed")
		}
	}
	off, _, _, _ := SignatureRange(signed)
	small := TrimSignature(signed, (uint64(be.Uint32(signed[off+4:]))+15)&^15)
	for _, bad := range [][]byte{x86(t), small} {
		if _, err := Reserve(bad); err == nil {
			t.Error("refused nothing")
		}
	}
}
