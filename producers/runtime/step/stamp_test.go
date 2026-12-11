package runtime

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// kernelCollection is a small collection with one fileset entry NAME: a kernel with one segment at VM that holds the
// activator TABLE at its start, an LC_UUID, and the symbols SYMS.
func kernelCollection(name string, table [4]uint64, syms map[string]uint64, uuid bool) []byte {
	const vm, hoff = 0xffffff8000200000, 0x1000
	l := binary.LittleEndian
	entry := make([]byte, 32, 64)
	l.PutUint32(entry, lcFilesetEntry)
	l.PutUint64(entry[8:], vm)
	l.PutUint64(entry[16:], hoff)
	l.PutUint32(entry[24:], 32)
	entry = append(entry, name...)
	entry = append(entry, make([]byte, 8-len(entry)%8)...)
	l.PutUint32(entry[4:], uint32(len(entry)))
	kc := make([]byte, 0x4000)
	l.PutUint32(kc, 0xfeedfacf)
	l.PutUint32(kc[16:], 1)
	l.PutUint32(kc[20:], uint32(len(entry)))
	copy(kc[32:], entry)

	// the kernel: its segment is the file from 0x2000, mapped at vm
	var cmds []byte
	seg := make([]byte, 72)
	l.PutUint32(seg, 0x19)
	l.PutUint32(seg[4:], 72)
	copy(seg[8:], "__DATA")
	l.PutUint64(seg[24:], vm)
	l.PutUint64(seg[32:], 0x1000)
	l.PutUint64(seg[40:], 0x2000)
	l.PutUint64(seg[48:], 0x1000)
	cmds = append(cmds, seg...)
	n := uint32(2)
	if uuid {
		u := make([]byte, 24)
		l.PutUint32(u, 0x1b)
		l.PutUint32(u[4:], 24)
		copy(u[8:], "0123456789abcdef")
		cmds = append(cmds, u...)
		n++
	}
	var names []string
	for s := range syms {
		names = append(names, s)
	}
	strs := []byte{0}
	symtab := make([]byte, 0, 16*len(names))
	for _, s := range names {
		e := make([]byte, 16)
		l.PutUint32(e, uint32(len(strs)))
		e[4] = 0x0f
		l.PutUint64(e[8:], syms[s])
		symtab = append(symtab, e...)
		strs = append(append(strs, s...), 0)
	}
	st := make([]byte, 24)
	l.PutUint32(st, 0x2)
	l.PutUint32(st[4:], 24)
	l.PutUint32(st[8:], 0x3000)
	l.PutUint32(st[12:], uint32(len(names)))
	l.PutUint32(st[16:], 0x3800)
	l.PutUint32(st[20:], uint32(len(strs)))
	cmds = append(cmds, st...)
	l.PutUint32(kc[hoff:], 0xfeedfacf)
	l.PutUint32(kc[hoff+16:], n)
	l.PutUint32(kc[hoff+20:], uint32(len(cmds)))
	copy(kc[hoff+32:], cmds)
	for i, w := range table {
		l.PutUint64(kc[0x2000+8*i:], w)
	}
	copy(kc[0x3000:], symtab)
	copy(kc[0x3800:], strs)
	return kc
}

// kextBinary is a Mach-O with a __DATA,__hao_identity section of SIZE bytes that begins with MAGIC and VERSION.
func kextBinary(size uint64, magic, version uint32) []byte {
	l := binary.LittleEndian
	b := make([]byte, 0x400)
	l.PutUint32(b, 0xfeedfacf)
	l.PutUint32(b[16:], 1)
	l.PutUint32(b[20:], 152)
	c := b[32:]
	l.PutUint32(c, 0x19)
	l.PutUint32(c[4:], 152)
	copy(c[8:], "__DATA")
	l.PutUint32(c[64:], 1)
	copy(c[72:], "__hao_identity")
	copy(c[88:], "__DATA")
	l.PutUint64(c[72+40:], size)
	l.PutUint32(c[72+48:], 0x200)
	l.PutUint32(b[0x200:], magic)
	l.PutUint32(b[0x204:], version)
	return b
}

