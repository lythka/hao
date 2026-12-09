package codesig

import (
	"errors"
)

const (
	alignLog2 = 14
	align     = 1 << alignLog2
)

// Slice is one architecture of a Mach-O file.
type Slice struct {
	CPU, Sub uint32
	Data     []byte
}

// Slices gives the slices of a thin 64-bit or fat Mach-O (a thin file is its own one slice); nil for anything else,
// a fat table past the file or a slice outside it.
func Slices(data []byte) []Slice {
	if len(data) < 32 {
		return nil
	}
	magic := le.Uint32(data)
	if magic == Magic64 {
		return []Slice{{le.Uint32(data[4:]), le.Uint32(data[8:]), data}}
	}
	if magic != 0xBEBAFECA && magic != 0xBFBAFECA {
		return nil
	}
	wide := magic == 0xBFBAFECA
	n, size := uint64(be.Uint32(data[4:])), uint64(20)
	if wide {
		size = 32
	}
	if 8+n*size > uint64(len(data)) {
		return nil
	}
	out := []Slice{}
	for k := range n {
		e := data[8+k*size:]
		var off, ln uint64
		if wide {
			off, ln = be.Uint64(e[8:]), be.Uint64(e[16:])
		} else {
			off, ln = uint64(be.Uint32(e[8:])), uint64(be.Uint32(e[12:]))
		}
		if off+ln < off || off+ln > uint64(len(data)) {
			return nil
		}
		out = append(out, Slice{be.Uint32(e), be.Uint32(e[4:]), data[off : off+ln]})
	}
	return out
}

// HasCPU reports whether DATA has a slice of CPU.
func HasCPU(data []byte, cpu uint32) bool {
	for _, s := range Slices(data) {
		if s.CPU == cpu {
			return true
		}
	}
	return false
}

func has(parts []Slice, cpu uint32) bool {
	for _, s := range parts {
		if s.CPU == cpu {
			return true
		}
	}
	return false
}

// Combine adds the thin x86_64 Mach-O EXTRA to BASE (arm64, thin or fat) and gives the fat file. With dropX86 BASE is
// universal: its own x86_64 slices are left out and the others keep their order and bytes.
func Combine(base, extra []byte, dropX86 bool) ([]byte, error) {
	a, b := Slices(base), Slices(extra)
	if len(a) == 0 || len(b) != 1 || b[0].CPU != CPUX8664 {
		return nil, errors.New("expected an arm64 Mach-O and a thin x86_64 Mach-O")
	}
	if dropX86 {
		if !has(a, CPUX8664) {
			return nil, errors.New("base has no x86_64 slice to replace")
		}
		var kept []Slice
		for _, s := range a {
			if s.CPU != CPUX8664 {
				kept = append(kept, s)
			}
		}
		a = kept
	}
	if !has(a, CPUARM64) {
		return nil, errors.New("base has no arm64 slice")
	}
	if has(a, CPUX8664) {
		return nil, errors.New("base already has an x86_64 slice")
	}
	parts := append(a[:len(a):len(a)], b...)
	total := uint64(align * (len(parts) + 1))
	for _, p := range parts {
		total += uint64(len(p.Data))
	}
	if total >= 1<<32 {
		return nil, errors.New("too large for fat32")
	}
	return Build(parts)
}

// Build writes PARTS as a fat32 file, 16 KiB aligned, in their order. A file whose offsets or sizes do not fit 32 bits
// is an error (the Python's struct.pack fails there).
func Build(parts []Slice) ([]byte, error) {
	head := make([]byte, 8, max(align, 8+20*len(parts)))
	be.PutUint32(head, 0xCAFEBABE)
	be.PutUint32(head[4:], uint32(len(parts)))
	offset := uint64(align)
	var body int
	for k, p := range parts {
		pad := 0
		if k+1 < len(parts) {
			pad = -len(p.Data) & (align - 1)
		}
		if offset > 0xFFFFFFFF || uint64(len(p.Data)) > 0xFFFFFFFF {
			return nil, errors.New("too large for fat32")
		}
		head = be.AppendUint32(head, p.CPU)
		head = be.AppendUint32(head, p.Sub)
		head = be.AppendUint32(head, uint32(offset))
		head = be.AppendUint32(head, uint32(len(p.Data)))
		head = be.AppendUint32(head, alignLog2)
		offset += uint64(len(p.Data) + pad)
		body += len(p.Data) + pad
	}
	out := make([]byte, max(len(head), align), max(len(head), align)+body)
	copy(out, head)
	for k, p := range parts {
		out = append(out, p.Data...)
		if k+1 < len(parts) {
			out = append(out, make([]byte, -len(p.Data)&(align-1))...)
		}
	}
	return out, nil
}

// ReplaceSlice gives DATA, a fat Mach-O, with its one slice of CPU replaced by PAYLOAD; the other slices are copied
// unchanged.
func ReplaceSlice(data []byte, cpu uint32, payload []byte) ([]byte, error) {
	parts := Slices(data)
	n := 0
	for _, p := range parts {
		if p.CPU == cpu {
			n++
		}
	}
	if len(parts) == 0 || n != 1 {
		return nil, errors.New("expected exactly one slice of that CPU")
	}
	out := make([]Slice, len(parts))
	for i, p := range parts {
		out[i] = p
		if p.CPU == cpu {
			out[i].Data = payload
		}
	}
	return Build(out)
}
