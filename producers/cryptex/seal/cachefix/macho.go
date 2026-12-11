package cachefix

import (
	"encoding/binary"
	"errors"
)

type arch struct{ cpu, subtype uint32 }

type slice struct {
	arch arch
	body []byte
}

// machoSlices are the images of a thin or universal Mach-O in its order, a repeated architecture once with its last
// body; ok false for anything else (macho.py slices).
func machoSlices(data []byte) (out []slice, ok bool, err error) {
	if len(data) < 4 {
		return nil, false, nil
	}
	var order binary.ByteOrder = be
	wide := false
	switch string(data[:4]) {
	case "\xcf\xfa\xed\xfe", "\xce\xfa\xed\xfe":
		if len(data) < 12 {
			return nil, false, errors.New("Truncated Mach-O header")
		}
		return []slice{{arch{le.Uint32(data[4:]), le.Uint32(data[8:])}, data}}, true, nil
	case "\xca\xfe\xba\xbe":
	case "\xca\xfe\xba\xbf":
		wide = true
	case "\xbe\xba\xfe\xca": // a universal header written little-endian, which the reference reads as well
		order = le
	case "\xbf\xba\xfe\xca":
		order, wide = le, true
	default:
		return nil, false, nil
	}
	if len(data) < 8 {
		return nil, false, errors.New("Truncated universal Mach-O header")
	}
	count, entry := uint64(order.Uint32(data[4:])), uint64(20)
	if wide {
		entry = 32
	}
	if count > uint64(len(data)-8)/entry {
		return nil, false, errors.New("Truncated universal Mach-O header")
	}
next:
	for i := range count {
		at := 8 + i*entry
		a := arch{order.Uint32(data[at:]), order.Uint32(data[at+4:])}
		start, size := uint64(order.Uint32(data[at+8:])), uint64(order.Uint32(data[at+12:]))
		if wide {
			start, size = order.Uint64(data[at+8:]), order.Uint64(data[at+16:])
		}
		if start < 8+count*entry || start > uint64(len(data)) || size > uint64(len(data))-start {
			return nil, false, errors.New("Mach-O slice outside file")
		}
		for k := range out {
			if out[k].arch == a {
				out[k].body = data[start : start+size]
				continue next
			}
		}
		out = append(out, slice{a, data[start : start+size]})
	}
	return out, true, nil
}

// IsMachO says DATA starts as a thin or universal Mach-O file.
func IsMachO(magic []byte) bool {
	if len(magic) < 4 {
		return false
	}
	switch string(magic[:4]) {
	case "\xcf\xfa\xed\xfe", "\xce\xfa\xed\xfe", "\xca\xfe\xba\xbe", "\xca\xfe\xba\xbf", "\xbe\xba\xfe\xca", "\xbf\xba\xfe\xca":
		return true
	}
	return false
}

// Combine is BASE with the slices of ADDITIONAL whose architecture it lacks, as a universal file; the slices' code and
// signatures are not changed. It returns BASE itself when nothing is missing, and nil when either is no Mach-O.
func Combine(base, additional []byte) ([]byte, error) {
	first, ok, err := machoSlices(base)
	if err != nil || !ok {
		return nil, err
	}
	second, ok, err := machoSlices(additional)
	if err != nil || !ok {
		return nil, err
	}
	n := len(first)
	for _, s := range second {
		missing := true
		for _, f := range first[:n] {
			missing = missing && f.arch != s.arch
		}
		if missing {
			first = append(first, s)
		}
	}
	if len(first) == n {
		return base, nil
	}
	out := make([]byte, 8+20*len(first))
	be.PutUint32(out, 0xcafebabe)
	be.PutUint32(out[4:], uint32(len(first)))
	for i, s := range first {
		start := (len(out) + 16383) &^ 16383
		out = append(out, make([]byte, start-len(out))...)
		out = append(out, s.body...)
		row := out[8+i*20:]
		be.PutUint32(row, s.arch.cpu)
		be.PutUint32(row[4:], s.arch.subtype)
		be.PutUint32(row[8:], uint32(start))
		be.PutUint32(row[12:], uint32(len(s.body)))
		be.PutUint32(row[16:], 14)
	}
	return out, nil
}
