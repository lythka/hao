package codesig

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"slices"
)

// Dylib commands AddDylib writes.
const (
	LCLoadDylib     = 0xC
	LCReexportDylib = 0x8000001F
)

// Reserve gives DATA, a thin Mach-O that codesign has just signed ad hoc, with the space its signature reserves as
// codesign on macOS 27 leaves it: the blobs to a 16-byte line and 16 bytes more. codesign on macOS 26 reserves about
// 18 KB more, in LC_CODE_SIGNATURE and __LINKEDIT, which the first page's hash covers, so one file signed on two Macs
// gave two files (src/cache/metallib/lib/adhoc_sign.py). DATA that is at that size already comes back as it is.
func Reserve(data []byte) ([]byte, error) {
	off, size, ok, err := SignatureRange(data)
	if err != nil || !ok || uint64(off)+12 > uint64(len(data)) {
		return nil, cmp.Or(err, errors.New("no embedded signature"))
	}
	want := (uint64(be.Uint32(data[off+4:]))+15)&^15 + 16
	if want == uint64(size) {
		return data, nil
	}
	if out := TrimSignature(data, want); out != nil {
		return out, nil
	}
	return nil, fmt.Errorf("the signature does not end the file, or reserves less than %d bytes", want)
}

// AddDylib gives MO, a thin x86_64 Mach-O, with one more dylib command after its last: CMD (LCLoadDylib,
// LCReexportDylib) for PATH, timestamp 0, versions CURRENT and COMPAT. It goes into the header's padding, which must be
// zeros from the end of the commands to the first byte of a segment or a section with contents, with ROOM bytes more
// to spare (16 for the LC_CODE_SIGNATURE that codesign adds to a file without one). MO is not changed. A signature in
// it no longer holds: the file is signed again.
func AddDylib(mo []byte, cmd uint32, path string, current, compat uint32, room int) ([]byte, error) {
	if len(mo) < 32 || le.Uint32(mo) != Magic64 || le.Uint32(mo[4:]) != CPUX8664 {
		return nil, errors.New("not a thin x86_64 Mach-O")
	}
	cmds, err := Commands(mo, "Mach-O", 0)
	if err != nil {
		return nil, err
	}
	first := uint64(len(mo))
	for _, c := range cmds {
		if c.Cmd != LCSegment64 {
			continue
		}
		if c.Size < 72 {
			return nil, errors.New("a segment command is cut short")
		}
		if off, size := le.Uint64(mo[c.Off+40:]), le.Uint64(mo[c.Off+48:]); off != 0 && size != 0 {
			first = min(first, off)
		}
		n := int(le.Uint32(mo[c.Off+64:]))
		if n > (c.Size-72)/80 {
			return nil, errors.New("a segment's sections are past its command")
		}
		for i := range n {
			s := mo[c.Off+72+80*i:]
			// zero fill (1), GB zero fill (0xc) and thread-local zero fill (0x12) have no bytes in the file
			if off, kind := uint64(le.Uint32(s[48:])), s[64]; off != 0 && le.Uint64(s[40:]) != 0 && kind != 1 && kind != 0xc && kind != 0x12 {
				first = min(first, off)
			}
		}
	}
	body := make([]byte, (24+len(path)+1+7)&^7)
	for i, v := range []uint32{cmd, uint32(len(body)), 24, 0, current, compat} {
		le.PutUint32(body[4*i:], v)
	}
	copy(body[24:], path)
	end := 32 + uint64(le.Uint32(mo[20:]))
	if stop := end + uint64(len(body)+room); stop > first || slices.ContainsFunc(mo[end:stop], func(b byte) bool { return b != 0 }) {
		return nil, fmt.Errorf("no room for a %d-byte command: the commands end at %#x, the first section starts at %#x", len(body), end, first)
	}
	out := bytes.Clone(mo)
	copy(out[end:], body)
	le.PutUint32(out[16:], le.Uint32(mo[16:])+1)
	le.PutUint32(out[20:], le.Uint32(mo[20:])+uint32(len(body)))
	return out, nil
}
