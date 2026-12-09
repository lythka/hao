package codesig

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
)

// What hao's tools share about a program's arm slice and the x86_64 stub that runs it (tools/hao-embed).

// ArmSlice gives the arm64 slice hao runs (src/macho.c choose_slice): plain arm64e (subtype 2 with any ABI-version
// bits) before other arm64e.* before arm64; the first of equal rank. nil if DATA has none.
func ArmSlice(data []byte) []byte {
	var best []byte
	rank := 0
	for _, s := range Slices(data) {
		if s.CPU != CPUARM64 {
			continue
		}
		r := 1
		if s.Sub&0x00FFFFFF == 2 {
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

// UUID gives the LC_UUID bytes of a thin Mach-O (in MO, not a copy), or nil without one.
func UUID(mo []byte) ([]byte, error) {
	for c, err := range LoadCommands(mo, "Mach-O", 0) {
		if err != nil {
			return nil, err
		}
		if c.Cmd == LCUUID && c.Size >= 24 {
			return mo[c.Off+8 : c.Off+24], nil
		}
	}
	return nil, nil
}

// SetUUID writes U into the LC_UUID of the (unsigned) thin Mach-O MO, in place.
func SetUUID(mo, u []byte) error {
	at, err := UUID(mo)
	if err != nil {
		return err
	}
	if at == nil {
		return errors.New("no LC_UUID")
	}
	copy(at, u)
	return nil
}

// Section gives the file offset and size of the section SEG,SECT of the thin Mach-O MO (the last of that name); ok
// is false without one.
func Section(mo []byte, seg, sect string) (offset, size uint64, ok bool, err error) {
	for c, err := range LoadCommands(mo, "Mach-O", 0) {
		if err != nil {
			return 0, 0, false, err
		}
		if c.Cmd != LCSegment64 || c.Size < 72 || string(CString(mo[c.Off+8:c.Off+24])) != seg {
			continue
		}
		for k := range min(int(le.Uint32(mo[c.Off+64:])), (c.Size-72)/80) {
			so := c.Off + 72 + 80*k
			if string(CString(mo[so:so+16])) == sect {
				offset, size, ok = uint64(le.Uint32(mo[so+48:])), le.Uint64(mo[so+40:]), true
			}
		}
	}
	return offset, size, ok, nil
}

// SectionsDigest is the SHA-256 (hex) over every section of the thin Mach-O MO: segment and section name, address,
// size, type and, unless zero-fill, bytes. Signing and the stub's load-command edits leave it unchanged.
func SectionsDigest(mo []byte) (string, error) {
	h := sha256.New()
	for c, err := range LoadCommands(mo, "Mach-O", 0) {
		if err != nil {
			return "", err
		}
		if c.Cmd != LCSegment64 || c.Size < 72 {
			continue
		}
		nsect := int(le.Uint32(mo[c.Off+64:]))
		for k := 0; k < min(nsect, (c.Size-72)/80); k++ {
			so := c.Off + 72 + 80*k
			ssize, foff, kind := le.Uint64(mo[so+40:]), uint64(le.Uint32(mo[so+48:])), mo[so+64]
			h.Write(mo[so : so+48])
			h.Write([]byte{kind})
			if kind != 1 && kind != 12 && kind != 18 { // not zero-fill
				end := foff + ssize
				if end < foff {
					end = uint64(len(mo))
				}
				h.Write(sub(mo, foff, end))
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// The namespace of the stubs' LC_UUIDs (hao-embed STUB_UUID_NAMESPACE).
var stubUUIDNamespace = [16]byte{0x6c, 0x1f, 0x2a, 0x4e, 0x9b, 0x0d, 0x5e, 0x2f, 0x8a, 0x51, 0x3d, 0x7c, 0x0e, 0x94, 0xb6, 0xa1}

// StubUUID is the LC_UUID of the stub STUB (a thin x86_64 Mach-O) of the program DATA (the file, or its arm slice): a
// version 5 UUID of the arm slice's LC_UUID and of the stub's own sections, so that everything keyed by the main
// executable's UUID tells programs apart, and files that are one program natively share it.
func StubUUID(data, stub []byte) ([]byte, error) {
	mo := ArmSlice(data)
	var u []byte
	var err error
	if mo != nil {
		if u, err = UUID(mo); err != nil {
			return nil, err
		}
	}
	name := "arm64-uuid:" + hex.EncodeToString(u)
	if u == nil {
		of := data
		if len(mo) != 0 {
			of = mo
		}
		s := sha256.Sum256(of)
		name = "arm64-sha256:" + hex.EncodeToString(s[:])
	}
	d, err := SectionsDigest(stub)
	if err != nil {
		return nil, err
	}
	h := sha1.New()
	h.Write(stubUUIDNamespace[:])
	h.Write([]byte(name + ";x86_64-sections:" + d))
	out := h.Sum(nil)[:16]
	out[6] = out[6]&0x0f | 0x50
	out[8] = out[8]&0x3f | 0x80
	return out, nil
}