func TestStamp(t *testing.T) {
	const vm = 0xffffff8000200000
	syms := map[string]uint64{"_printf": vm + 0x100, "_image_activation_callbacks": vm, "_IOSleep": vm + 0x200,
		"_ml_set_interrupts_enabled": vm + 0x300, "_sysctl_register_oid": vm + 0x400}
	table := [4]uint64{vm + 0x10, vm + 0x20, vm + 0x30, 0}
	id, err := KernelIdentity(kernelCollection("com.apple.kernel", table, syms, true))
	if err != nil {
		t.Fatal(err)
	}
	if string(id.UUID[:]) != "0123456789abcdef" || id.Header != vm || id.Printf != vm+0x100 || id.Table != vm || id.Acts != [3]uint64{vm + 0x10, vm + 0x20, vm + 0x30} ||
		id.Checks != [3]uint64{vm + 0x200, vm + 0x300, vm + 0x400} || id.FD != [14]uint64{} || id.FDOff == "" {
		t.Errorf("%+v", id)
	}
	out, err := id.Stamped(kextBinary(stampSize, stampMagic, stampVersion))
	if err != nil {
		t.Fatal(err)
	}
	b := out[0x200 : 0x200+stampSize]
	l := binary.LittleEndian
	if l.Uint32(b) != stampMagic || l.Uint32(b[4:]) != 3 || string(b[8:24]) != "0123456789abcdef" || l.Uint64(b[24:]) != vm || l.Uint64(b[32:]) != vm+0x100 ||
		l.Uint64(b[40:]) != vm || l.Uint64(b[48:]) != vm+0x10 || l.Uint64(b[64:]) != vm+0x30 || l.Uint64(b[72:]) != vm+0x200 || !bytes.Equal(b[96:], make([]byte, 80)) {
		t.Errorf("%x", b)
	}
	if !bytes.Equal(out[:0x200], kextBinary(stampSize, stampMagic, stampVersion)[:0x200]) {
		t.Error("bytes outside the section changed")
	}

	refuse := func(kc []byte, needle string) {
		t.Helper()
		if _, err := KernelIdentity(kc); err == nil || !strings.Contains(err.Error(), needle) {
			t.Errorf("got %v, want %q", err, needle)
		}
	}
	refuse(kernelCollection("com.apple.other", table, syms, true), "com.apple.kernel not found")
	refuse(kernelCollection("com.apple.kernel", table, syms, false), "lacks LC_UUID or symbols")
	fewer := map[string]uint64{"_printf": vm + 0x100, "_image_activation_callbacks": vm}
	refuse(kernelCollection("com.apple.kernel", table, fewer, true), "lacks LC_UUID or symbols (found ['_image_activation_callbacks', '_printf'])")
	refuse(kernelCollection("com.apple.kernel", [4]uint64{vm, vm, vm, vm}, syms, true), "activator table is not [mach, fat, shell, NULL]")
	refuse(kernelCollection("com.apple.kernel", [4]uint64{vm, 0, vm, 0}, syms, true), "activator table is not [mach, fat, shell, NULL]")
	away := map[string]uint64{"_printf": 1, "_image_activation_callbacks": 0x5000, "_IOSleep": 1, "_ml_set_interrupts_enabled": 1, "_sysctl_register_oid": 1}
	refuse(kernelCollection("com.apple.kernel", table, away, true), "not file-backed in the kernel entry")
	refuse(make([]byte, 16), "malformed input")
	cut := kernelCollection("com.apple.kernel", table, syms, true)
	binary.LittleEndian.PutUint32(cut[0x1000+20:], 1<<30)
	refuse(cut, "malformed input")

	for _, c := range []struct {
		kext   []byte
		needle string
	}{{kextBinary(stampSize-8, stampMagic, stampVersion), "kext has no __hao_identity section"},
		{make([]byte, 64), "kext has no __hao_identity section"},
		{kextBinary(stampSize, stampMagic, 2), "unexpected identity block 0x494f4148/2"},
		{kextBinary(stampSize, 0, stampVersion), "unexpected identity block 0x0/3"}} {
		if _, err := id.Stamped(c.kext); err == nil || !strings.Contains(err.Error(), c.needle) {
			t.Errorf("got %v, want %q", err, c.needle)
		}
	}
}

// TestRealStamp stamps the HaoExec.kext at HAO_STAMP_KEXT (a copy: it is changed) for the kernel collection at
// HAO_STAMP_KC, when the environment names them.
func TestRealStamp(t *testing.T) {
	kc, kext := os.Getenv("HAO_STAMP_KC"), os.Getenv("HAO_STAMP_KEXT")
	if kc == "" {
		t.Skip("HAO_STAMP_KC is not set")
	}
	collection, err := os.ReadFile(kc)
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(kext, "Contents/MacOS/HaoExec")
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	stamped, line, err := StampBytes(collection, data, kext)
	if err == nil {
		err = os.WriteFile(exe, stamped, 0)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Log(line)
	if p := os.Getenv("HAO_STAMP_OUT"); p != "" {
		os.WriteFile(p, []byte(line+"\n"), 0o644)
	}
	if _, err := os.Stat(filepath.Join(kext, "Contents/MacOS/HaoExec")); err != nil {
		t.Fatal(err)
	}
}
